package preview

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/preview/build"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
	"github.com/k-kohey/axe/internal/simruntime"
)

type fakeSimRuntimeManager struct {
	mu sync.Mutex

	createReqs []simruntime.CreateSessionRequest
	install    []string
	launches   []runtimeLaunchCall
	inputs     []simruntime.InputEvent
	terminated []string
	stopped    []string
	shutdown   bool
	screenshot []byte
	screen     fakeScreen // drawn by Screenshot unless screenshot is set

	frames        chan simruntime.VideoFrame
	events        chan simruntime.Event
	watchVideoErr error
	createErr     error
	installErr    error
	inputErr      error
	failLaunches  int // number of launches that fail before one succeeds
	launchErr     error
	onCreate      func(context.Context) error
	onStop        func()
	onLaunch      func(runtimeLaunchCall)
	launchPID     int // 0: unknown, so only the socket tells that the app launched
}

type runtimeLaunchCall struct {
	sessionID string
	bundleID  string
	env       map[string]string
	args      []string
	values    string // what storehook reads at this launch; axe deletes the file later
}

func newFakeSimRuntimeManager() *fakeSimRuntimeManager {
	return &fakeSimRuntimeManager{
		frames: make(chan simruntime.VideoFrame, 1),
		events: make(chan simruntime.Event, 1),
	}
}

// forAll is a runtimeFunc.
func (m *fakeSimRuntimeManager) forAll(context.Context, string) (simruntime.Manager, string, error) {
	return m, "/devices", nil
}

func (m *fakeSimRuntimeManager) ListDevices(context.Context) ([]simruntime.DeviceType, error) {
	return nil, nil
}

func (m *fakeSimRuntimeManager) CreateSession(ctx context.Context, req simruntime.CreateSessionRequest) (*simruntime.SessionInfo, error) {
	if m.onCreate != nil {
		if err := m.onCreate(ctx); err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.createErr != nil {
		return nil, m.createErr
	}
	m.createReqs = append(m.createReqs, req)
	udid := req.DeviceUDID
	if udid == "" {
		udid = "SIMRUNTIME-UDID"
		if n := len(m.createReqs); n > 1 {
			udid = fmt.Sprintf("%s-%d", udid, n)
		}
	}
	return &simruntime.SessionInfo{
		ID:           fmt.Sprintf("session-%d", len(m.createReqs)),
		DeviceUDID:   udid,
		DeviceType:   req.DeviceType,
		Runtime:      req.Runtime,
		State:        simruntime.SessionRunning,
		ScreenWidth:  390,
		ScreenHeight: 844,
	}, nil
}

func (m *fakeSimRuntimeManager) GetSession(string) (*simruntime.SessionInfo, error) {
	return nil, nil
}

func (m *fakeSimRuntimeManager) StopSession(_ context.Context, id string) error {
	if m.onStop != nil {
		m.onStop()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopped = append(m.stopped, id)
	return nil
}

func (m *fakeSimRuntimeManager) InstallApp(_ context.Context, _ string, appPath string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.install = append(m.install, appPath)
	return m.installErr
}

func (m *fakeSimRuntimeManager) StartOver(context.Context, string) (bool, error) {
	return false, nil
}

func (m *fakeSimRuntimeManager) LaunchApp(_ context.Context, id, bundleID string, env map[string]string, args []string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failLaunches > 0 {
		m.failLaunches--
		return 0, errors.New("launch failed")
	}
	if m.launchErr != nil {
		return 0, m.launchErr
	}
	values, _ := os.ReadFile(env["SIMCTL_CHILD_STOREHOOK_VALUES"])
	launch := runtimeLaunchCall{
		sessionID: id,
		bundleID:  bundleID,
		env:       env,
		args:      args,
		values:    string(values),
	}
	m.launches = append(m.launches, launch)
	if m.onLaunch != nil {
		m.onLaunch(launch)
	}
	return m.launchPID, nil
}

func (m *fakeSimRuntimeManager) TerminateApp(_ context.Context, id, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.terminated = append(m.terminated, id)
	return nil
}

func (m *fakeSimRuntimeManager) SendInput(_ context.Context, _ string, input simruntime.InputEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.inputs = append(m.inputs, input)
	return m.inputErr
}

func (m *fakeSimRuntimeManager) Screenshot(context.Context, string) ([]byte, error) {
	if m.screenshot != nil {
		return m.screenshot, nil
	}
	return m.screen.png(), nil
}

func (m *fakeSimRuntimeManager) SubscribeEvents(ctx context.Context, _ string) (<-chan simruntime.Event, error) {
	if ctx.Err() != nil {
		ended := make(chan simruntime.Event)
		close(ended)
		return ended, nil
	}
	return m.events, nil
}

func (m *fakeSimRuntimeManager) WatchVideo(ctx context.Context, id string, _ int) (<-chan simruntime.VideoFrame, error) {
	if m.watchVideoErr != nil {
		return nil, m.watchVideoErr
	}
	out := make(chan simruntime.VideoFrame)
	if ctx.Err() != nil {
		close(out)
		return out, nil
	}
	go func() {
		defer close(out)
		for {
			select {
			case <-ctx.Done():
				return
			case frame, ok := <-m.frames:
				if !ok {
					return
				}
				frame.SessionID = id
				out <- frame
			}
		}
	}()
	return out, nil
}

func (m *fakeSimRuntimeManager) Shutdown(context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.shutdown = true
}

func (m *fakeSimRuntimeManager) isShutDown() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.shutdown
}

func TestInputToRuntimeEventConvertsTouchAndText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		input *pb.Input
		check func(t *testing.T, event simruntime.InputEvent)
	}{
		{
			name:  "touch down",
			input: &pb.Input{Event: &pb.Input_TouchDown{TouchDown: &pb.TouchEvent{X: 0.1, Y: 0.2}}},
			check: func(t *testing.T, event simruntime.InputEvent) {
				t.Helper()
				if event.TouchDown == nil || event.TouchDown.X != 0.1 || event.TouchDown.Y != 0.2 {
					t.Fatalf("event = %+v", event)
				}
			},
		},
		{
			name:  "touch move",
			input: &pb.Input{Event: &pb.Input_TouchMove{TouchMove: &pb.TouchEvent{X: 0.3, Y: 0.4}}},
			check: func(t *testing.T, event simruntime.InputEvent) {
				t.Helper()
				if event.TouchMove == nil || event.TouchMove.X != 0.3 || event.TouchMove.Y != 0.4 {
					t.Fatalf("event = %+v", event)
				}
			},
		},
		{
			name:  "touch up",
			input: &pb.Input{Event: &pb.Input_TouchUp{TouchUp: &pb.TouchEvent{X: 0.5, Y: 0.6}}},
			check: func(t *testing.T, event simruntime.InputEvent) {
				t.Helper()
				if event.TouchUp == nil || event.TouchUp.X != 0.5 || event.TouchUp.Y != 0.6 {
					t.Fatalf("event = %+v", event)
				}
			},
		},
		{
			name:  "scroll",
			input: &pb.Input{Event: &pb.Input_Scroll{Scroll: &pb.ScrollEvent{X: 0.1, Y: 0.2, DeltaX: 0.3, DeltaY: 0.4}}},
			check: func(t *testing.T, event simruntime.InputEvent) {
				t.Helper()
				if want := (simruntime.Scroll{X: 0.1, Y: 0.2, DeltaX: 0.3, DeltaY: 0.4}); event.Scroll == nil || *event.Scroll != want {
					t.Fatalf("event = %+v", event)
				}
			},
		},
		{
			name:  "text",
			input: &pb.Input{Event: &pb.Input_Text{Text: &pb.TextEvent{Value: "hello"}}},
			check: func(t *testing.T, event simruntime.InputEvent) {
				t.Helper()
				if event.Text != "hello" {
					t.Fatalf("event = %+v", event)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.check(t, inputToRuntimeEvent(tt.input))
		})
	}
}

func setupSimRuntimeStreamTestProject(t *testing.T, tmpDir string) (ProjectConfig, *build.Settings, FileCopier) {
	t.Helper()

	buildDir := filepath.Join(tmpDir, "build")
	builtProducts := filepath.Join(buildDir, "Build", "Products", "Debug-iphonesimulator")
	appDir := filepath.Join(builtProducts, "TestModule.app")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	plistContent := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>com.example.TestModule</string>
</dict></plist>`
	if err := os.WriteFile(filepath.Join(appDir, "Info.plist"), []byte(plistContent), 0o644); err != nil {
		t.Fatal(err)
	}
	sourceFile := filepath.Join(tmpDir, "ContentView.swift")
	if err := os.WriteFile(sourceFile, []byte("import SwiftUI\nstruct ContentView: View { var body: some View { Text(\"Hi\") } }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	projPath := filepath.Join(tmpDir, "TestModule.xcodeproj")
	if err := os.MkdirAll(projPath, 0o755); err != nil {
		t.Fatal(err)
	}
	pc, err := build.NewProjectConfig(projPath, "", "TestModule", "Debug")
	if err != nil {
		t.Fatal(err)
	}
	bs := &build.Settings{
		ModuleName:       "TestModule",
		AppBundleName:    "TestModule.app",
		BundleID:         "com.example.TestModule",
		OriginalBundleID: "com.example.TestModule",
		BuiltProductsDir: builtProducts,
		DeploymentTarget: "17.0",
		SwiftVersion:     "5.9",
	}
	return pc, bs, &sessionFileCopier{bs: bs, src: appDir}
}

func waitForCondition(t *testing.T, timeout time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.After(timeout)
	for {
		if ok() {
			return
		}
		select {
		case <-deadline:
			t.Fatal("timed out waiting for condition")
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}
}
