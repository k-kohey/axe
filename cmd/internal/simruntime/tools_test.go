package simruntime

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	pb "github.com/k-kohey/axe/internal/idb/idbproto"
	"google.golang.org/grpc"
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

type companionServer struct {
	pb.UnimplementedCompanionServiceServer
	mu      sync.Mutex
	touches []string
}

func (*companionServer) Describe(context.Context, *pb.TargetDescriptionRequest) (*pb.TargetDescriptionResponse, error) {
	return &pb.TargetDescriptionResponse{TargetDescription: &pb.TargetDescription{
		ScreenDimensions: &pb.ScreenDimensions{WidthPoints: 390, HeightPoints: 844},
	}}, nil
}

func (s *companionServer) Hid(stream grpc.ClientStreamingServer[pb.HIDEvent, pb.HIDResponse]) error {
	for {
		event, err := stream.Recv()
		if err != nil {
			return stream.SendAndClose(&pb.HIDResponse{})
		}
		s.mu.Lock()
		s.touches = append(s.touches, event.GetPress().GetDirection().String())
		s.mu.Unlock()
	}
}

func TestMacTools_Session(t *testing.T) {
	listener, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	server, companion := grpc.NewServer(), &companionServer{}
	pb.RegisterCompanionServiceServer(server, companion)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	_, port, _ := net.SplitHostPort(listener.Addr().String())

	dir := scripts(t, map[string]string{
		"xcrun": `printf '%s|' "$@" >> log; echo >> log
echo a warning >&2
case "$4" in
launch) echo "` + testBundleID + `: 4711"; echo "$SIMCTL_CHILD_HOGE $HOME" > env ;;
get_app_container) echo no such app >&2; exit 2 ;;
esac`,
		"idb_companion": `printf '%s|' "$@" >> log; echo >> log
case "$1" in
--boot) echo '{"state":"Booted"}' ;;
--udid) echo $$ > pid; echo '{"grpc_port":` + port + `}'; exec sleep 60 ;;
esac`,
	})
	set := t.TempDir()
	mac := &fakeMac{t: t, setPath: set, simulators: map[string]*fakeSimulator{testUDID: {}, otherUDID: {}}}
	m, err := New(t.Context(), WithDeviceSetPath(set), func(m *RuntimeManager) { m.simctl = mac })
	if err != nil {
		t.Fatal(err)
	}
	app := newApp(t, "v1")
	id := mac.start(m, app)
	pid, err := m.LaunchApp(t.Context(), id, testBundleID, map[string]string{"SIMCTL_CHILD_HOGE": "1"}, []string{"-a"})
	if err != nil || pid != 4711 {
		t.Errorf("LaunchApp() = %d, %v", pid, err)
	}

	for _, input := range []InputEvent{{TouchDown: &Point{}}, {TouchMove: &Point{}}, {TouchUp: &Point{}}} {
		ctx, cancel := context.WithCancel(t.Context()) // as for the requests to a server
		if err := m.SendInput(ctx, id, input); err != nil {
			t.Error(err)
		}
		cancel()
	}
	companion.mu.Lock()
	if want := []string{"DOWN", "DOWN", "UP"}; !slices.Equal(companion.touches, want) {
		t.Errorf("touches = %v, want %v", companion.touches, want)
	}
	companion.mu.Unlock()

	idb := pidIn(t, filepath.Join(dir, "pid"))
	if hasEnded(idb) {
		t.Error("idb_companion has ended during the session")
	}
	if err := m.StopSession(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if !hasEnded(idb) {
		t.Error("idb_companion still runs after the session")
	}

	log, err := os.ReadFile(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	simctl := "simctl|--set|" + set + "|"
	want := []string{
		"--boot|" + testUDID + "|--device-set-path|" + set + "|",
		"--udid|" + testUDID + "|--grpc-port|0|--terminate-offline|1|--device-set-path|" + set + "|",
		simctl + "get_app_container|" + testUDID + "|" + testBundleID + "|app|",
		simctl + "install|" + testUDID + "|" + app + "|",
		simctl + "launch|--terminate-running-process|" + testUDID + "|" + testBundleID + "|",
		simctl + "launch|--terminate-running-process|" + testUDID + "|" + testBundleID + "|-a|",
		simctl + "terminate|" + testUDID + "|" + testBundleID + "|",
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
