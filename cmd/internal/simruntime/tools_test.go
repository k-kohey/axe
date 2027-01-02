package simruntime

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The other tests replace the programs of the Mac. These here start processes, with scripts in
// place of the programs, to check the command lines and that the processes end.

// scripts puts programs in front of PATH. They run in the returned directory.
func scripts(t *testing.T, programs map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range programs {
		path := filepath.Join(dir, name)
		writeFile(t, path, "#!/bin/sh\ncd '"+dir+"' || exit 1\n"+body+"\n")
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return dir
}

// eventually polls for what another process does.
func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("still waiting: %s", what)
		}
	}
}

// pidIn waits until a script has written a process id.
func pidIn(t *testing.T, file string) (pid int) {
	t.Helper()
	eventually(t, file, func() bool {
		data, _ := os.ReadFile(file)
		text, complete := strings.CutSuffix(string(data), "\n")
		pid, _ = strconv.Atoi(text)
		return complete
	})
	return pid
}

func hasEnded(pid int) bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }

func TestMacTools_Session(t *testing.T) {
	dir := scripts(t, map[string]string{
		"xcrun": `printf '%s|' "$@" >> log; echo >> log
echo a warning >&2
case "$4" in
launch) echo "` + testBundleID + `: 4711"; echo "$SIMCTL_CHILD_HOGE $HOME" > env ;;
get_app_container) echo no such app >&2; exit 2 ;;
esac`,
	})
	set := t.TempDir()
	mac := &fakeMac{t: t, setPath: set, simulators: map[string]*fakeSimulator{testUDID: {}, otherUDID: {}}}
	m, err := New(t.Context(), WithDeviceSetPath(set), func(m *RuntimeManager) {
		m.simctl = mac
		m.tools.connect = func(_ context.Context, udid, _ string) (device, error) { // package simdevice has tests of the real one
			return newFakeDevice(udid), nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	app := newApp(t, "v1")
	id := mac.start(m, app)
	pid, err := m.LaunchApp(t.Context(), id, testBundleID, map[string]string{"SIMCTL_CHILD_HOGE": "1"}, []string{"-a"})
	if err != nil || pid != 4711 {
		t.Errorf("LaunchApp() = %d, %v", pid, err)
	}
	if err := m.StopSession(t.Context(), id); err != nil {
		t.Fatal(err)
	}

	log, err := os.ReadFile(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, line := range []string{
		"boot|" + testUDID,
		"bootstatus|" + testUDID,
		"get_app_container|" + testUDID + "|" + testBundleID + "|app",
		"install|" + testUDID + "|" + app,
		"launch|--terminate-running-process|" + testUDID + "|" + testBundleID,
		"launch|--terminate-running-process|" + testUDID + "|" + testBundleID + "|-a",
		"terminate|" + testUDID + "|" + testBundleID,
	} {
		want = append(want, "simctl|--set|"+set+"|"+line+"|")
	}
	if got := strings.Split(strings.TrimSpace(string(log)), "\n"); !slices.Equal(got, want) {
		t.Errorf("command lines:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if env, _ := os.ReadFile(filepath.Join(dir, "env")); string(env) != "1 "+os.Getenv("HOME")+"\n" {
		t.Errorf("environment of the launch = %q", env)
	}
}

func TestRunSimctl(t *testing.T) {
	dir := scripts(t, map[string]string{"xcrun": `
case "$2" in
warn) echo a warning >&2; echo result ;;
fail) echo the reason >&2; exit 3 ;;
hang) sleep 60 & echo $! > child; wait ;;
esac`})
	if out, err := macTools.simctl(t.Context(), nil, "warn"); err != nil || !bytes.Equal(out, []byte("result\n")) {
		t.Errorf("output = %q, %v, want it without the warning", out, err)
	}
	if _, err := macTools.simctl(t.Context(), nil, "fail"); err == nil || !strings.Contains(err.Error(), "the reason") {
		t.Errorf("err = %v, want what simctl printed", err)
	}

	// simctl has children, which would outlive it.
	ctx, cancel := context.WithCancel(t.Context())
	failed := make(chan error)
	go func() {
		_, err := macTools.simctl(ctx, nil, "hang")
		failed <- err
	}()
	child := pidIn(t, filepath.Join(dir, "child"))
	cancel()
	if err := <-failed; err == nil {
		t.Error("a canceled command has succeeded")
	}
	eventually(t, "the child of simctl ends", func() bool { return hasEnded(child) })
}

func TestShowWindow(t *testing.T) {
	dir := scripts(t, map[string]string{"xcode-select": `echo "$PWD/Developer"`})
	if err := showWindow(t.Context(), testUDID, "set"); !errors.Is(err, errNoSimulatorApp) {
		t.Errorf("showWindow() = %v without a Simulator app, want %v", err, errNoSimulatorApp)
	}

	app := filepath.Join(dir, "Developer/Applications/Simulator.app/Contents/MacOS/Simulator")
	writeFile(t, app, `#!/bin/sh
cd '`+dir+`'
echo "$@" > args
echo $$ > pid
exec sleep 60
`)
	if err := os.Chmod(app, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := showWindow(ctx, testUDID, "set"); err != nil {
		t.Fatal(err)
	}
	window := pidIn(t, filepath.Join(dir, "pid"))
	if args, _ := os.ReadFile(filepath.Join(dir, "args")); string(args) != "-DeviceSetPath set -CurrentDeviceUDID "+testUDID+"\n" {
		t.Errorf("arguments = %s", args)
	}
	cancel()
	eventually(t, "the window closes", func() bool { return hasEnded(window) })
}
