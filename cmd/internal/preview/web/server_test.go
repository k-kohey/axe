package web

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/k-kohey/axe/internal/platform"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
)

const (
	hogeFile = "/app/HogeView.swift"
	fugaFile = "/app/FugaView.swift"

	iPhone = "com.apple.CoreSimulator.SimDeviceType.iPhone-17-Pro"
	iPad   = "com.apple.CoreSimulator.SimDeviceType.iPad-mini"
	iOS    = "com.apple.CoreSimulator.SimRuntime.iOS-27-0"
)

// serveFake plays preview.Serve: the test takes the commands of a server and sends events.
type serveFake struct {
	*server
	t       *testing.T
	savedAt time.Time // see save
	// builtAt is when another build system has built the app.
	builtAt time.Time
	err     error
	udid    string // of the simulator that the user has named, or the default one
	// isDefault is for udid.
	isDefault bool
}

func newServeFake(t *testing.T) *serveFake {
	t.Helper()
	f := &serveFake{t: t}
	f.server = newServer(sources{
		files: func(context.Context) []file { return []file{{hogeFile, "HogeView.swift"}} },
		devices: func(context.Context) ([]platform.AvailableDeviceType, error) {
			return []platform.AvailableDeviceType{{Identifier: iPhone, Name: "iPhone 17 Pro", Runtimes: []platform.AvailableRuntime{{Identifier: iOS, Name: "iOS 27.0"}}}}, f.err
		},
		choose: func() (platform.DeviceChoice, error) {
			return platform.DeviceChoice{UDID: f.udid, DeviceType: iPhone, Runtime: iOS, IsDefault: f.isDefault}, f.err
		},
		savedAt: func(context.Context) time.Time {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.savedAt
		},
		builtAt: func() time.Time { return f.builtAt },
	})
	return f
}

// save plays an edit of a Swift file, which is also newer than a stream that starts at the same time.
func (f *serveFake) save() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.savedAt = time.Now().Add(time.Second)
}

// command takes the next command.
func (f *serveFake) command() *pb.Command {
	f.t.Helper()
	synctest.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.commands) == 0 {
		f.t.Fatal("there is no command")
	}
	next := f.commands[0]
	f.commands = f.commands[1:]
	return next
}

func (f *serveFake) expectNoCommand() {
	f.t.Helper()
	synctest.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.commands) > 0 {
		f.t.Errorf("commands = %v, want none", f.commands)
	}
}

// expectStream takes the command that starts a stream, and returns its ID.
func (f *serveFake) expectStream(file, deviceType, udid string) string {
	f.t.Helper()
	command := f.command()
	want := &pb.AddStream{File: file, DeviceType: deviceType, Runtime: iOS}
	if udid != "" {
		want.DeviceUdid = &udid
	}
	if !proto.Equal(command.GetAddStream(), want) {
		f.t.Errorf("command = %v, want a stream like %v", command, want)
	}
	return command.GetStreamId()
}

func (f *serveFake) expectEnd(stream string) {
	f.t.Helper()
	if command := f.command(); command.GetStreamId() != stream || command.GetRemoveStream() == nil {
		f.t.Errorf("command = %v, want the end of %s", command, stream)
	}
}

// show creates a preview without naming a device, and returns its ID and that of its stream.
func (f *serveFake) show(file string) (id, stream string) {
	f.t.Helper()
	id = f.create(&pb.PreviewRequest{File: file}).GetId()
	return id, f.expectStream(file, iPhone, f.udid)
}

func (f *serveFake) status(stream, phase, diagnostic string) {
	f.handle(&pb.Event{StreamId: stream, Payload: &pb.Event_StreamStatus{StreamStatus: &pb.StreamStatus{Phase: phase, Diagnostic: diagnostic}}})
}

func (f *serveFake) started(stream string) { f.startedWith(stream, hogeFile, 0) }

// startedWith tells that the stream shows a #Preview of the file.
func (f *serveFake) startedWith(stream, file string, preview int32) {
	f.handle(&pb.Event{StreamId: stream, Payload: &pb.Event_StreamStarted{StreamStarted: &pb.StreamStarted{
		PreviewCount: 2, DeviceUdid: "UDID", DeviceSet: "/Device Set", File: file, PreviewIndex: preview,
	}}})
	f.status(stream, "running", "")
}

func (f *serveFake) fail(stream, reason, message, diagnostic string) {
	f.handle(&pb.Event{StreamId: stream, Payload: &pb.Event_StreamStopped{StreamStopped: &pb.StreamStopped{Reason: reason, Message: message, Diagnostic: diagnostic}}})
}

func (f *serveFake) draw(stream, jpeg string) {
	f.handle(&pb.Event{StreamId: stream, Payload: &pb.Event_Jpeg{Jpeg: []byte(jpeg)}})
}

func (f *serveFake) checked(stream string, number int64, problem string) {
	f.handle(&pb.Event{StreamId: stream, Payload: &pb.Event_Checked{Checked: &pb.Checked{Number: number, Problem: problem}}})
}

// streamOf returns the ID of the stream of a preview, or "" if there is none.
func (f *serveFake) streamOf(id string) (stream string) {
	f.t.Helper()
	if _, err := f.with(id, func(p *shownPreview) error { stream = p.streamID; return nil }); err != nil {
		f.t.Error(err)
	}
	return stream
}

// expect compares the state of a preview with want.
func (f *serveFake) expect(id string, want *pb.Preview) {
	f.t.Helper()
	got, err := f.with(id, func(*shownPreview) error { return nil })
	want.Id = id
	if err != nil || !proto.Equal(got, want) {
		f.t.Errorf("preview = %v, %v\nwant      %v", got, err, want)
	}
}

// inBubble runs a test in which time passes only when everything waits.
func inBubble(t *testing.T, test func(t *testing.T, f *serveFake)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) { test(t, newServeFake(t)) })
}

func TestPreviewTellsWhatItsStreamDoes(t *testing.T) {
	t.Parallel()
	inBubble(t, func(_ *testing.T, f *serveFake) {
		id, stream := f.show(hogeFile)
		state := func(change func(*pb.Preview)) *pb.Preview {
			p := &pb.Preview{File: hogeFile, DeviceType: iPhone, Runtime: iOS, DeviceName: "iPhone 17 Pro"}
			change(p)
			return p
		}
		f.expect(id, state(func(p *pb.Preview) { p.Phase = "preparing" }))
		f.status(stream, "building", "")
		f.expect(id, state(func(p *pb.Preview) { p.Phase = "building" }))

		running := func(p *pb.Preview) {
			p.Phase, p.PreviewCount, p.DeviceUdid, p.DeviceSet = "running", 2, "UDID", "/Device Set"
		}
		f.started(stream)
		f.expect(id, state(running))
		f.handle(&pb.Event{StreamId: stream, Payload: &pb.Event_InputStatus{InputStatus: &pb.InputStatus{Error: "no text field"}}})
		f.expect(id, state(func(p *pb.Preview) { running(p); p.InputError = "no text field" }))
		f.status(stream, "build_failed", "error: typo") // replaces what has shown the text field
		f.expect(id, state(func(p *pb.Preview) { running(p); p.Phase, p.Diagnostic = "build_failed", "error: typo" }))

		f.fail(stream, "runtime_error", "the simulator is gone", "details")
		stopped := state(func(p *pb.Preview) { p.Phase, p.Message, p.Diagnostic = "stopped", "the simulator is gone", "details" })
		f.expect(id, stopped)
		f.status(stream, "running", "") // was on its way
		f.expect(id, stopped)
	})
}

// A stream that shows an app goes on to another file. One that cannot, because it is gone or on another device,
// is replaced.
func TestChange(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]func(t *testing.T, f *serveFake, id, stream string){
		"file": func(t *testing.T, f *serveFake, id, stream string) {
			state, err := f.change(id, &pb.PreviewRequest{File: fugaFile})
			if err != nil || state.GetFile() != fugaFile {
				t.Errorf("change() = %v, %v", state, err)
			}
			if command := f.command(); command.GetStreamId() != stream || command.GetSwitchFile().GetFile() != fugaFile {
				t.Errorf("command = %v, want the other file", command)
			}
			// The app that runs cannot show it. A new build may help.
			f.status(stream, "switch_failed", "")
			f.expectEnd(stream)
			f.expectStream(fugaFile, iPhone, "")
		},
		"device": func(t *testing.T, f *serveFake, id, stream string) {
			f.draw(stream, "old")
			if _, err := f.change(id, &pb.PreviewRequest{DeviceType: iPad, Runtime: iOS}); err != nil {
				t.Fatal(err)
			}
			f.expectEnd(stream)
			next := f.expectStream(hogeFile, iPad, "")
			f.expect(id, &pb.Preview{File: hogeFile, DeviceType: iPad, Runtime: iOS, DeviceName: "iPad mini", Phase: "preparing"})
			f.draw(stream, "late")
			if updates, _, _ := f.since(0, allFrames); len(updates) != 1 {
				t.Errorf("updates = %s, want no frame of the old device", updates)
			}
			f.draw(next, "new")
			if updates, _, _ := f.since(0, allFrames); len(updates) != 2 {
				t.Errorf("updates = %s, want a frame of the new device", updates)
			}
		},
		"nothing": func(t *testing.T, f *serveFake, id, _ string) {
			if _, err := f.change(id, &pb.PreviewRequest{File: hogeFile, DeviceType: iPhone, Runtime: iOS}); err != nil {
				t.Fatal(err)
			}
		},
		"file after an error": func(t *testing.T, f *serveFake, id, stream string) {
			f.fail(stream, "build_error", "", "")
			if _, err := f.change(id, &pb.PreviewRequest{File: fugaFile}); err != nil {
				t.Fatal(err)
			}
			f.expectStream(fugaFile, iPhone, "")
		},
		// The user has chosen another file while the first one was built, which then failed.
		"file before an error": func(t *testing.T, f *serveFake, _, _ string) {
			id, stream := f.show(hogeFile)
			if _, err := f.change(id, &pb.PreviewRequest{File: fugaFile}); err != nil {
				t.Fatal(err)
			}
			f.command()
			f.fail(stream, "build_error", "about the first file", "")
			next := f.expectStream(fugaFile, iPhone, "")
			f.fail(next, "build_error", "about the other file", "")
			f.expect(id, &pb.Preview{File: fugaFile, DeviceType: iPhone, Runtime: iOS, DeviceName: "iPhone 17 Pro", Phase: "stopped", Message: "about the other file"})
		},
		"end of the simulator after another file": func(t *testing.T, f *serveFake, id, stream string) {
			if _, err := f.change(id, &pb.PreviewRequest{File: fugaFile}); err != nil {
				t.Fatal(err)
			}
			f.command()
			f.startedWith(stream, fugaFile, 0)
			f.fail(stream, "runtime_error", "", "")
		},
		"rebuild": func(t *testing.T, f *serveFake, id, stream string) {
			if _, err := f.rebuild(id); err != nil {
				t.Fatal(err)
			}
			if command := f.command(); command.GetStreamId() != stream || command.GetForceRebuild() == nil {
				t.Errorf("command = %v, want a rebuild", command)
			}
			f.fail(stream, "build_error", "", "")
			if _, err := f.rebuild(id); err != nil {
				t.Fatal(err)
			}
			f.expectStream(hogeFile, iPhone, "")
		},
		"rebuild after another build system": func(t *testing.T, f *serveFake, id, stream string) {
			f.builtAt = time.Now()
			if _, err := f.rebuild(id); err != nil {
				t.Fatal(err)
			}
			f.expectEnd(stream)
			next := f.expectStream(hogeFile, iPhone, "")
			if _, err := f.rebuild(id); err != nil {
				t.Fatal(err)
			}
			if command := f.command(); command.GetStreamId() != next || command.GetForceRebuild() == nil {
				t.Errorf("command = %v, want one that tells why axe does not build", command)
			}
		},
		"next": func(t *testing.T, f *serveFake, id, stream string) {
			if _, err := f.next(id); err != nil {
				t.Fatal(err)
			}
			if command := f.command(); command.GetNextPreview() == nil {
				t.Errorf("command = %v, want the next preview", command)
			}
			f.fail(stream, "build_error", "", "")
			if _, err := f.next(id); !errors.Is(err, errStopped) {
				t.Errorf("next() = %v, want that the preview has stopped", err)
			}
		},
		"end": func(t *testing.T, f *serveFake, id, stream string) {
			if err := f.remove(id); err != nil {
				t.Fatal(err)
			}
			f.expectEnd(stream)
			if all := f.list().GetPreviews(); len(all) != 0 {
				t.Errorf("previews = %v, want none", all)
			}
			if err := f.remove(id); !errors.Is(err, errUnknownPreview) {
				t.Errorf("the second time: %v", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T, f *serveFake) {
				id, stream := f.show(hogeFile)
				f.started(stream)
				test(t, f, id, stream)
				f.expectNoCommand()
			})
		})
	}
}

// The user stays at the #Preview that they have gone to, as long as the file is the same.
func TestPreviewOfTheNextStream(t *testing.T) {
	t.Parallel()
	toIPad := &pb.PreviewRequest{DeviceType: iPad, Runtime: iOS}
	for name, test := range map[string]struct {
		do   func(f *serveFake, id, stream string) error
		file string
		want int32
	}{
		"another device": {func(f *serveFake, id, _ string) error {
			_, err := f.change(id, toIPad)
			return err
		}, hogeFile, 1},
		"another device and file": {func(f *serveFake, id, _ string) error {
			_, err := f.change(id, &pb.PreviewRequest{File: fugaFile, DeviceType: iPad, Runtime: iOS})
			return err
		}, fugaFile, 0},
		"another device while the stream goes on to another file": {func(f *serveFake, id, stream string) error {
			if _, err := f.change(id, &pb.PreviewRequest{File: fugaFile}); err != nil {
				return err
			}
			f.command()
			f.startedWith(stream, hogeFile, 1) // was on its way
			_, err := f.change(id, toIPad)
			return err
		}, fugaFile, 0},
		"a start after an error": {func(f *serveFake, id, stream string) error {
			f.fail(stream, "runtime_error", "the simulator is gone", "")
			_, err := f.rebuild(id)
			return err
		}, hogeFile, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T, f *serveFake) {
				id, stream := f.show(hogeFile)
				f.startedWith(stream, hogeFile, 1)
				if err := test.do(f, id, stream); err != nil {
					t.Fatal(err)
				}
				command := f.command()
				if command.GetRemoveStream() != nil {
					command = f.command()
				}
				if add := command.GetAddStream(); add.GetFile() != test.file || add.GetPreviewIndex() != test.want {
					t.Errorf("command = %v, want a stream with preview %d of %s", command, test.want, test.file)
				}
			})
		})
	}
}

// --device and the default simulator are single ones, which can have the login of the user.
func TestSimulatorOfTheUser(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, f *serveFake) {
		f.udid = "MINE"
		id, stream := f.show(hogeFile)
		onIPad := &pb.PreviewRequest{DeviceType: iPad, Runtime: iOS}
		if _, err := f.change(id, onIPad); err != nil {
			t.Fatal(err)
		}
		f.expectEnd(stream)
		stream = f.expectStream(hogeFile, iPad, "")

		// It is free now, until the first preview is on an iPhone again.
		second := f.create(&pb.PreviewRequest{File: fugaFile}).GetId()
		secondStream := f.expectStream(fugaFile, iPhone, "MINE")
		if _, err := f.change(id, &pb.PreviewRequest{DeviceType: iPhone, Runtime: iOS}); err != nil {
			t.Fatal(err)
		}
		f.expectEnd(stream)
		f.expectStream(hogeFile, iPhone, "")

		if err := f.remove(second); err != nil {
			t.Fatal(err)
		}
		f.expectEnd(secondStream)
		f.show(fugaFile) // takes it again

		// Who names a device gets any one of that kind.
		f.create(&pb.PreviewRequest{File: hogeFile, DeviceType: iPhone, Runtime: iOS})
		f.expectStream(hogeFile, iPhone, "")
	})
}

// Serve takes a command some time after it was sent. What happens to the preview until then is not about that command.
func TestSimulatorOfAWaitingCommand(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, f *serveFake) {
		f.udid = "MINE"
		id := f.create(&pb.PreviewRequest{File: hogeFile}).GetId()
		synctest.Wait()
		if _, err := f.change(id, &pb.PreviewRequest{DeviceType: iPad, Runtime: iOS}); err != nil {
			t.Fatal(err)
		}
		stream := f.expectStream(hogeFile, iPhone, "MINE")
		f.expectEnd(stream)
		f.expectStream(hogeFile, iPad, "")
	})
}

// The default simulator can be in use by the time that the stream starts. Then another one like it is as good,
// unlike for --device.
func TestSimulatorIsInUse(t *testing.T) {
	t.Parallel()
	for _, isDefault := range []bool{true, false} {
		t.Run(fmt.Sprintf("default %v", isDefault), func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(_ *testing.T, f *serveFake) {
				f.udid, f.isDefault = "MINE", isDefault
				id, stream := f.show(hogeFile)
				f.fail(stream, "device_unavailable", "in use", "")
				if isDefault {
					f.fail(f.expectStream(hogeFile, iPhone, ""), "device_unavailable", "in use", "") // nor does that one work
				}
				f.expectNoCommand()
				f.expect(id, &pb.Preview{File: hogeFile, DeviceType: iPhone, Runtime: iOS, DeviceName: "iPhone 17 Pro", Phase: "stopped", Message: "in use"})
			})
		})
	}
}

// Choosing a device takes a while, in which the client can change its mind.
func TestChangeWhileADeviceIsChosen(t *testing.T) {
	t.Parallel()
	change := func(request *pb.PreviewRequest) func(*serveFake, string) error {
		return func(f *serveFake, id string) error { _, err := f.change(id, request); return err }
	}
	for name, test := range map[string]struct {
		do  func(f *serveFake, id string) error
		err error // instead of a device
	}{
		"another file":        {do: change(&pb.PreviewRequest{File: fugaFile})},
		"a device":            {do: change(&pb.PreviewRequest{DeviceType: iPad, Runtime: iOS})},
		"the end":             {do: func(f *serveFake, id string) error { return f.remove(id) }},
		"no device to choose": {do: change(nil), err: errors.New("no iPhone")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T, f *serveFake) {
				f.err = test.err
				choose := f.sources.choose
				f.sources.choose = func() (platform.DeviceChoice, error) { time.Sleep(time.Second); return choose() }
				id := f.create(&pb.PreviewRequest{File: hogeFile}).GetId()
				if err := test.do(f, id); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Minute)
				switch name {
				case "another file":
					f.expectStream(fugaFile, iPhone, "")
				case "a device":
					f.expectStream(hogeFile, iPad, "")
				case "no device to choose":
					f.expect(id, &pb.Preview{File: hogeFile, Phase: "stopped", Message: "choosing a simulator: no iPhone"})
				}
				f.expectNoCommand()
			})
		})
	}
}

// waitResult is what a request with wait gets, once it is there.
type waitResult struct {
	state *pb.Preview
	err   error
	after time.Duration
}

func (f *serveFake) startWaiting(id string, timeout time.Duration) *waitResult {
	result := &waitResult{}
	start := time.Now()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		state, err := f.wait(ctx, id)
		f.mu.Lock()
		defer f.mu.Unlock()
		*result = waitResult{state, err, time.Since(start)}
	}()
	synctest.Wait()
	return result
}

// expect waits for d and then checks whether the answer is there.
func (r *waitResult) expect(t *testing.T, f *serveFake, d time.Duration, want string) {
	t.Helper()
	time.Sleep(d)
	synctest.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	got := "nothing"
	switch {
	case r.err != nil:
		got = r.err.Error()
	case r.state != nil:
		got = fmt.Sprintf("current=%v %s %q", r.state.GetCurrent(), r.state.GetPhase(), cmp.Or(r.state.GetDiagnostic(), r.state.GetMessage()))
	}
	if got != want {
		t.Errorf("answer = %s, want %s", got, want)
	}
}

func TestWait(t *testing.T) {
	t.Parallel()
	const second = time.Second
	check := func(t *testing.T, f *serveFake) int64 {
		t.Helper()
		command := f.command()
		if command.GetCheck() == nil {
			t.Fatalf("command = %v, want a check", command)
		}
		return command.GetCheck().GetNumber()
	}
	// still answers the check that follows once the screen is still.
	still := func(t *testing.T, f *serveFake, stream string) {
		t.Helper()
		time.Sleep(stillInterval)
		f.checked(stream, check(t, f), "")
	}
	for name, test := range map[string]func(t *testing.T, f *serveFake, id, stream string){
		"shows the code": func(t *testing.T, f *serveFake, id, stream string) {
			answer := f.startWaiting(id, time.Minute)
			number := check(t, f)
			f.draw(stream, "a")
			answer.expect(t, f, second, "nothing")
			f.checked(stream, number, "")
			still(t, f, stream)
			answer.expect(t, f, 0, `current=true running ""`)
		},
		"does not wait for later requests": func(t *testing.T, f *serveFake, id, stream string) {
			answer := f.startWaiting(id, time.Minute)
			number := check(t, f)
			f.draw(stream, "a")
			f.startWaiting(id, time.Minute)
			check(t, f)
			f.checked(stream, number, "")
			time.Sleep(stillInterval)
			number = check(t, f)
			f.startWaiting(id, time.Minute)
			check(t, f)
			f.checked(stream, number, "")
			answer.expect(t, f, 0, `current=true running ""`)
			if err := f.remove(id); err != nil { // ends the others
				t.Error(err)
			}
			time.Sleep(stillInterval)
		},
		"had a problem that is gone": func(t *testing.T, f *serveFake, id, stream string) {
			f.draw(stream, "a")
			answer := f.startWaiting(id, time.Minute)
			f.checked(stream, check(t, f), "needs a rebuild")
			answer.expect(t, f, 0, `current=false running "needs a rebuild"`)
			answer = f.startWaiting(id, time.Minute) // an edit was undone, which needs no reload
			f.checked(stream, check(t, f), "")
			still(t, f, stream)
			answer.expect(t, f, 0, `current=true running ""`)
		},
		"is still moving": func(t *testing.T, f *serveFake, id, stream string) {
			answer := f.startWaiting(id, time.Minute)
			f.checked(stream, check(t, f), "")
			for i := range 20 { // a fade of 2 s
				f.draw(stream, fmt.Sprint(i))
				answer.expect(t, f, second/10, "nothing")
				f.expectNoCommand()
			}
			still(t, f, stream)
			answer.expect(t, f, 0, `current=true running ""`)
		},
		"never stops moving": func(t *testing.T, f *serveFake, id, stream string) {
			answer := f.startWaiting(id, time.Minute)
			f.checked(stream, check(t, f), "")
			for i := range 31 {
				f.draw(stream, fmt.Sprint(i))
				time.Sleep(second / 10)
			}
			f.checked(stream, check(t, f), "")
			answer.expect(t, f, 0, `current=true running ""`)
		},
		"cannot show the code": func(t *testing.T, f *serveFake, id, stream string) {
			answer := f.startWaiting(id, time.Minute)
			number := check(t, f)
			f.status(stream, "build_failed", "error: typo")
			f.checked(stream, number, "error: typo")
			answer.expect(t, f, 0, `current=false build_failed "error: typo"`)
		},
		"has a problem that no status tells": func(t *testing.T, f *serveFake, id, stream string) {
			answer := f.startWaiting(id, time.Minute)
			f.checked(stream, check(t, f), "needs a rebuild")
			answer.expect(t, f, 0, `current=false running "needs a rebuild"`)
		},
		"takes too long": func(t *testing.T, f *serveFake, id, stream string) {
			answer := f.startWaiting(id, 10*second)
			f.status(stream, "building", "")
			answer.expect(t, f, 9*second, "nothing")
			answer.expect(t, f, 2*second, `current=false building ""`)
		},
		"stops": func(t *testing.T, f *serveFake, id, stream string) {
			answer := f.startWaiting(id, time.Minute)
			f.fail(stream, "runtime_error", "gone", "")
			answer.expect(t, f, 0, `current=false stopped "gone"`)
		},
		"stops after the check": func(t *testing.T, f *serveFake, id, stream string) {
			answer := f.startWaiting(id, time.Minute)
			f.draw(stream, "a")
			f.checked(stream, check(t, f), "")
			synctest.Wait()
			f.fail(stream, "runtime_error", "gone", "")
			answer.expect(t, f, second, `current=false stopped "gone"`)
		},
		"is built after the check": func(t *testing.T, f *serveFake, id, stream string) {
			answer := f.startWaiting(id, time.Minute)
			f.draw(stream, "a")
			f.checked(stream, check(t, f), "")
			synctest.Wait()
			f.status(stream, "building", "") // the user has saved a file
			f.draw(stream, "a")
			time.Sleep(second)
			number := check(t, f)
			answer.expect(t, f, 10*second, "nothing")
			f.status(stream, "running", "")
			f.draw(stream, "b")
			f.checked(stream, number, "")
			still(t, f, stream)
			answer.expect(t, f, 0, `current=true running ""`)
		},
		"crashes after the check": func(t *testing.T, f *serveFake, id, stream string) {
			answer := f.startWaiting(id, time.Minute)
			f.draw(stream, "a")
			f.checked(stream, check(t, f), "")
			synctest.Wait()
			f.draw(stream, "the home screen")
			time.Sleep(second)
			number := check(t, f)
			f.status(stream, "running", "the app did not survive")
			f.checked(stream, number, "the app did not survive")
			answer.expect(t, f, 0, `current=false running "the app did not survive"`)
		},
		"is removed": func(t *testing.T, f *serveFake, id, _ string) {
			answer := f.startWaiting(id, time.Minute)
			if err := f.remove(id); err != nil {
				t.Fatal(err)
			}
			answer.expect(t, f, 0, errUnknownPreview.Error())
		},
		"is removed while it moves": func(t *testing.T, f *serveFake, id, stream string) {
			answer := f.startWaiting(id, time.Minute)
			f.checked(stream, check(t, f), "")
			synctest.Wait()
			if err := f.remove(id); err != nil {
				t.Fatal(err)
			}
			answer.expect(t, f, second, errUnknownPreview.Error())
		},
		"another command comes": func(t *testing.T, f *serveFake, id, stream string) {
			answer := f.startWaiting(id, time.Minute)
			first := check(t, f)
			f.draw(stream, "a")
			f.checked(stream, first, "")
			synctest.Wait()
			if _, err := f.change(id, &pb.PreviewRequest{File: fugaFile}); err != nil {
				t.Fatal(err)
			}
			answer.expect(t, f, second, "nothing")
			if f.command().GetSwitchFile() == nil {
				t.Error("no command for the other file")
			}
			f.checked(stream, check(t, f), "")
			still(t, f, stream)
			answer.expect(t, f, 0, `current=true running ""`)
			if answer.state.GetFile() != fugaFile {
				t.Errorf("the answer is about %s", answer.state.GetFile())
			}
		},
		"another device comes": func(t *testing.T, f *serveFake, id, _ string) {
			answer := f.startWaiting(id, time.Minute)
			check(t, f)
			if _, err := f.change(id, &pb.PreviewRequest{DeviceType: iPad, Runtime: iOS}); err != nil {
				t.Fatal(err)
			}
			f.command()
			next := f.expectStream(hogeFile, iPad, "")
			number := check(t, f)
			f.started(next)
			f.draw(next, "a")
			f.checked(next, number, "")
			still(t, f, next)
			answer.expect(t, f, 0, `current=true running ""`)
		},
		"two wait": func(t *testing.T, f *serveFake, id, stream string) {
			first, second := f.startWaiting(id, time.Minute), f.startWaiting(id, time.Minute)
			check(t, f)
			f.checked(stream, check(t, f), "the same for both")
			first.expect(t, f, 0, `current=false running "the same for both"`)
			second.expect(t, f, 0, `current=false running "the same for both"`)
		},
		"has stopped before an edit": func(t *testing.T, f *serveFake, id, stream string) {
			f.fail(stream, "build_error", "", "error: typo")
			f.startWaiting(id, time.Minute).expect(t, f, 0, `current=false stopped "error: typo"`)
			f.expectNoCommand()

			f.save()
			answer := f.startWaiting(id, time.Minute)
			next := f.expectStream(hogeFile, iPhone, "")
			f.started(next)
			f.checked(next, check(t, f), "")
			f.draw(next, "a")
			still(t, f, next)
			answer.expect(t, f, 0, `current=true running ""`)
		},
		// The build is about the code from before the edit.
		"stops and has an edit": func(t *testing.T, f *serveFake, id, stream string) {
			answer := f.startWaiting(id, time.Minute)
			check(t, f)
			f.save()
			f.fail(stream, "build_error", "", "error: old typo")
			next := f.expectStream(hogeFile, iPhone, "")
			check(t, f)
			answer.expect(t, f, second, "nothing")
			f.fail(next, "build_error", "", "error: new typo") // only once
			answer.expect(t, f, 0, `current=false stopped "error: new typo"`)
			f.expectNoCommand()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T, f *serveFake) {
				id, stream := f.show(hogeFile)
				f.started(stream)
				test(t, f, id, stream)
			})
		})
	}
}

func allFrames(string) bool { return true }

// A client that is slow gets the last frame of each preview, not all of them.
func TestSince(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, f *serveFake) {
		updates, version, changed := f.since(0, allFrames)
		if len(updates) != 1 || string(updates[0].data) != `{"previews":[]}` {
			t.Errorf("updates = %s, want an empty list", updates)
		}
		_, a := f.show(hogeFile)
		_, b := f.show(fugaFile)
		for _, jpeg := range []string{"1", "2"} {
			f.draw(a, jpeg)
			f.draw(b, jpeg)
		}
		select {
		case <-changed:
		default:
			t.Error("the change was not noticed")
		}
		names := func(version int) (names []string, next int) {
			updates, next, _ := f.since(version, allFrames)
			for _, u := range updates {
				names = append(names, u.name+" "+string(bytes.TrimPrefix(u.data, []byte(`{"previews"`))))
			}
			return names, next
		}
		got, version := names(version)
		if len(got) != 3 || !strings.HasPrefix(got[0], "previews") || got[1] != `frame {"id":"1","jpeg":"Mg=="}` || got[2] != `frame {"id":"2","jpeg":"Mg=="}` {
			t.Errorf("updates = %q, want the list and the last frames", got)
		}
		f.draw(a, "2") // most frames are equal to the one before
		if got, _ := names(version); len(got) != 0 {
			t.Errorf("updates = %q, want none for the same picture", got)
		}
		f.status(a, "running", "") // after an edit that changes nothing on the screen, clients wait for a picture
		f.draw(a, "2")
		if got, next := names(version); len(got) != 2 || got[1] != `frame {"id":"1","jpeg":"Mg=="}` {
			t.Errorf("updates = %q, want the same picture again", got)
		} else {
			version = next
		}
		f.draw(b, "3")
		if got, _ := names(version); !slices.Equal(got, []string{`frame {"id":"2","jpeg":"Mw=="}`}) {
			t.Errorf("updates = %q, want the new frame", got)
		}
	})
}

// Serve takes nothing while it ends a stream. Touches must not take the place of other commands then.
func TestManyInputs(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, f *serveFake) {
		id, stream := f.show(hogeFile)
		f.started(stream)
		inputs := make([]*pb.Input, maxWaitingInput)
		if err := f.input(id, inputs); err != nil {
			t.Error(err)
		}
		if err := f.input(id, inputs[:1]); !errors.Is(err, errBusy) {
			t.Errorf("error = %v, want that axe is busy", err)
		}
		touchUp := &pb.Input{Event: &pb.Input_TouchUp{TouchUp: &pb.TouchEvent{}}}
		if err := f.input(id, []*pb.Input{touchUp}); err != nil { // or the finger stays on the screen
			t.Error(err)
		}
		if _, err := f.next(id); err != nil {
			t.Error(err)
		}
	})
}

func TestForwardCommands(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, f *serveFake) {
		ctx, cancel := context.WithCancel(t.Context())
		commands := make(chan *pb.Command)
		go f.forwardCommands(ctx, commands)
		id := f.create(&pb.PreviewRequest{File: hogeFile, DeviceType: iPhone, Runtime: iOS}).GetId()
		f.started(f.streamOf(id))
		for range 3 {
			if _, err := f.next(id); err != nil {
				t.Fatal(err)
			}
		}
		if first := <-commands; first.GetAddStream() == nil {
			t.Errorf("first command = %v, want the stream", first)
		}
		for range 3 {
			if command := <-commands; command.GetNextPreview() == nil {
				t.Errorf("command = %v, want the next preview", command)
			}
		}
		cancel() // also ends the goroutine, or the bubble would not end
	})
}

func TestUnusedFor(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, f *serveFake) {
		expect := func(what string, wantUnused, wantIdle time.Duration) {
			t.Helper()
			time.Sleep(time.Hour)
			if unused, idle := f.unusedFor(); unused != wantUnused || idle != wantIdle {
				t.Errorf("%s: unused for %s and idle for %s, want %s and %s", what, unused, idle, wantUnused, wantIdle)
			}
		}
		closePage := f.begin(&f.clients)
		expect("with a page", 0, time.Hour)
		endWork := f.begin(&f.work)
		expect("during work", 0, 0)
		endWork()
		expect("after work", 0, time.Hour)
		closePage()
		expect("without a page", time.Hour, 2*time.Hour)
		_, stream := f.show(hogeFile)
		expect("during a start", 0, 0)
		f.started(stream)
		expect("with a preview that nobody looks at", time.Hour, time.Hour)
	})
}
