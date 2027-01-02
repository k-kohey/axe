package simruntime

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrSessionNotFound is what the methods of Manager return for an unknown session id.
var ErrSessionNotFound = errors.New("session not found")

// ErrInvalidArgument is what the methods of Manager return for a request that has to be changed
// before it can work.
var ErrInvalidArgument = errors.New("invalid argument")

// ErrNoAnswer is what the methods of Manager return if the simulator has not answered within the
// limit of a step. It hangs then, or is so slow that another try would mostly take as long.
var ErrNoAnswer = errors.New("no answer")

func missing(what string) error {
	return fmt.Errorf("%w: %s is required", ErrInvalidArgument, what)
}

type DeviceType struct {
	Identifier string
	Name       string
	Runtimes   []Runtime
}

type Runtime struct {
	Identifier string
	Name       string
}

type LaunchTarget struct {
	AppBundle    *AppBundle
	InstalledApp *InstalledApp
}

type AppBundle struct {
	Path     string
	BundleID string
}

type InstalledApp struct {
	BundleID string
}

type CreateSessionRequest struct {
	DeviceType string
	Runtime    string
	DeviceUDID string
	NoHeadless bool
	Target     LaunchTarget
}

// validate finds what cannot work before a simulator is booted in vain.
func (r CreateSessionRequest) validate() error {
	switch app, installed := r.Target.AppBundle, r.Target.InstalledApp; {
	case r.DeviceUDID == "" && r.DeviceType == "":
		return missing("device type")
	case r.DeviceUDID == "" && r.Runtime == "":
		return missing("runtime")
	case app != nil && app.Path == "":
		return missing("app bundle path")
	case installed != nil && installed.BundleID == "":
		return missing("bundle id of the installed app")
	case app != nil:
		_, err := bundleIDFromApp(app.Path)
		return err
	}
	return nil
}

type SessionState string

const (
	SessionStarting SessionState = "starting"
	SessionRunning  SessionState = "running"
	SessionStopped  SessionState = "stopped"
	SessionFailed   SessionState = "failed"
)

type SessionInfo struct {
	ID           string
	DeviceUDID   string
	DeviceType   string
	Runtime      string
	State        SessionState
	BundleID     string
	ScreenWidth  int
	ScreenHeight int
}

type InputEvent struct {
	TouchDown *Point
	TouchMove *Point
	TouchUp   *Point
	Text      string
	Tap       *Point
	Swipe     *Swipe
	Scroll    *Scroll
}

type Point struct {
	X float64
	Y float64
}

// Scroll is what a wheel or a trackpad does with the mouse at X and Y. The deltas are parts of the width and
// the height of the screen, positive ones show what is to the right or below.
type Scroll struct {
	X, Y           float64
	DeltaX, DeltaY float64
}

type Swipe struct {
	StartX          float64
	StartY          float64
	EndX            float64
	EndY            float64
	DurationSeconds float64
}

type Event struct {
	SessionID string
	Time      time.Time
	Status    *StatusEvent
	Stopped   *StoppedEvent
	Error     *ErrorEvent
}

type StatusEvent struct {
	Phase string
}

type StoppedEvent struct {
	Reason  string
	Message string
}

type ErrorEvent struct {
	Message string
}

type VideoFrame struct {
	SessionID string
	JPEG      []byte // read-only, because frames with the same picture share it
	Width     int
	Height    int
	Time      time.Time
}

type Manager interface {
	ListDevices(ctx context.Context) ([]DeviceType, error)
	CreateSession(ctx context.Context, req CreateSessionRequest) (*SessionInfo, error)
	GetSession(id string) (*SessionInfo, error)
	StopSession(ctx context.Context, id string) error
	InstallApp(ctx context.Context, id, appPath string) error
	StartOver(ctx context.Context, id string) (bool, error)
	// LaunchApp starts a new process of the app, ending a running one. It returns the process
	// id, or 0 if that is unknown.
	LaunchApp(ctx context.Context, id, bundleID string, env map[string]string, args []string) (pid int, err error)
	TerminateApp(ctx context.Context, id, bundleID string) error
	SendInput(ctx context.Context, id string, input InputEvent) error
	Screenshot(ctx context.Context, id string) ([]byte, error)
	SubscribeEvents(ctx context.Context, id string) (<-chan Event, error)
	WatchVideo(ctx context.Context, id string, fps int) (<-chan VideoFrame, error)
	Shutdown(ctx context.Context)
}
