package main

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/k-kohey/axe/internal/preview"
	"github.com/k-kohey/axe/internal/preview/remote"
	"github.com/k-kohey/axe/internal/storehook"
	"howett.net/plist"
)

// noPreviews gives the test its own directory of running previews.
func noPreviews(t *testing.T) {
	t.Helper()
	emptyDirectory(t)
	if err := os.MkdirAll(preview.RunningDir(), 0o700); err != nil {
		t.Fatal(err)
	}
}

// runPreview makes a preview known, whose app listens on <device>.app.
func runPreview(t *testing.T, device, file string) *remote.Server {
	t.Helper()
	s, err := remote.Listen(remote.SocketPath(preview.RunningDir(), device),
		remote.Preview{Device: device, File: file, Storage: device + ".app"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

type message = map[string]any

// runApp is the app of a preview. It gives the same answer to every request.
func runApp(t *testing.T, device string, answer message) (requests <-chan message) {
	t.Helper()
	listener, err := net.Listen("unix", device+".app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	received := make(chan message, 10)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			data, _ := io.ReadAll(conn)
			var request message
			_, err = plist.Unmarshal(data, &request)
			if err != nil {
				t.Errorf("the app cannot read the request: %v", err)
			}
			received <- request
			data, _ = plist.Marshal(answer, plist.BinaryFormat)
			_, _ = conn.Write(data)
			_ = conn.Close()
		}
	}()
	return received
}

func TestRunningPreviewIsTheOnlyOneOrTheOneOfTheDevice(t *testing.T) {
	noPreviews(t)
	choose := func(device string) (string, error) {
		p, err := runningPreview(t.Context(), preview.RunningDir(), device)
		return p.File, err
	}

	_, err := choose("")
	assertError(t, err, "no preview is running", "axe preview watch")
	_, err = choose("A")
	assertError(t, err, "no preview is running", "axe preview watch")

	runPreview(t, "A", "/a/HogeView.swift")
	if file, err := choose(""); err != nil || file != "/a/HogeView.swift" {
		t.Errorf("the only preview: %q, %v", file, err)
	}
	_, err = choose("B")
	assertError(t, err, "simulator B", "A  /a/HogeView.swift")

	runPreview(t, "B", "/a/FugaView.swift")
	_, err = choose("")
	assertError(t, err, "--device", "A  /a/HogeView.swift", "B  /a/FugaView.swift")
	if file, err := choose("B"); err != nil || file != "/a/FugaView.swift" {
		t.Errorf("with --device: %q, %v", file, err)
	}
}

// Every command sends one request to the app, and restarts it only where the README says so.
func TestStorageCommands(t *testing.T) {
	date := time.Date(2027, 1, 2, 15, 4, 5, 0, time.UTC)
	const inHoge = " in the app that previews HogeView.swift.\n"
	tests := []struct {
		args     string
		input    string
		request  message
		answer   message
		want     string
		relaunch bool
	}{
		{args: "defaults list", request: message{"operation": "defaults.list", "key": ""},
			answer: message{"value": message{"name": "Hoge", "count": 3, "blob": []byte("a")}},
			want:   "KEY    TYPE    VALUE\nblob   data    YQ==\ncount  int     3\nname   string  \"Hoge\"\n"},
		{args: "defaults get date --suite group.hoge", request: message{"operation": "defaults.get", "key": "date", "suite": "group.hoge"},
			answer: message{"value": date}, want: "2027-01-02T15:04:05Z\n"},
		{args: "defaults set isDark true", request: message{"operation": "defaults.set", "key": "isDark", "value": true},
			want: "Set isDark (bool)" + inHoge},
		{args: "defaults set zip 100 --type string --suite group.hoge --relaunch", relaunch: true,
			request: message{"operation": "defaults.set", "key": "zip", "suite": "group.hoge", "value": "100"}, want: "Set zip (string)" + inHoge},
		{args: "defaults set -- offset -1", request: message{"operation": "defaults.set", "key": "offset", "value": int64(-1)},
			want: "Set offset (int)" + inHoge},
		{args: "defaults set token", input: "secret\n", request: message{"operation": "defaults.set", "key": "token", "value": "secret"},
			want: "Set token (string)" + inHoge},
		{args: "defaults delete name", request: message{"operation": "defaults.delete", "key": "name"}, want: "Deleted name" + inHoge},
		{args: "defaults delete name --relaunch", relaunch: true, request: message{"operation": "defaults.delete", "key": "name"}, want: "Deleted name" + inHoge},

		{args: "keychain list", request: message{"operation": "keychain.list"},
			answer: message{"value": []any{message{"account": "token", "accessGroup": "group"}, message{"service": "s", "accessGroup": "group"}}},
			want:   "ACCOUNT  SERVICE  ACCESS GROUP\ntoken    \"\"       group\n\"\"       s        group\n"},
		{args: "keychain get token --service s --access-group g",
			request: message{"operation": "keychain.get", "account": "token", "service": "s", "accessGroup": "g"},
			answer:  message{"value": []byte("secret")}, want: "secret\n"},
		{args: "keychain get token", request: message{"operation": "keychain.get", "account": "token", "service": ""},
			answer: message{"value": []byte{0xff}}, want: "/w==\n"}, // not text
		{args: "keychain set token secret --service s", relaunch: true,
			request: message{"operation": "keychain.set", "account": "token", "service": "s", "value": []byte("secret")},
			want:    "Set account token of service s" + inHoge},
		{args: "keychain set token /w== --type data --relaunch=false",
			request: message{"operation": "keychain.set", "account": "token", "service": "", "value": []byte{0xff}},
			want:    "Set account token of service \"\"" + inHoge},
		{args: "keychain delete token --service s", relaunch: true,
			request: message{"operation": "keychain.delete", "account": "token", "service": "s"}, want: "Deleted account token of service s" + inHoge},
	}
	for _, tt := range tests {
		t.Run(tt.args, func(t *testing.T) {
			noPreviews(t)
			s := runPreview(t, "A", "/a/HogeView.swift")
			runPreview(t, "B", "/a/FugaView.swift") // --device chooses the other one
			requests := runApp(t, "A", tt.answer)
			relaunches := make(chan int, 1)
			done := make(chan struct{})
			go func() {
				count := 0
				for {
					select {
					case request := <-s.Relaunches():
						count++
						request.Finish(nil)
					case <-done:
						relaunches <- count
						return
					}
				}
			}()

			args := append([]string{"preview", "--device", "A"}, strings.Fields(tt.args)...)
			out, err := axeWithInput(t, strings.NewReader(tt.input), args...)
			close(done)
			if err != nil {
				t.Fatal(err)
			}
			if out != tt.want {
				t.Errorf("output = %q, want %q", out, tt.want)
			}
			if got := <-requests; !reflect.DeepEqual(got, tt.request) {
				t.Errorf("request = %v, want %v", got, tt.request)
			}
			if len(requests) > 0 {
				t.Errorf("another request: %v", <-requests)
			}
			if got := <-relaunches == 1; got != tt.relaunch {
				t.Errorf("the app was restarted: %v, want %v", got, tt.relaunch)
			}
		})
	}
}

func TestStorageCommandsReportErrors(t *testing.T) {
	refused, missing := message{"error": "no entitlement"}, message{"notFound": true}
	tests := []struct {
		name   string
		args   string
		answer message // of the app; without one, no preview runs
		want   []string
	}{
		{name: "a value of another type", args: "defaults set count many --type int", want: []string{"int"}},
		{name: "an unknown type", args: "defaults set count 1 --type number", want: []string{"number"}},
		{name: "a negative number", args: "defaults set offset -1", want: []string{"set -- offset -1"}},
		{name: "a negative number in the keychain", args: "keychain set offset -1", want: []string{"set -- offset -1"}},
		{name: "no value", args: "defaults set count", want: []string{"the value is missing"}},
		{name: "no value for the keychain", args: "keychain set token", want: []string{"the value is missing"}},
		{name: "a type that the keychain does not have", args: "keychain set token 1 --type int", want: []string{"use string or data"}},
		{name: "no preview", args: "defaults list", want: []string{"no preview is running"}},

		{name: "no such key", args: "defaults get hoge", answer: missing, want: []string{"hoge has no stored value", "defaults list"}},
		{name: "no such key to delete", args: "defaults delete hoge", answer: missing, want: []string{"hoge has no stored value", "defaults list"}},
		{name: "no such item", args: "keychain get hoge", answer: missing, want: []string{"no item for account hoge", "keychain list"}},
		{name: "no such item to delete", args: "keychain delete hoge", answer: missing, want: []string{"no item for account hoge", "keychain list"}},
		{name: "the app refuses to list", args: "defaults list", answer: refused, want: []string{"no entitlement"}},
		{name: "the app refuses to list items", args: "keychain list", answer: refused, want: []string{"no entitlement"}},
		{name: "the app refuses to read", args: "defaults get a", answer: refused, want: []string{"no entitlement"}},
		{name: "the app refuses to read an item", args: "keychain get a", answer: refused, want: []string{"no entitlement"}},
		{name: "the app refuses to delete an item", args: "keychain delete a", answer: refused, want: []string{"no entitlement"}},
		// The app would be restarted for nothing, which costs its state.
		{name: "the app refuses a value", args: "defaults set a 1 --relaunch", answer: refused, want: []string{"no entitlement"}},
		{name: "the app refuses an item", args: "keychain set a 1", answer: refused, want: []string{"no entitlement"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			noPreviews(t)
			if tt.answer != nil {
				s := runPreview(t, "A", "HogeView.swift")
				runApp(t, "A", tt.answer)
				go func() {
					select {
					case request := <-s.Relaunches():
						t.Error("the app was restarted")
						request.Finish(nil)
					case <-t.Context().Done():
					}
				}()
			}
			out, err := axe(t, append([]string{"preview"}, strings.Fields(tt.args)...)...)
			assertError(t, err, tt.want...)
			if out != "" {
				t.Errorf("output = %q, want only the error", out)
			}
		})
	}
}

// The change is not lost when only the restart fails, and the user has to know both.
func TestStorageCommand_RestartFails(t *testing.T) {
	noPreviews(t)
	s := runPreview(t, "A", "HogeView.swift")
	runApp(t, "A", message{})
	go func() { (<-s.Relaunches()).Finish(errors.New("it crashed")) }()
	out, err := axe(t, "preview", "keychain", "set", "token", "1")
	assertError(t, err, "the change is stored", "it crashed")
	if !strings.HasPrefix(out, "Set account token") {
		t.Errorf("output = %q, want that the change is stored", out)
	}
}

func TestErrorsDoNotContainTheValue(t *testing.T) {
	noPreviews(t)
	for _, store := range []string{"defaults", "keychain"} {
		_, err := axe(t, "preview", store, "set", "token", "p@ssword", "--type", "data")
		assertError(t, err, "use Base64")
		if strings.Contains(err.Error(), "p@ssword") {
			t.Errorf("err = %v", err)
		}
	}
}

func TestInApp(t *testing.T) {
	t.Parallel()
	app := storehook.App{Socket: "/a.app"}
	type result struct {
		err      error
		attempts int
		restarts int32
		took     time.Duration
	}
	// run reports what becomes of an app that runs whenever isUp says so.
	run := func(t *testing.T, isUp func(started time.Duration, restarted bool) bool, relaunch func(context.Context) error, outcome error) (r result) {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			var restarts atomic.Int32
			r.err = inApp(t.Context(), app, func(ctx context.Context) error {
				restarts.Add(1)
				return relaunch(ctx)
			}, func(_ context.Context, got storehook.App) error {
				if got != app {
					t.Errorf("app = %v, want %v", got, app)
				}
				r.attempts++
				if !isUp(time.Since(start), restarts.Load() > 0) {
					return storehook.ErrNotRunning
				}
				return outcome
			})
			r.restarts, r.took = restarts.Load(), time.Since(start)
			synctest.Wait()
		})
		return r
	}
	never := func(time.Duration, bool) bool { return false }
	works := func(context.Context) error { return nil }
	slow := func(ctx context.Context) error {
		select {
		case <-ctx.Done(): // axe has ended by then
		case <-time.After(time.Minute):
		}
		return nil
	}

	t.Run("the app runs", func(t *testing.T) {
		t.Parallel()
		r := run(t, func(time.Duration, bool) bool { return true }, works, nil)
		if r.err != nil || r.attempts != 1 || r.restarts != 0 {
			t.Errorf("%+v, want one attempt", r)
		}
	})
	t.Run("the app refuses", func(t *testing.T) {
		t.Parallel()
		refused := errors.New("no entitlement")
		if r := run(t, func(time.Duration, bool) bool { return true }, works, refused); !errors.Is(r.err, refused) || r.attempts != 1 || r.restarts != 0 {
			t.Errorf("%+v, want the error of the only attempt", r)
		}
	})
	// It would otherwise be restarted twice.
	t.Run("the app is just being restarted", func(t *testing.T) {
		t.Parallel()
		r := run(t, func(started time.Duration, _ bool) bool { return started > 2*time.Second }, works, nil)
		if r.err != nil || r.restarts != 0 || r.took > 3*time.Second {
			t.Errorf("%+v, want success after two seconds without a restart", r)
		}
	})
	// A value that makes the preview crash has to be changeable before the preview shows it.
	t.Run("a crashed app is used as soon as it runs again", func(t *testing.T) {
		t.Parallel()
		r := run(t, func(_ time.Duration, restarted bool) bool { return restarted }, slow, nil)
		if r.err != nil || r.restarts != 1 || r.took > 10*time.Second {
			t.Errorf("%+v, want success long before the preview is shown", r)
		}
	})
	t.Run("a crashed app cannot be started", func(t *testing.T) {
		t.Parallel()
		r := run(t, never, func(context.Context) error { return errors.New("no simulator") }, nil)
		assertError(t, r.err, "not running", "no simulator")
		if r.restarts != 1 {
			t.Errorf("%d restarts, want 1", r.restarts)
		}
	})
	t.Run("the app crashes again", func(t *testing.T) {
		t.Parallel()
		if r := run(t, never, works, nil); !errors.Is(r.err, storehook.ErrNotRunning) || r.restarts != 1 {
			t.Errorf("%+v, want that the app does not run", r)
		}
	})
}

// An app that hangs must not block the command forever.
func TestInApp_GivesUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		err := inApp(t.Context(), storehook.App{}, nil, func(ctx context.Context, _ storehook.App) error {
			<-ctx.Done()
			return ctx.Err()
		})
		if took := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || took > time.Minute {
			t.Errorf("inApp() = %v after %v, want a timeout", err, took)
		}
	})
}

func TestValueCanComeFromStandardInput(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		args        []string
		input, want string
	}{
		{[]string{"abc"}, "ignored", "abc"},
		{[]string{""}, "ignored", ""},
		{nil, "abc\n", "abc"},
		{nil, "abc\r\n", "abc"},
		{nil, "a\nb\n\n", "a\nb\n"},
		{nil, "", ""},
	} {
		if got, err := valueArgument(tt.args, strings.NewReader(tt.input)); err != nil || got != tt.want {
			t.Errorf("valueArgument(%q, %q) = %q, %v, want %q", tt.args, tt.input, got, err, tt.want)
		}
	}

	path := filepath.Join(t.TempDir(), "token.txt")
	writeFile(t, path, "abc\n")
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := valueArgument(nil, file); err != nil || got != "abc" {
		t.Errorf("redirected file: %q, %v", got, err)
	}
	_ = file.Close()
	if _, err := valueArgument(nil, file); err == nil {
		t.Error("an error of the input is lost")
	}
}
