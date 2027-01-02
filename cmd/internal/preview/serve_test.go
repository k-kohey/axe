package preview

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/preview/codegen"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/preview/watch"
	"github.com/k-kohey/axe/internal/simdevice"
	"github.com/k-kohey/axe/internal/simruntime"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const serveTestSource = `import SwiftUI
struct HogeView: View {
    var body: some View { Text("Hello") }
}
#Preview { HogeView() }
#Preview { HogeView().padding(7) }
`

// serveFixture runs Serve as the web server does: it sends commands and gets events. Only Xcode, the
// simulators and the app are fakes.
type serveFixture struct {
	t        *testing.T
	dir      string
	source   string
	other    string // has the same previews for FugaView
	runtime  *fakeSimRuntimeManager
	xcode    *fakeSimRuntimeManager // for XCODE-UDID
	build    *stepBuildRunner
	swift    *codeKeepingToolchain
	commands chan *pb.Command
	events   eventLog
	loaded   chan string // the code of every thunk that an app loads
	end      func() error

	app       string // in the build directory
	sockets   []string
	onRequest func() // called before the app answers axe
	onLoad    string // what the app answers to a thunk, if not OK
	onText    func(text string) (answer string)
}

// stepBuildRunner calls a step before it answers.
type stepBuildRunner struct {
	fakeBuildRunner
	onFetch, onBuild func(context.Context) error
}

func (r *stepBuildRunner) FetchBuildSettings(ctx context.Context, args []string) ([]byte, error) {
	if err := r.onFetch(ctx); err != nil {
		return nil, err
	}
	return r.fakeBuildRunner.FetchBuildSettings(ctx, args)
}

func (r *stepBuildRunner) Build(ctx context.Context, _ []string) ([]byte, error) {
	return []byte("the output of xcodebuild"), r.onBuild(ctx)
}

// codeKeepingToolchain compiles sources to a file with their code, which tells what an app shows.
type codeKeepingToolchain struct {
	sessionToolchainRunner
	err error
}

func (r *codeKeepingToolchain) CompileSwift(_ context.Context, args []string) ([]byte, error) {
	if r.err != nil {
		return []byte("the output of swiftc"), r.err
	}
	output := args[slices.Index(args, "-o")+1]
	var code []byte
	for _, arg := range args {
		if arg != output && (filepath.Ext(arg) == ".swift" || filepath.Ext(arg) == ".o") {
			content, err := os.ReadFile(arg)
			if err != nil {
				return nil, err
			}
			code = append(code, content...)
		}
	}
	return nil, os.WriteFile(output, code, 0o644)
}

// newServeFixture starts serve after configure.
func newServeFixture(t *testing.T, configure func(*serveFixture)) *serveFixture {
	t.Helper()
	dir := t.TempDir()
	pc, _, copier := setupSimRuntimeStreamTestProject(t, dir)
	f := &serveFixture{
		t: t, dir: dir, source: writeFixtureFile(t, dir, "HogeView.swift", serveTestSource),
		other:   writeFixtureFile(t, dir, "FugaView.swift", strings.ReplaceAll(serveTestSource, "Hoge", "Fuga")),
		runtime: newFakeSimRuntimeManager(), xcode: newFakeSimRuntimeManager(),
		build: &stepBuildRunner{
			fakeBuildRunner: fakeBuildRunner{fetchOutput: []byte(testModuleSettings)}, onFetch: nothing, onBuild: nothing,
		},
		swift:  &codeKeepingToolchain{sessionToolchainRunner: sessionToolchainRunner{sdkPathResult: "/fake/sdk"}},
		loaded: make(chan string, 64), onRequest: func() {},
		onText: func(string) string { return "NO_FOCUS" },
	}
	load := func(dylib string) {
		code, err := os.ReadFile(dylib)
		if err != nil {
			t.Error(err)
		}
		f.loaded <- string(code)
	}
	f.runtime.onLaunch = func(launch runtimeLaunchCall) { load(thunkIn(t, launch.env)) }
	f.xcode.onLaunch = f.runtime.onLaunch
	for _, udid := range []string{"SIMRUNTIME-UDID", "SIMRUNTIME-UDID-2"} {
		dirs, err := newPreviewDirs(pc.PrimaryPath(), udid)
		if err != nil {
			t.Fatal(err)
		}
		f.app = filepath.Join(dirs.Build, "Build", "Products", "Debug-iphonesimulator", "TestModule.app")
		if err := os.MkdirAll(f.app, 0o755); err != nil {
			t.Fatal(err)
		}
		f.sockets = append(f.sockets, dirs.Socket)
		startFakeSocketCustom(t, dirs.Socket, func(conn net.Conn) {
			if scanner := bufio.NewScanner(conn); scanner.Scan() {
				f.onRequest()
				if encoded, ok := strings.CutPrefix(scanner.Text(), "TYPE "); ok {
					text, err := base64.StdEncoding.DecodeString(encoded)
					if err != nil {
						t.Error(err)
					}
					_, _ = fmt.Fprintln(conn, f.onText(string(text))) //nolint:gosec // G705 false positive: a socket, not HTML
				} else if f.onLoad != "" {
					_, _ = fmt.Fprintln(conn, f.onLoad)
				} else {
					acceptReload(conn, scanner.Text(), []func(string){load})
				}
			}
		})
	}
	if configure != nil {
		configure(f)
	}

	f.commands = make(chan *pb.Command)
	served := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		served <- runServeWithDeps(ctx, Options{PC: pc, MaxThunkFiles: 32}, f.commands, f.events.emit, serviceDeps{
			runners: runners{build: f.build, toolchain: f.swift, copier: copier, sources: &errSourceLister{err: errors.New("not a git repository")}},
			resolveDevice: func(_ context.Context, udid string) (string, string, bool, error) {
				if !slices.Contains([]string{"AXE-UDID", "XCODE-UDID"}, udid) {
					return "", "", false, fmt.Errorf("%w: %s not found", platform.ErrDeviceUnavailable, udid)
				}
				return udid, "", udid == "XCODE-UDID", nil
			},
			newRuntime: func(_ context.Context, deviceSet string) (simruntime.Manager, error) {
				if deviceSet == "" {
					return f.xcode, nil
				}
				if want, err := platform.AxeDeviceSetPath(); err != nil || deviceSet != want {
					t.Errorf("device set = %q, want %q (%v)", deviceSet, want, err)
				}
				return f.runtime, nil
			},
			newWatcher: defaultServiceDeps(nil).newWatcher,
		})
	}()
	f.end = func() error {
		cancel()
		err := <-served
		served <- err
		return err
	}
	t.Cleanup(func() { _ = f.end() })
	return f
}

// send sends a command for a stream. Its payload is given as JSON, which is short.
func (f *serveFixture) send(streamID, payload string) {
	f.t.Helper()
	command := &pb.Command{}
	if err := protojson.Unmarshal(fmt.Appendf(nil, "{\"streamId\":%q,%s}", streamID, payload), command); err != nil {
		f.t.Fatal(err)
	}
	select {
	case f.commands <- command:
	case <-time.After(time.Minute):
		f.t.Fatalf("serve does not take the command %v", command)
	}
}

func (f *serveFixture) sendShow(streamID, file string, preview, number int) {
	f.t.Helper()
	f.send(streamID, fmt.Sprintf(`"show":{"file":%q,"previewIndex":%d,"number":%d}`, file, preview, number))
}

func (f *serveFixture) add(streamID, file string) {
	f.t.Helper()
	f.send(streamID, fmt.Sprintf(`"addStream":{"file":%q,"deviceType":"iPhone-16-Pro","runtime":"iOS-18-2"}`, file))
}

// edit replaces text in the source, as an editor does.
func (f *serveFixture) edit(text, by string) {
	f.t.Helper()
	code, err := os.ReadFile(f.source)
	if err != nil || !bytes.Contains(code, []byte(text)) {
		f.t.Fatalf("%q is not in %s, %v", text, code, err)
	}
	if err := os.WriteFile(f.source, bytes.Replace(code, []byte(text), []byte(by), 1), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// wait returns the first event that matches.
func (f *serveFixture) wait(what string, match func(*pb.Event) bool) *pb.Event {
	f.t.Helper()
	// Without prebuilt helpers, as on CI, the first stream waits until they are built.
	for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(5 * time.Millisecond) {
		events := f.events.all()
		if i := slices.IndexFunc(events, match); i >= 0 {
			return events[i]
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("no event for: %s; got %v", what, f.events.statuses("a"))
		}
	}
}

// start adds a stream and waits until it shows the first preview.
func (f *serveFixture) start(streamID string) {
	f.t.Helper()
	f.add(streamID, f.source)
	f.wait("the start of "+streamID, func(e *pb.Event) bool { return e.GetStreamId() == streamID && e.GetStreamStarted() != nil })
	f.shows("HogeView()")
}

// shows waits until an app loads a thunk with the code, and returns the thunks before it.
func (f *serveFixture) shows(code string) (before []string) {
	f.t.Helper()
	for {
		select {
		case loaded := <-f.loaded:
			if strings.Contains(loaded, code) {
				return before
			}
			before = append(before, loaded)
		case <-time.After(time.Minute):
			f.t.Fatalf("no app shows %s, but %q; phases: %q", code, before, f.phases("a"))
		}
	}
}

// phases returns the phases that a stream has reported.
func (f *serveFixture) phases(streamID string) []string { return f.events.phases(streamID) }

// ends returns how a stream has ended: the reason, message and diagnostic of each event about it.
func (f *serveFixture) ends(streamID string) [][3]string {
	var ends [][3]string
	for _, e := range f.events.of(streamID) {
		if s := e.GetStreamStopped(); s != nil {
			ends = append(ends, [3]string{s.GetReason(), s.GetMessage(), s.GetDiagnostic()})
		}
	}
	return ends
}

func (f *serveFixture) waitForEnd(streamID string) {
	f.t.Helper()
	f.wait("the end of "+streamID, func(e *pb.Event) bool { return e.GetStreamId() == streamID && e.GetStreamStopped() != nil })
}

// stopped returns the sessions whose simulators were given back.
func (f *serveFixture) stopped() []string {
	f.runtime.mu.Lock()
	defer f.runtime.mu.Unlock()
	return slices.Sorted(slices.Values(f.runtime.stopped))
}

// appsEnded returns the sessions in which axe has ended the app since the last call.
func (f *serveFixture) appsEnded() []string {
	f.runtime.mu.Lock()
	defer f.runtime.mu.Unlock()
	ended := slices.Sorted(slices.Values(f.runtime.terminated))
	f.runtime.terminated = nil
	return ended
}

func TestServe_ShowsAPreview(t *testing.T) {
	t.Parallel()
	f := newServeFixture(t, nil)
	f.start("a")

	// The previous build does not have the file.
	if got, want := f.phases("a"), []string{"booting", "reusing_build", "compiling_thunk", "building", "compiling_thunk", "installing", "running"}; !slices.Equal(got, want) {
		t.Errorf("phases = %q, want %q", got, want)
	}
	started := f.wait("the start", func(e *pb.Event) bool { return e.GetStreamStarted() != nil })
	if got, want := started.GetStreamStarted(), (&pb.StreamStarted{PreviewTitles: []string{"", ""}, DeviceUdid: "SIMRUNTIME-UDID", DeviceSet: axeDeviceSet(t), File: f.source}); !proto.Equal(got, want) {
		t.Errorf("started with %v, want %v", got, want)
	}
	want := simruntime.CreateSessionRequest{DeviceType: "iPhone-16-Pro", Runtime: "iOS-18-2"}
	if got := f.runtime.createReqs; !reflect.DeepEqual(got, []simruntime.CreateSessionRequest{want}) {
		t.Errorf("sessions = %+v, want %+v", got, want)
	}
	if got := takeLaunches(f.runtime); len(got) != 1 || got[0].bundleID != "axe.com.example.TestModule" || got[0].sessionID != "session-1" {
		t.Errorf("launches = %+v", got)
	}

	// A simulator that is used again may still run the app, which would keep its old code.
	if got := f.appsEnded(); !slices.Equal(got, []string{"session-1"}) {
		t.Errorf("before the launch, apps ended in %q", got)
	}

	f.runtime.frames <- simruntime.VideoFrame{JPEG: []byte("jpeg")}
	frame := f.wait("a frame", func(e *pb.Event) bool { return e.GetJpeg() != nil })
	if got := string(frame.GetJpeg()); got != "jpeg" {
		t.Errorf("frame = %q", got)
	}
}

func axeDeviceSet(t *testing.T) string {
	t.Helper()
	path, err := platform.AxeDeviceSetPath()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// A client can ask for one simulator, like the user with --device. Those of Xcode need another runtime.
func TestServe_UsesTheSimulatorOfTheClient(t *testing.T) {
	t.Parallel()
	for udid, runtimeOf := range map[string]func(*serveFixture) (used, other *fakeSimRuntimeManager){
		"AXE-UDID":   func(f *serveFixture) (used, other *fakeSimRuntimeManager) { return f.runtime, f.xcode },
		"XCODE-UDID": func(f *serveFixture) (used, other *fakeSimRuntimeManager) { return f.xcode, f.runtime },
	} {
		t.Run(udid, func(t *testing.T) {
			t.Parallel()
			f := newServeFixture(t, nil)
			used, other := runtimeOf(f)
			f.send("a", fmt.Sprintf(`"addStream":{"file":%q,"deviceType":"iPhone-16-Pro","runtime":"iOS-18-2","deviceUdid":%q}`, f.source, udid))
			f.shows("HogeView()")
			if got := used.createReqs; len(got) != 1 || got[0].DeviceUDID != udid {
				t.Errorf("sessions = %+v, want one on %s", got, udid)
			}
			if got := other.createReqs; len(got) != 0 {
				t.Errorf("sessions on the other simulators = %+v", got)
			}
			f.send("a", `"removeStream":{}`)
			f.waitForEnd("a")
			if err := f.end(); err != nil {
				t.Error(err)
			}
			if !slices.Equal(used.stopped, []string{"session-1"}) || !used.isShutDown() {
				t.Errorf("stopped sessions = %q, shut down = %v", used.stopped, used.isShutDown())
			}
		})
	}

	f := newServeFixture(t, nil)
	f.send("a", fmt.Sprintf(`"addStream":{"file":%q,"deviceUdid":"GONE"}`, f.source))
	f.waitForEnd("a")
	if got := f.ends("a"); len(got) != 1 || got[0][0] != "device_unavailable" || !strings.Contains(got[0][1], "GONE not found") {
		t.Errorf("ends = %q, want that the simulator is not there", got)
	}
}

// The first build takes minutes, in which the client must not show something else. It is the same for a
// stream that waits for the build of another one.
func TestServe_TellsThatTheAppIsBuilding(t *testing.T) {
	t.Parallel()
	built := make(chan struct{})
	f := newServeFixture(t, func(f *serveFixture) {
		if err := os.Remove(f.app); err != nil {
			t.Fatal(err)
		}
		f.build.onBuild = func(ctx context.Context) error {
			select {
			case <-built:
				return os.MkdirAll(f.app, 0o755)
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	})
	for _, streamID := range []string{"a", "b"} {
		f.add(streamID, f.source)
		waitForCondition(t, time.Minute, func() bool { return slices.Equal(f.phases(streamID), []string{"booting", "building"}) })
	}
	close(built)
	for _, streamID := range []string{"a", "b"} {
		f.wait("the start of "+streamID, func(e *pb.Event) bool { return e.GetStreamId() == streamID && e.GetStreamStarted() != nil })
		if got := f.phases(streamID); slices.Contains(got, "reusing_build") {
			t.Errorf("phases = %q, although there was a build", got)
		}
	}
}

func TestServe_StartsWithTheWantedPreview(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		index, want int
	}{
		"the second one":               {1, 1},
		"one that an edit has removed": {2, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newServeFixture(t, nil)
			f.send("a", fmt.Sprintf(`"addStream":{"file":%q,"deviceType":"iPhone-16-Pro","runtime":"iOS-18-2","previewIndex":%d}`, f.source, test.index))
			if loaded := <-f.loaded; strings.Contains(loaded, ".padding(7)") != (test.want == 1) {
				t.Errorf("the app shows %s, want preview %d", loaded, test.want)
			}
			started := f.wait("the start", func(e *pb.Event) bool { return e.GetStreamStarted() != nil })
			if got := started.GetStreamStarted().GetPreviewIndex(); int(got) != test.want {
				t.Errorf("started with %v, want preview %d", started, test.want)
			}
		})
	}
}

func TestServe_Commands(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]func(*testing.T, *serveFixture){
		"another preview": func(_ *testing.T, f *serveFixture) {
			f.sendShow("a", f.source, 1, 1)
			f.wait("the chosen preview", func(e *pb.Event) bool { return e.GetStreamStarted().GetPreviewIndex() == 1 })
			f.shows(".padding(7)")
		},
		"an edit of the file": func(_ *testing.T, f *serveFixture) {
			f.edit("HogeView() }", "HogeView().opacity(0.5) }")
			f.shows(".opacity(0.5)")
		},
		"another preview that an edit has added": func(_ *testing.T, f *serveFixture) {
			f.edit("HogeView() }", "HogeView().opacity(0.5) }\n#Preview { HogeView().blur(3) }")
			f.shows(".opacity(0.5)")
			f.wait("the number of previews", func(e *pb.Event) bool { return len(e.GetStreamStarted().GetPreviewTitles()) == 3 })
			f.sendShow("a", f.source, 1, 1)
			f.shows(".blur(3)")
		},
		"a preview that is not there": func(_ *testing.T, f *serveFixture) {
			f.sendShow("a", f.source, 1, 1)
			f.shows(".padding(7)")
			f.sendShow("a", f.source, 9, 2)
			f.shows("HogeView()")
			f.wait("the first preview", func(e *pb.Event) bool {
				return e.GetStreamStarted().GetShow() == 2 && e.GetStreamStarted().GetPreviewIndex() == 0
			})
		},
		"the preview that is there": func(t *testing.T, f *serveFixture) {
			before := len(f.phases("a"))
			f.sendShow("a", f.source, 0, 1)
			f.wait("the answer", func(e *pb.Event) bool { return e.GetStreamStarted().GetShow() == 1 })
			if got := f.phases("a")[before:]; len(got) != 0 {
				t.Errorf("phases = %q, want no reload", got)
			}
		},
		"a certain preview of another file": func(_ *testing.T, f *serveFixture) {
			f.sendShow("a", f.other, 1, 1)
			f.shows("FugaView().padding(7)")
			f.wait("the chosen preview", func(e *pb.Event) bool {
				return e.GetStreamStarted().GetFile() == f.other && e.GetStreamStarted().GetPreviewIndex() == 1
			})
		},
		"new titles": func(_ *testing.T, f *serveFixture) {
			f.edit("#Preview { HogeView().padding(7) }", `#Preview("Large") { HogeView().padding(7) }`)
			f.wait("the title", func(e *pb.Event) bool {
				return slices.Equal(e.GetStreamStarted().GetPreviewTitles(), []string{"", "Large"})
			})
		},
		"an edit that removes all previews": func(_ *testing.T, f *serveFixture) {
			f.edit("#Preview { HogeView().padding(7) }\n", "")
			f.edit("#Preview { HogeView() }\n", "")
			f.wait("the number of previews", func(e *pb.Event) bool {
				return e.GetStreamStarted() != nil && len(e.GetStreamStarted().GetPreviewTitles()) == 0
			})
		},
		"an edit that removes the shown preview": func(_ *testing.T, f *serveFixture) {
			f.sendShow("a", f.source, 1, 1)
			f.shows(".padding(7)")
			f.edit("#Preview { HogeView().padding(7) }\n", "")
			f.shows("HogeView()")
		},
		"another file": func(t *testing.T, f *serveFixture) {
			before := len(f.phases("a"))
			f.send("a", fmt.Sprintf(`"show":{"file":%q}`, f.other))
			f.shows("FugaView()")
			f.sendShow("a", f.other, 1, 2)
			f.shows("FugaView().padding(7)")
			f.source = f.other
			f.edit(".padding(7)", ".padding(8)")
			f.shows("FugaView().padding(8)")
			reload := []string{"compiling_thunk", "running"}
			f.wait("the result of the edit", func(*pb.Event) bool { return len(f.phases("a")[before:]) >= 3*len(reload) })
			if got, want := f.phases("a")[before:], slices.Repeat(reload, 3); !slices.Equal(got, want) {
				t.Errorf("phases = %q, want %q, without a build for code that the app has", got, want)
			}

			f.send("a", `"removeStream":{}`)
			f.waitForEnd("a")
			thunks, err := filepath.Glob(filepath.Join(filepath.Dir(thunkIn(t, takeLaunches(f.runtime)[0].env)), "*.dylib"))
			if err != nil || len(thunks) != 2 {
				t.Errorf("after three hot reloads, the libraries %q are left, want the last two", thunks)
			}
		},
		"another file with one preview": func(t *testing.T, f *serveFixture) {
			single := strings.Replace(serveTestSource, "#Preview { HogeView().padding(7) }\n", "", 1)
			piyo := writeFixtureFile(t, f.dir, "PiyoView.swift", strings.ReplaceAll(single, "Hoge", "Piyo"))
			f.send("a", fmt.Sprintf(`"show":{"file":%q}`, piyo))
			f.shows("PiyoView()")
			f.wait("the number of its previews", func(e *pb.Event) bool {
				return e.GetStreamStarted() != nil && len(e.GetStreamStarted().GetPreviewTitles()) == 1
			})
		},
		"another file that has nothing to show": func(t *testing.T, f *serveFixture) {
			before := len(f.phases("a"))
			f.send("a", fmt.Sprintf(`"show":{"file":%q}`, writeFixtureFile(t, f.dir, "Text.swift", "import SwiftUI\n")))
			f.wait("the failure", func(*pb.Event) bool { return slices.Contains(f.phases("a")[before:], "switch_failed") })
			f.edit("HogeView() }", "HogeView().opacity(0.5) }")
			f.shows(".opacity(0.5)")
			if got := f.ends("a"); len(got) != 0 {
				t.Errorf("the stream ended with %q", got)
			}
		},
		"a file in a new folder": func(t *testing.T, f *serveFixture) {
			f.source = filepath.Join(f.dir, "Features", "Piyo", "PiyoView.swift")
			if err := os.MkdirAll(filepath.Dir(f.source), 0o755); err != nil {
				t.Fatal(err)
			}
			writeFixtureFile(t, filepath.Dir(f.source), "PiyoView.swift", strings.ReplaceAll(serveTestSource, "Hoge", "Piyo"))
			f.send("a", fmt.Sprintf(`"show":{"file":%q}`, f.source))
			f.shows("PiyoView()")
			time.Sleep(time.Second) // after a switch, the stream looks for changes by itself
			f.edit("PiyoView() }", "PiyoView().opacity(0.5) }")
			f.shows(".opacity(0.5)")
		},
		"rebuild": func(t *testing.T, f *serveFixture) {
			built := make(chan struct{})
			f.build.onBuild = func(context.Context) error { close(built); return nil }
			before := len(f.phases("a"))
			f.send("a", `"forceRebuild":{}`)
			<-built
			waitForLaunches(t, f.runtime, 2)
			f.wait("the phase after the rebuild", func(*pb.Event) bool { return slices.Contains(f.phases("a")[before:], "running") })
			if got := f.phases("a")[before:]; got[0] != "building" {
				t.Errorf("phases of the rebuild = %q, want building first", got)
			}
		},
		"text": func(t *testing.T, f *serveFixture) {
			f.send("a", `"input":{"text":{"value":"hoge"}}`)
			waitForCondition(t, time.Minute, func() bool {
				f.runtime.mu.Lock()
				defer f.runtime.mu.Unlock()
				return reflect.DeepEqual(f.runtime.inputs, []simruntime.InputEvent{{Text: "hoge"}})
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newServeFixture(t, nil)
			f.start("a")
			test(t, f)
		})
	}
}

// A user who moves on to a third file while axe is busy wants to see the third.
func TestServe_LastSwitchWinsWhileBusy(t *testing.T) {
	t.Parallel()
	f := newServeFixture(t, nil)
	f.start("a")
	building, built := make(chan struct{}), make(chan struct{})
	var first sync.Once
	f.build.onBuild = func(context.Context) error {
		first.Do(func() { close(building); <-built })
		return nil
	}
	f.send("a", `"forceRebuild":{}`)
	<-building
	for _, name := range []string{"Fuga", "Piyo"} {
		f.send("a", fmt.Sprintf(`"show":{"file":%q}`, writeFixtureFile(t, f.dir, name+"View.swift", strings.ReplaceAll(serveTestSource, "Hoge", name))))
	}
	f.sendShow("unknown", f.source, 1, 1) // serve has read the commands before this one
	close(built)
	for _, code := range f.shows("PiyoView()") {
		if strings.Contains(code, "FugaView()") {
			t.Error("the file in between was shown")
		}
	}
}

// Every failure ends the stream with one event that tells why, and gives the simulator back.
func TestServe_Failures(t *testing.T) {
	t.Parallel()
	failed := errors.New("out of order")
	started := func(then func(*serveFixture)) func(*serveFixture) {
		return func(f *serveFixture) {
			f.start("a")
			then(f)
		}
	}
	for name, test := range map[string]struct {
		configure func(*serveFixture)
		run       func(*serveFixture)
		want      [3]string
		stopped   []string
	}{
		"nothing to preview": {
			configure: func(f *serveFixture) { writeFixtureFile(f.t, f.dir, "HogeView.swift", "import SwiftUI\n") },
			want:      [3]string{"build_error", "HogeView.swift: no #Preview blocks found", ""},
		},
		"no simulator": {
			configure: func(f *serveFixture) { f.runtime.createErr = failed },
			want:      [3]string{"resource_error", "creating simruntime session: out of order", ""},
		},
		"build settings": {
			configure: func(f *serveFixture) { f.build.onFetch = func(context.Context) error { return failed } },
			want:      [3]string{"build_error", "Build failed", "out of order"}, stopped: []string{"session-1"},
		},
		"code that swiftc rejects": {
			configure: func(f *serveFixture) { f.swift.err = failed },
			want:      [3]string{"build_error", "the output of swiftc", ""}, stopped: []string{"session-1"},
		},
		"bug in the boot": {
			configure: func(f *serveFixture) { f.runtime.onCreate = func(context.Context) error { panic("out of order") } },
			want:      [3]string{"internal_error", "out of order", ""},
		},
		"bug in the build": {
			configure: func(f *serveFixture) { f.build.onFetch = func(context.Context) error { panic("out of order") } },
			want:      [3]string{"internal_error", "out of order", ""}, stopped: []string{"session-1"},
		},
		"install": {
			configure: func(f *serveFixture) { f.runtime.installErr = failed },
			want:      [3]string{"install_error", "out of order", ""}, stopped: []string{"session-1"},
		},
		"launch": {
			configure: func(f *serveFixture) { f.runtime.failLaunches = 9 },
			want:      [3]string{"runtime_error", "launch failed", ""}, stopped: []string{"session-1"},
		},
		"no video": {
			configure: func(f *serveFixture) { f.runtime.watchVideoErr = failed },
			want:      [3]string{"runtime_error", "out of order", ""}, stopped: []string{"session-1"},
		},
		"end of the video": {
			run:  started(func(f *serveFixture) { close(f.runtime.frames) }),
			want: [3]string{"runtime_error", "video stream ended unexpectedly", ""}, stopped: []string{"session-1"},
		},
		"end of the video before the event that says why": {
			run: started(func(f *serveFixture) {
				close(f.runtime.frames)
				time.Sleep(50 * time.Millisecond)
				f.runtime.events <- simruntime.Event{Error: &simruntime.ErrorEvent{Message: "simulator died"}}
			}),
			want: [3]string{"runtime_error", "simulator died", ""}, stopped: []string{"session-1"},
		},
		"end of the events": {
			run:  started(func(f *serveFixture) { close(f.runtime.events) }),
			want: [3]string{"runtime_error", "event stream ended unexpectedly", ""}, stopped: []string{"session-1"},
		},
		"error of the simulator": {
			run: started(func(f *serveFixture) {
				f.runtime.events <- simruntime.Event{Error: &simruntime.ErrorEvent{Message: "simulator died"}}
			}),
			want: [3]string{"runtime_error", "simulator died", ""}, stopped: []string{"session-1"},
		},
		"stop of the simulator": {
			run: started(func(f *serveFixture) {
				f.runtime.events <- simruntime.Event{Stopped: &simruntime.StoppedEvent{Reason: "shut down"}}
			}),
			want: [3]string{"runtime_error", "shut down", ""}, stopped: []string{"session-1"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newServeFixture(t, test.configure)
			if test.run == nil {
				test.run = func(f *serveFixture) { f.add("a", f.source) }
			}
			test.run(f)
			f.waitForEnd("a")
			waitForCondition(t, time.Minute, func() bool { return slices.Equal(f.stopped(), test.stopped) })

			f.send("a", `"removeStream":{}`) // the extension removes the card afterwards
			if err := f.end(); err != nil {
				t.Error(err)
			}
			ends := f.ends("a")
			if len(ends) != 1 || ends[0][0] != test.want[0] || !strings.Contains(ends[0][1], test.want[1]) || !strings.Contains(ends[0][2], test.want[2]) {
				t.Errorf("the stream ended with %q, want %q", ends, test.want)
			}
		})
	}
}

// Otherwise the simulator helper would keep running, and so would the app on a simulator of Xcode.
func TestServe_EndsAfterAStreamThatHasFailed(t *testing.T) {
	t.Parallel()
	stopping, goOn := make(chan struct{}), make(chan struct{})
	f := newServeFixture(t, func(f *serveFixture) {
		f.runtime.onStop = func() { close(stopping); <-goOn }
	})
	f.start("a")
	close(f.runtime.frames)
	<-stopping

	ended := make(chan error, 1)
	go func() { ended <- f.end() }()
	select {
	case err := <-ended:
		close(goOn)
		t.Fatalf("serve ended before its stream, with %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if f.runtime.isShutDown() {
		t.Error("the simulators are given back before the end of the stream")
	}
	close(goOn)
	if err := <-ended; err != nil || !slices.Equal(f.stopped(), []string{"session-1"}) {
		t.Errorf("serve ended with %v, stopped sessions = %q", err, f.stopped())
	}
}

func TestServe_BootsDuringTheBuild(t *testing.T) {
	t.Parallel()
	f := newServeFixture(t, func(f *serveFixture) {
		if err := os.Remove(f.app); err != nil {
			t.Fatal(err)
		}
		boot, build := atTheSameTime()
		f.runtime.onCreate = boot
		f.build.onBuild = func(ctx context.Context) error {
			return errors.Join(build(ctx), os.MkdirAll(f.app, 0o755))
		}
	})
	f.add("a", f.source)
	f.wait("the start", func(e *pb.Event) bool { return e.GetStreamStarted() != nil || e.GetStreamStopped() != nil })
	if ends := f.ends("a"); ends != nil {
		t.Errorf("the stream ended with %q", ends)
	}
}

// Whichever part of the start fails also ends the other one. The client learns of it once, and nothing
// about the stream afterwards, because a phase would replace the error on the screen.
func TestServe_EndsDuringTheStart(t *testing.T) {
	t.Parallel()
	succeeds := func(context.Context) error { return nil }
	fails := func(context.Context) error { return errors.New("out of order") }
	untilEnded := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	for name, tt := range map[string]struct {
		boot, settings, build func(context.Context) error
		stop                  func(*serveFixture) // once both parts run
		ends                  [][3]string
		stopped               []string
	}{
		"build fails during the boot": {
			boot: untilEnded, settings: succeeds, build: fails,
			ends: [][3]string{{"build_error", "Build failed", "xcodebuild build failed: out of order\nthe output of xcodebuild"}},
		},
		"build fails after the boot": {
			boot: succeeds, settings: succeeds, build: fails,
			ends:    [][3]string{{"build_error", "Build failed", "xcodebuild build failed: out of order\nthe output of xcodebuild"}},
			stopped: []string{"session-1"},
		},
		"boot fails during the build": {
			boot: fails, settings: succeeds, build: untilEnded,
			ends: [][3]string{{"resource_error", "creating simruntime session: out of order", ""}},
		},
		"boot fails right before the build": {
			boot: fails, settings: func(ctx context.Context) error { <-ctx.Done(); return nil }, build: untilEnded,
			ends: [][3]string{{"resource_error", "creating simruntime session: out of order", ""}},
		},
		"user removes the stream": {
			boot: untilEnded, settings: succeeds, build: untilEnded,
			stop: func(f *serveFixture) { f.send("a", `"removeStream":{}`); f.waitForEnd("a") },
			ends: [][3]string{{"removed", "", ""}},
		},
		"serve ends": {
			boot: untilEnded, settings: succeeds, build: untilEnded,
			stop: func(f *serveFixture) { _ = f.end() },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bootStarts, buildStarts := atTheSameTime()
			both := make(chan struct{})
			reported := make(chan struct{})
			f := newServeFixture(t, func(f *serveFixture) {
				if err := os.Remove(f.app); err != nil {
					t.Fatal(err)
				}
				f.runtime.onCreate = func(ctx context.Context) error {
					if err := bootStarts(ctx); err != nil {
						return err
					}
					close(both)
					err := tt.boot(ctx)
					if ctx.Err() != nil && tt.stop == nil { // as a boot that takes a while to end
						select {
						case <-reported:
						case <-time.After(time.Minute):
							t.Error("the failure was not reported before the boot had ended")
						}
					}
					return err
				}
				f.build.onFetch = func(ctx context.Context) error {
					if err := buildStarts(ctx); err != nil {
						return err
					}
					return tt.settings(ctx)
				}
				f.build.onBuild = tt.build
			})
			f.add("a", f.source)
			if tt.stop != nil {
				select {
				case <-both:
				case <-time.After(time.Minute):
					t.Fatal("one part waits for the other")
				}
				tt.stop(f)
			} else {
				f.waitForEnd("a")
			}
			close(reported)
			if err := f.end(); err != nil {
				t.Error(err)
			}

			if got := f.ends("a"); !slices.Equal(got, tt.ends) {
				t.Errorf("the stream ended with %q, want %q", got, tt.ends)
			}
			events := f.events.of("a")
			if last := events[len(events)-1]; len(tt.ends) > 0 && last.GetStreamStopped() == nil {
				t.Errorf("after its end, the stream reported %+v", last)
			}
			if got := f.stopped(); !slices.Equal(got, tt.stopped) {
				t.Errorf("stopped %q, want %q", got, tt.stopped)
			}
		})
	}
}

// Whatever a stream is doing, its end is no failure if the user has removed it.
func TestServe_Remove(t *testing.T) {
	t.Parallel()
	// The end of the stream races with the end of its video and events, so one try is not enough.
	for _, phase := range append([]string{"boot", "build", "shown"}, slices.Repeat([]string{"load"}, 20)...) {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			reached := make(chan struct{}, 8)
			untilRemoved := func(ctx context.Context) error {
				reached <- struct{}{}
				<-ctx.Done()
				return ctx.Err()
			}
			f := newServeFixture(t, func(f *serveFixture) {
				switch phase {
				case "boot":
					f.runtime.onCreate = untilRemoved
				case "build":
					f.build.onFetch = untilRemoved
				case "load":
					f.onRequest = func() { _ = untilRemoved(t.Context()) }
				}
			})
			if phase == "shown" {
				f.start("a")
			} else {
				f.add("a", f.source)
				<-reached
			}
			f.send("a", `"removeStream":{}`)
			f.waitForEnd("a")
			if got, want := f.ends("a"), [][3]string{{"removed", "", ""}}; !slices.Equal(got, want) {
				t.Errorf("the stream ended with %q, want %q", got, want)
			}
			want := []string{"session-1"}
			if phase == "boot" {
				want = nil
			}
			if got := f.stopped(); !slices.Equal(got, want) {
				t.Errorf("stopped %q, want %q", got, want)
			}
		})
	}
}

func TestServe_TwoStreams(t *testing.T) {
	t.Parallel()
	f := newServeFixture(t, nil)
	f.start("a")
	f.start("b")
	f.add("b", "/never/read.swift") // the ID is taken

	f.appsEnded() // the ones before the launches
	f.send("a", `"removeStream":{}`)
	f.waitForEnd("a")
	if ended, stopped, want := f.appsEnded(), f.stopped(), []string{"session-1"}; !slices.Equal(ended, want) || !slices.Equal(stopped, want) {
		t.Errorf("after removing a, apps ended in %q, stopped %q, want %q", ended, stopped, want)
	}
	f.runtime.frames <- simruntime.VideoFrame{JPEG: []byte("jpeg")}
	if frame := f.wait("a frame", func(e *pb.Event) bool { return e.GetJpeg() != nil }); frame.GetStreamId() != "b" {
		t.Errorf("frame = %+v, want one of b", frame)
	}
	f.sendShow("b", f.source, 1, 1)
	f.shows(".padding(7)")
	if got := f.ends("b"); got != nil {
		t.Errorf("b ended with %q", got)
	}
}

// Serve leaves no app and no simulator behind.
func TestServe_End(t *testing.T) {
	t.Parallel()
	f := newServeFixture(t, nil)
	f.start("a")
	f.start("b")
	f.appsEnded() // the ones before the launches
	if err := f.end(); err != nil {
		t.Fatal(err)
	}
	if ended, stopped, want := f.appsEnded(), f.stopped(), []string{"session-1", "session-2"}; !slices.Equal(ended, want) || !slices.Equal(stopped, want) {
		t.Errorf("apps ended in %q, stopped %q, want %q", ended, stopped, want)
	}
	for _, socket := range f.sockets {
		if _, err := os.Lstat(socket); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is left: %v", socket, err)
		}
	}
	if !f.runtime.isShutDown() {
		t.Error("the simulators were not given back")
	}
}

// The end of serve also gives the simulators back if it could not even start.
func TestServe_ShutsDownWhenItCannotWatch(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.deps.newWatcher = func(context.Context, string, SourceLister) (*watch.SharedWatcher, error) {
		return nil, errors.New("too many open files")
	}
	if err := runServeWithDeps(t.Context(), f.opts.Options, nil, nil, f.deps); err == nil || !strings.Contains(err.Error(), "too many open files") {
		t.Errorf("error = %v, want that of the watcher", err)
	}
	if !f.runtime.isShutDown() {
		t.Error("the simulators were not given back")
	}
}

// The stream of a command may have ended while the command was on its way.
func TestServe_UnknownStreams(t *testing.T) {
	t.Parallel()
	f := newServeFixture(t, nil)
	for _, command := range []string{"show", "forceRebuild", "removeStream", "input", "check"} {
		f.send("unknown", fmt.Sprintf("%q:{}", command))
	}
	f.start("a") // serve goes on
	if got := f.events.of("unknown"); len(got) != 0 {
		t.Errorf("events = %v, want none", got)
	}
}

func TestServe_TellsWhyThePreviewIsNotShown(t *testing.T) {
	t.Parallel()
	f := newServeFixture(t, func(f *serveFixture) { f.onLoad = "PREVIEW_ERR:HogeModel is missing" })
	f.start("a")
	last := f.wait("the problem", func(e *pb.Event) bool {
		return e.GetStreamStatus().GetDiagnostic() != ""
	}).GetStreamStatus()
	if last.GetPhase() != "running" || !strings.Contains(last.GetDiagnostic(), "HogeModel is missing") {
		t.Errorf("status = %v, want running with the reason", last)
	}
}

func TestServe_Text(t *testing.T) {
	t.Parallel()
	typed := make(chan string, 9)
	hasFocus := atomic.Bool{}
	hasFocus.Store(true)
	f := newServeFixture(t, func(f *serveFixture) {
		f.onText = func(text string) string {
			if !hasFocus.Load() {
				return "NO_FOCUS"
			}
			typed <- text
			return "OK"
		}
	})
	f.start("a")
	keys := func() []simruntime.InputEvent {
		f.runtime.mu.Lock()
		defer f.runtime.mu.Unlock()
		return slices.Clone(f.runtime.inputs)
	}

	for _, text := range []string{"a", "日本", "\n", "\b"} {
		value, err := json.Marshal(text)
		if err != nil {
			t.Fatal(err)
		}
		f.send("a", `"input":{"text":{"value":`+string(value)+`}}`)
	}
	waitForCondition(t, time.Minute, func() bool { return len(keys()) == 2 })
	if got, want := keys(), []simruntime.InputEvent{{Text: "\n"}, {Text: "\b"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("keys = %v, want %v", got, want)
	}
	if got := []string{<-typed, <-typed}; !slices.Equal(got, []string{"a", "日本"}) || len(typed) > 0 {
		t.Errorf("inserted %q and %d more", got, len(typed))
	}

	hasFocus.Store(false)
	f.send("a", `"input":{"text":{"value":"b"}}`)
	waitForCondition(t, time.Minute, func() bool { return slices.Contains(keys(), simruntime.InputEvent{Text: "b"}) })

	f.runtime.mu.Lock()
	f.runtime.inputErr = fmt.Errorf("%w: cannot type", simdevice.ErrNoKey)
	f.runtime.mu.Unlock()
	f.send("a", `"input":{"text":{"value":"語"}}`)
	status := f.wait("the error", func(e *pb.Event) bool { return e.GetInputStatus() != nil })
	if got := status.GetInputStatus().GetError(); got != codegen.ErrNoFocus.Error() {
		t.Errorf("error = %v, want that no text field has the focus", got)
	}
}
