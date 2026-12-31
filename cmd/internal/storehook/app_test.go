package storehook_test

import (
	"context"
	"errors"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/simdylib/simdylibtest"
	"github.com/k-kohey/axe/internal/storehook"
)

func TestDefaultsKeepTheirTypes(t *testing.T) {
	t.Parallel()
	ctx, p := timeout(t), start(t, options{})
	values := map[string]any{
		"string":   "a\n\"b\" 日本語",
		"empty":    "",
		"int":      int64(7),
		"negative": int64(-7),
		"smallest": int64(math.MinInt64),
		"float":    1.5,
		"whole":    2.0,
		"infinite": math.Inf(1),
		"true":     true,
		"false":    false,
		"date":     time.Date(2027, 1, 2, 3, 4, 5, 500_000_000, time.UTC),
		"data":     []byte{0, 1, 255},
		"array":    []any{"a", int64(1), []any{true}},
		"dict":     map[string]any{"a": map[string]any{"b": 0.5}},
		"with.dot": "x",
	}
	for key, value := range values {
		if err := p.SetDefault(ctx, "", key, value); err != nil {
			t.Fatalf("SetDefault(%s): %v", key, err)
		}
	}

	for key, want := range values {
		if got, err := p.Default(ctx, "", key); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Default(%s) = %#v, %v, want %#v", key, got, err, want)
		}
	}
	if got, err := p.Defaults(ctx, ""); err != nil || !reflect.DeepEqual(got, values) {
		t.Errorf("Defaults() = %#v, %v, want %#v", got, err, values)
	}
}

func TestObserversSeeChangesOnTheMainThread(t *testing.T) {
	t.Parallel()
	ctx, p := timeout(t), start(t, options{})

	if err := p.SetDefault(ctx, "", "title", "hoge"); err != nil {
		t.Fatal(err)
	}
	if got, want := p.readLine(t), "title is hoge, main thread"; got != want {
		t.Errorf("after setting: %q, want %q", got, want)
	}
	if err := p.DeleteDefault(ctx, "", "title"); err != nil {
		t.Fatal(err)
	}
	if got, want := p.readLine(t), "title is gone, main thread"; got != want {
		t.Errorf("after deleting: %q, want %q", got, want)
	}
}

func TestMissingAndRegisteredDefaults(t *testing.T) {
	t.Parallel()
	ctx, p := timeout(t), start(t, options{})

	if _, err := p.Default(ctx, "", "missing"); !errors.Is(err, storehook.ErrNotFound) {
		t.Errorf("Default(missing) error = %v, want ErrNotFound", err)
	}
	if err := p.DeleteDefault(ctx, "", "missing"); !errors.Is(err, storehook.ErrNotFound) {
		t.Errorf("DeleteDefault(missing) error = %v, want ErrNotFound", err)
	}

	// The app gets a registered value, but nothing is stored that could be deleted.
	if got, err := p.Default(ctx, "", "registered"); err != nil || got != "by the app" {
		t.Errorf("Default(registered) = %v, %v", got, err)
	}
	if got, err := p.Default(ctx, "", "registeredFloat"); err != nil || got != 0.1 {
		t.Errorf("Default(registeredFloat) = %#v, %v, want a float64", got, err)
	}
	if err := p.DeleteDefault(ctx, "", "registered"); !errors.Is(err, storehook.ErrNotFound) {
		t.Errorf("DeleteDefault(registered) error = %v, want ErrNotFound", err)
	}
	if got, err := p.Defaults(ctx, ""); err != nil || len(got) != 0 {
		t.Errorf("Defaults() = %v, %v, want nothing", got, err)
	}
}

func TestSuitesAreSeparate(t *testing.T) {
	t.Parallel()
	ctx, p := timeout(t), start(t, options{})
	if err := p.SetDefault(ctx, p.suite, "title", "in the suite"); err != nil {
		t.Fatal(err)
	}
	if got, err := p.Defaults(ctx, p.suite); err != nil || !reflect.DeepEqual(got, map[string]any{"title": "in the suite"}) {
		t.Errorf("the suite has %v, %v", got, err)
	}
	if got, err := p.Defaults(ctx, ""); err != nil || len(got) != 0 {
		t.Errorf("the app's own defaults have %v, %v, want nothing", got, err)
	}

	if _, err := p.Defaults(ctx, p.bundleID); err == nil || !strings.Contains(err.Error(), "suite") {
		t.Errorf("error for a suite that iOS does not open = %v", err)
	}
}

func TestDefaultsSurviveAKilledApp(t *testing.T) {
	t.Parallel()
	ctx, first := timeout(t), start(t, options{})
	if err := first.SetDefault(ctx, "", "title", "hoge"); err != nil {
		t.Fatal(err)
	}
	first.kill()

	second := start(t, options{bundleID: first.bundleID})
	if got, err := second.Default(ctx, "", "title"); err != nil || got != "hoge" {
		t.Errorf("Default(title) = %v, %v, want the value from before", got, err)
	}
}

func TestPasswords(t *testing.T) {
	t.Parallel()
	ctx, p := timeout(t), start(t, options{})
	seeded := storehook.Password{Service: "seeded", Account: "as data", AccessGroup: "TEAM.main"}
	created := storehook.Password{Account: "created", AccessGroup: "TEAM.main"}

	expect := func(name string, id storehook.Password, want string) {
		t.Helper()
		if got, err := p.Password(ctx, id); err != nil || string(got) != want {
			t.Errorf("%s: Password() = %q, %v, want %q", name, got, err, want)
		}
	}
	set := func(id storehook.Password, content string) {
		t.Helper()
		if err := p.SetPassword(ctx, id, []byte(content)); err != nil {
			t.Fatalf("SetPassword(%v): %v", id, err)
		}
	}

	expect("before", seeded, "from the app")
	set(storehook.Password{Service: "seeded", Account: "as data"}, "changed")
	expect("updated", seeded, "changed")
	set(storehook.Password{Account: "created"}, "")
	expect("created empty", created, "")
	set(created, "\x00\xff")
	expect("binary", created, "\x00\xff")

	if got, err := p.Passwords(ctx); err != nil || !slices.Equal(got, []storehook.Password{seeded, created}) {
		t.Errorf("Passwords() = %v, %v, want both items once", got, err)
	}

	if err := p.DeletePassword(ctx, seeded); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Password(ctx, seeded); !errors.Is(err, storehook.ErrNotFound) {
		t.Errorf("Password() after deleting: %v, want ErrNotFound", err)
	}
	if err := p.DeletePassword(ctx, seeded); !errors.Is(err, storehook.ErrNotFound) {
		t.Errorf("DeletePassword() again: %v, want ErrNotFound", err)
	}
}

func TestPasswordInSeveralAccessGroups(t *testing.T) {
	t.Parallel()
	ctx, p := timeout(t), start(t, options{})
	id := storehook.Password{Service: "hoge", Account: "token"}
	in := func(group string) storehook.Password {
		id := id
		id.AccessGroup = group
		return id
	}
	for _, group := range []string{"TEAM.main", "TEAM.shared"} {
		if err := p.SetPassword(ctx, in(group), []byte(group)); err != nil {
			t.Fatal(err)
		}
	}

	_, getErr := p.Password(ctx, id)
	for operation, err := range map[string]error{
		"get":    getErr,
		"set":    p.SetPassword(ctx, id, []byte("x")),
		"delete": p.DeletePassword(ctx, id),
	} {
		if err == nil || !strings.Contains(err.Error(), "TEAM.main, TEAM.shared") {
			t.Errorf("%s: error = %v, want one that names both groups", operation, err)
		}
	}

	if err := p.DeletePassword(ctx, in("TEAM.main")); err != nil {
		t.Fatal(err)
	}
	if got, err := p.Password(ctx, id); err != nil || string(got) != "TEAM.shared" {
		t.Errorf("the other item = %q, %v", got, err)
	}
}

func TestKeychainWithoutEntitlement(t *testing.T) {
	t.Parallel()
	t.Run("for an access group", func(t *testing.T) {
		t.Parallel()
		ctx, p := timeout(t), start(t, options{})
		err := p.SetPassword(ctx, storehook.Password{Account: "token", AccessGroup: "TEAM.other"}, nil)
		if err == nil || !strings.Contains(err.Error(), "entitlement") {
			t.Errorf("error = %v, want one about the entitlement", err)
		}
	})
	t.Run("at all", func(t *testing.T) {
		t.Parallel()
		ctx, p := timeout(t), start(t, options{realKeychain: true})
		err := p.SetPassword(ctx, storehook.Password{Service: p.bundleID, Account: "token"}, nil)
		if err == nil || !strings.Contains(err.Error(), "-34018") {
			t.Errorf("error = %v, want errSecMissingEntitlement", err)
		}
	})
}

func TestAppThatIsNotRunning(t *testing.T) {
	t.Parallel()
	ctx, p := timeout(t), start(t, options{})
	p.kill()
	if _, err := p.Defaults(ctx, ""); !errors.Is(err, storehook.ErrNotRunning) {
		t.Errorf("after the app was killed: %v, want ErrNotRunning", err)
	}

	never := storehook.App{Socket: filepath.Join(t.TempDir(), "s")}
	if _, err := never.Defaults(ctx, ""); !errors.Is(err, storehook.ErrNotRunning) {
		t.Errorf("without an app: %v, want ErrNotRunning", err)
	}
}

func TestAppThatEndsDuringARequest(t *testing.T) {
	t.Parallel()
	tests := map[string]func(net.Conn){
		"before it reads":    func(net.Conn) {},
		"before it answered": func(conn net.Conn) { _, _ = io.Copy(io.Discard, conn) },
	}
	for name, serve := range tests {
		dir, err := os.MkdirTemp("", "axe") // t.TempDir is too long for a socket
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		socket := filepath.Join(dir, "s")
		listener, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				serve(conn)
				_ = conn.Close()
			}
		}()
		app := storehook.App{Socket: socket}
		for range 20 { // because it depends on the moment which call fails
			if err := app.SetDefault(timeout(t), "", "a", strings.Repeat("x", 100_000)); !errors.Is(err, storehook.ErrEnded) {
				t.Errorf("%s: %v, want ErrEnded", name, err)
			}
		}
	}
}

func TestAppWithABusyMainThread(t *testing.T) {
	t.Parallel()
	p := start(t, options{hangs: true})

	// The keychain does not need the main thread.
	if _, err := p.Passwords(timeout(t)); err != nil {
		t.Errorf("Passwords: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if err := p.SetDefault(ctx, "", "title", "hoge"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("SetDefault: %v, want the error of the context", err)
	}
}

func TestSocketIsPrivateAndSurvivesOtherClients(t *testing.T) {
	t.Parallel()
	ctx, p := timeout(t), start(t, options{})
	info, err := os.Stat(p.Socket)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("mode of the socket = %o, want 600", got)
	}

	for _, message := range []string{"", "GET / HTTP/1.1\r\n\r\n"} {
		conn, err := net.Dial("unix", p.Socket)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = conn.Write([]byte(message))
		_ = conn.Close()
	}
	if _, err := p.Defaults(ctx, ""); err != nil {
		t.Errorf("after clients that make no sense: %v", err)
	}
}

func TestPrepareBuildsForAnOldSimulatorTarget(t *testing.T) {
	t.Parallel()
	simdylibtest.RequireXcode(t, "iphonesimulator")
	if _, err := storehook.Prepare(t.Context(), t.TempDir(), "/s", "15.0", nil, simdylibtest.Simulator{}); err != nil {
		t.Fatal(err)
	}
}
