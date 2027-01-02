package simdevice

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fakeHelperEnv makes the test binary act as the helper, in the way that its value says.
const fakeHelperEnv = "AXE_TEST_FAKE_HELPER"

func TestMain(m *testing.M) {
	if kind := os.Getenv(fakeHelperEnv); kind != "" {
		fakeHelper(kind)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

const ready = `{"id":0,"width":402,"height":874}` + "\n"

// bigPicture does not fit into a pipe.
var bigPicture = bytes.Repeat([]byte("\n{}picture"), 300_000)

func fakeHelper(kind string) {
	fail := func(message string) {
		_, _ = os.Stderr.WriteString("a warning\n" + message + "\n")
		os.Exit(1)
	}
	switch kind {
	case "no simulator":
		fail("there is no simulator")
	case "no screen":
		time.Sleep(time.Minute)
	case "no protocol":
		fmt.Println("Hoge")
		time.Sleep(time.Minute)
	case "closes stdout":
		_ = os.Stdout.Close()
		time.Sleep(100 * time.Millisecond)
		fail("it is over")
	}
	// In pieces, as they can arrive.
	write := func(data string) {
		for data != "" {
			piece := data[:min(7, len(data))]
			if len(data) > 1000 {
				piece = data[:len(data)/2]
			}
			_, _ = os.Stdout.WriteString(piece)
			data = data[len(piece):]
		}
	}
	write(ready)
	frames := 0
	lines := bufio.NewScanner(os.Stdin)
	for lines.Scan() {
		var r request
		if err := json.Unmarshal(lines.Bytes(), &r); err != nil {
			fail(err.Error())
		}
		answer := fmt.Sprintf(`{"id":%d`, r.ID)
		switch kind {
		case "shutdown":
			fail("the simulator is not running anymore")
		case "broken picture":
			write(answer + `,"size":100}` + "\n" + "abc")
			fail("it crashed")
		case "huge picture":
			write(answer + `,"size":1000000000000}` + "\n")
			time.Sleep(time.Minute)
		case "hangs":
			time.Sleep(time.Minute)
		}
		write(`{"id":4711,"size":3}` + "\n" + `{"}`) // of a request that nobody waits for
		switch {
		case r.Do == "screenshot":
			write(answer + fmt.Sprintf(`,"size":%d}`, len(bigPicture)) + "\n" + string(bigPicture))
		case r.Do == "frame" && r.After == 7:
			write(answer + "}\n")
		case r.Do == "frame":
			frames++
			write(answer + fmt.Sprintf(`,"number":%d,"width":602,"height":1310,"size":4}`, frames) + "\njpeg")
		default: // the error shows the test what has arrived
			text, _ := json.Marshal(lines.Text())
			write(answer + `,"error":` + string(text) + "}\n")
		}
	}
	switch kind {
	case "does not end":
		time.Sleep(time.Minute)
	case "cannot lift the finger":
		fail("the input hangs")
	}
}

func startFake(ctx context.Context, kind string) (*Device, error) {
	cmd := exec.Command(os.Args[0]) //nolint:gosec // G702: this is the test itself
	cmd.Env = append(os.Environ(), fakeHelperEnv+"="+kind)
	return start(ctx, cmd)
}

func mustStartFake(t *testing.T, kind string) *Device {
	t.Helper()
	d, err := startFake(t.Context(), kind)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Stop() })
	return d
}

func expectError(t *testing.T, what string, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: error = %v, want %q", what, err, want)
	}
}

// expectGone also fails for a process that has ended but that nobody waited for.
func expectGone(t *testing.T, d *Device) {
	t.Helper()
	if err := syscall.Kill(d.process.Pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the helper still exists: %v", err)
	}
}

func TestStart_Fails(t *testing.T) {
	t.Parallel()
	for kind, want := range map[string]string{
		"no simulator":  "there is no simulator",
		"no protocol":   `unexpected answer of the simulator helper: "Hoge\n"`,
		"closes stdout": "it is over",
	} {
		_, err := startFake(t.Context(), kind)
		expectError(t, kind, err, want)
	}
	if _, err := start(t.Context(), exec.Command("/nonexistent")); err == nil {
		t.Error("no error without the helper")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := startFake(ctx, "no screen"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want %v", err, context.DeadlineExceeded)
	}
}

func TestDevice_Requests(t *testing.T) {
	t.Parallel()
	d := mustStartFake(t, "works")
	// In the group of axe, Ctrl-C would end it before axe is done with it.
	if group, err := syscall.Getpgid(d.process.Pid); group != d.process.Pid || err != nil {
		t.Errorf("process group = %d, %v, want its own, %d", group, err, d.process.Pid)
	}
	if w, h := d.Size(); w != 402 || h != 874 {
		t.Errorf("Size() = %d, %d", w, h)
	}
	expectError(t, "Touch", d.Touch(t.Context(), TouchDown, 0.5, 0.25), `{"id":1,"do":"touch","phase":"down","x":0.5,"y":0.25,"after":0}`)
	expectError(t, "Type", d.Type(t.Context(), "a"), `{"id":2,"do":"keys","x":0,"y":0,"keys":[[4,1],[4,0]],"after":0}`)
	if err := d.Type(t.Context(), "あ"); !errors.Is(err, ErrNoKey) {
		t.Errorf("Type() = %v, want %v", err, ErrNoKey)
	}

	want := &Frame{Number: 1, JPEG: []byte("jpeg"), Width: 602, Height: 1310}
	if frame, err := d.Frame(t.Context(), 0); err != nil || !reflect.DeepEqual(frame, want) {
		t.Errorf("Frame() = %+v, %v, want %+v", frame, err, want)
	}
	if frame, err := d.Frame(t.Context(), 7); frame != nil || err != nil {
		t.Errorf("Frame() = %+v, %v, want none without a change", frame, err)
	}

	// All at once, next to those who do not wait for the answer.
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	var all sync.WaitGroup
	for i := range 20 {
		all.Go(func() {
			if picture, err := d.Screenshot(t.Context()); err != nil || !bytes.Equal(picture, bigPicture) {
				t.Errorf("Screenshot() = %d bytes, %v, want %d", len(picture), err, len(bigPicture))
			}
		})
		all.Go(func() {
			if _, err := d.Screenshot(gone); err != nil && !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
		})
		all.Go(func() {
			x := float64(i)
			expectError(t, "Touch", d.Touch(t.Context(), TouchMove, x, 0), fmt.Sprintf(`"x":%g,`, x))
		})
	}
	all.Wait()
	d.mu.Lock()
	if len(d.waiting) != 0 {
		t.Errorf("%d requests are not forgotten", len(d.waiting))
	}
	d.mu.Unlock()
	expectError(t, "Touch", d.Touch(t.Context(), TouchDown, math.NaN(), 0), "NaN")
	if err := d.Stop(); err != nil {
		t.Errorf("Stop() = %v", err)
	}
	expectGone(t, d)
	if err := d.Stop(); err != nil {
		t.Errorf("second Stop() = %v", err)
	}
	if err := d.Err(); err != nil {
		t.Errorf("Err() after Stop() = %v", err)
	}
	expectError(t, "after the end", d.Touch(t.Context(), TouchUp, 0, 0), "closed")
}

func TestDevice_EndsByItself(t *testing.T) {
	t.Parallel()
	for kind, want := range map[string]string{
		"shutdown":       "the simulator is not running anymore",
		"broken picture": "it crashed",
		"huge picture":   "unexpected answer",
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			d := mustStartFake(t, kind)
			_, err := d.Screenshot(t.Context())
			expectError(t, "Screenshot", err, want)
			expectError(t, "Err", d.Err(), want)
			expectError(t, "the next request", d.Touch(t.Context(), TouchUp, 0, 0), want)
			expectError(t, "Stop", d.Stop(), want)
			expectGone(t, d)
		})
	}
}

func TestDevice_Hangs(t *testing.T) {
	t.Parallel()
	d := mustStartFake(t, "hangs")
	ctx, cancel := context.WithTimeoutCause(t.Context(), 50*time.Millisecond, errors.New("it took too long"))
	defer cancel()
	expectError(t, "Touch", d.Touch(ctx, TouchDown, 0, 0), "it took too long")
	d.stopTimeout = 50 * time.Millisecond
	expectError(t, "Stop", d.Stop(), "killed")
	expectGone(t, d)
}

// An error of Stop keeps the simulator from being used again.
func TestDevice_StopFails(t *testing.T) {
	t.Parallel()
	for kind, want := range map[string]string{
		"does not end":           "killed",
		"cannot lift the finger": "the input hangs",
	} {
		d := mustStartFake(t, kind)
		if kind == "does not end" {
			d.stopTimeout = 50 * time.Millisecond
		}
		expectError(t, kind, d.Stop(), want)
		expectGone(t, d)
	}
}
