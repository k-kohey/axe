package storehook

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"syscall"
	"time"

	"howett.net/plist"
)

var (
	// ErrNotRunning means that no app listens on the socket.
	ErrNotRunning = errors.New("the app is not running")

	// ErrEnded means that the app ended while it had the request. It may have acted on it.
	ErrEnded = errors.New("the app ended before it answered")

	// ErrNotFound means that the app has no such key or keychain item.
	ErrNotFound = errors.New("not found")
)

// App is an app that was launched with an Injection. Its methods block until the
// app has answered, which it cannot do while its main thread hangs. Pass a
// context that ends.
type App struct {
	Socket string
}

// Defaults returns what is stored in a suite, by key. An empty suite stands for
// the app's own defaults. Values that the app only registers are left out.
func (a App) Defaults(ctx context.Context, suite string) (map[string]any, error) {
	value, err := a.call(ctx, defaultsRequest("list", suite, ""))
	if err != nil {
		return nil, err
	}
	defaults, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("unexpected answer from the app: %T", value)
	}
	return defaults, nil
}

// Default returns the value that the app gets for key, or ErrNotFound. That can
// also be a value that the app only registers.
func (a App) Default(ctx context.Context, suite, key string) (any, error) {
	return a.call(ctx, defaultsRequest("get", suite, key))
}

// SetDefault stores a value. The app is notified as if it had stored the value itself.
func (a App) SetDefault(ctx context.Context, suite, key string, value any) error {
	_, err := a.call(ctx, setDefaultRequest(suite, key, value))
	return err
}

// DeleteDefault removes a value. It returns ErrNotFound if there is none.
func (a App) DeleteDefault(ctx context.Context, suite, key string) error {
	_, err := a.call(ctx, defaultsRequest("delete", suite, key))
	return err
}

func defaultsRequest(operation, suite, key string) map[string]any {
	request := map[string]any{"operation": "defaults." + operation, "key": key}
	if suite != "" {
		request["suite"] = suite
	}
	return request
}

func setDefaultRequest(suite, key string, value any) map[string]any {
	request := defaultsRequest("set", suite, key)
	request["value"] = value
	return request
}

// Password identifies a generic password in the keychain. Service and Account
// are empty for an item without them.
type Password struct {
	Service string
	Account string
	// AccessGroup may be empty. A new item then gets the app's default group. An
	// item that several groups have is an error, because it is not clear which one is meant.
	AccessGroup string
}

// Passwords returns the generic passwords that the app has access to, without their contents.
func (a App) Passwords(ctx context.Context) ([]Password, error) {
	value, err := a.call(ctx, map[string]any{"operation": "keychain.list"})
	if err != nil {
		return nil, err
	}
	items, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("unexpected answer from the app: %T", value)
	}
	passwords := make([]Password, 0, len(items))
	for _, item := range items {
		attributes, _ := item.(map[string]any)
		text := func(name string) string {
			s, _ := attributes[name].(string)
			return s
		}
		passwords = append(passwords, Password{text("service"), text("account"), text("accessGroup")})
	}
	return passwords, nil
}

// Password returns the content of a keychain item, or ErrNotFound.
func (a App) Password(ctx context.Context, p Password) ([]byte, error) {
	value, err := a.call(ctx, p.request("get"))
	if err != nil {
		return nil, err
	}
	content, ok := value.([]byte)
	if !ok {
		return nil, fmt.Errorf("unexpected answer from the app: %T", value)
	}
	return content, nil
}

// SetPassword replaces the content of a keychain item or creates the item. iOS
// does not tell the app about it.
func (a App) SetPassword(ctx context.Context, p Password, content []byte) error {
	_, err := a.call(ctx, p.setRequest(content))
	return err
}

// DeletePassword removes a keychain item. It returns ErrNotFound if there is none.
func (a App) DeletePassword(ctx context.Context, p Password) error {
	_, err := a.call(ctx, p.request("delete"))
	return err
}

func (p Password) request(operation string) map[string]any {
	request := map[string]any{"operation": "keychain." + operation, "service": p.Service, "account": p.Account}
	if p.AccessGroup != "" {
		request["accessGroup"] = p.AccessGroup
	}
	return request
}

func (p Password) setRequest(content []byte) map[string]any {
	request := p.request("set")
	request["value"] = content
	return request
}

// call sends one request to the app and returns the value in its response, if any.
// Its errors name neither the request nor the response, because these can hold secrets.
func (a App) call(ctx context.Context, request map[string]any) (any, error) {
	data, err := plist.Marshal(request, plist.BinaryFormat)
	if err != nil {
		return nil, fmt.Errorf("encoding the request: %w", err)
	}

	answer, err := a.exchange(ctx, data)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("the app has not answered yet, and may still act on the request: %w", ctx.Err())
		}
		return nil, err
	}
	var response struct {
		Value    any    `plist:"value"`
		Error    string `plist:"error"`
		NotFound bool   `plist:"notFound"`
	}
	if len(answer) == 0 {
		return nil, ErrEnded
	}
	if _, err := plist.Unmarshal(answer, &response); err != nil {
		return nil, fmt.Errorf("decoding the answer of the app: %w", err)
	}
	switch {
	case response.NotFound:
		return nil, ErrNotFound
	case response.Error != "":
		return nil, errors.New(response.Error)
	}
	return normalize(response.Value), nil
}

func (a App) exchange(ctx context.Context, request []byte) ([]byte, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", a.Socket)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return nil, ErrNotRunning
	}
	if err != nil {
		return nil, fmt.Errorf("connecting to the app: %w", err)
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	if _, err := conn.Write(request); err != nil {
		return nil, connectionError("sending the request to the app", err)
	}
	if err := conn.(*net.UnixConn).CloseWrite(); err != nil {
		return nil, connectionError("sending the request to the app", err)
	}
	answer, err := io.ReadAll(conn)
	if err != nil {
		return nil, connectionError("reading the answer of the app", err)
	}
	return answer, nil
}

func connectionError(doing string, err error) error {
	if errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ENOTCONN) {
		return ErrEnded
	}
	return fmt.Errorf("%s: %w", doing, err)
}
