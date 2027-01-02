package web

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/k-kohey/axe/internal/platform"
	pb "github.com/k-kohey/axe/internal/preview/previewproto"
)

// maxWaitingInput is how many commands may wait before touches and text are refused. Serve takes none while it
// ends a stream.
const maxWaitingInput = 128

// Phases that the server adds to those of streams.
const (
	phasePreparing = "preparing"
	phaseStopped   = "stopped"
)

var (
	errUnknownPreview = errors.New("there is no such preview")
	errStopped        = errors.New("the preview has stopped; a rebuild starts it again")
	errNotStarted     = errors.New("the preview has not started yet")
	errBusy           = errors.New("axe is busy, try again")
)

// server holds the previews that its clients see, and has preview.Serve show them in streams. A preview
// outlives its streams: it gets a new one for another device, and after an error.
type server struct {
	sources sources

	mu       sync.Mutex
	previews []*shownPreview // the oldest first
	lastID   int
	commands []*pb.Command // for Serve
	queued   chan struct{} // has room for one signal that there are commands

	version     int           // grows with every change that clients see
	listVersion int           // the version in which the list of previews has changed last
	changed     chan struct{} // closed by the next change

	clients usage // of the server, also by a page that is only open
	work    usage // on the previews: edits, requests other than for events, and the program that has started axe
}

// usage tells whether something is in use.
type usage struct {
	current int       // how many use it
	last    time.Time // when somebody has used it last, unless somebody does
}

func (u *usage) usedAt(t time.Time) {
	if t.After(u.last) {
		u.last = t
	}
}

// sources are what the server asks the project and simctl for. All but deviceFor can take a while.
type sources struct {
	files   func(context.Context) []file
	devices func(context.Context) ([]platform.AvailableDeviceType, error)
	// choose returns the device for previews whose client has named none.
	choose func() (platform.DeviceChoice, error)
	// savedAt returns when a Swift file of the project was saved last.
	savedAt func(context.Context) time.Time
	// builtAt returns when another build system has built the app last (see --build-info), or always the same if
	// axe builds it.
	builtAt func() time.Time
}

// file is a source file that has previews.
type file struct {
	Path string `json:"path"`
	Name string `json:"name"` // the path in the project
}

// shownPreview is a preview that a client has asked for.
type shownPreview struct {
	state    *pb.Preview // another one after each start and end of a stream
	streamID string      // of its stream, or "" if there is none, as before its start and after its end

	startedAt   time.Time
	builtAt     time.Time // see sources.builtAt, at the last start
	startedFile string    // the one that the stream has shown last, or was started for
	// previewIndex is the #Preview of startedFile that the user has gone to, and with which the next stream goes
	// on. It lacks what the current stream has not noticed yet, because it is busy. The user would have to go
	// there again, which is less trouble than counting here what the stream counts.
	previewIndex int32

	chosen platform.DeviceChoice // by axe, if the client has named no device
	udid   string                // of chosen, if the stream uses that simulator

	frame        []byte // JPEG
	frameVersion int

	// Checks ask whether the simulator shows the current code (see pb.Check).
	waiting  int   // number of requests that wait for an answer
	asked    int64 // number of the last check
	needed   int64 // number of the check after the last command that came while requests were waiting
	answered int64
	problem  string // from the last answer
	// turns grows with everything after which the screen can show something else, except what the app does.
	turns int
}

func newServer(sources sources) *server {
	started := usage{last: time.Now()}
	return &server{sources: sources, queued: make(chan struct{}, 1), changed: make(chan struct{}), clients: started, work: started}
}

// create shows another preview. Without a device, axe chooses one.
func (s *server) create(request *pb.PreviewRequest) *pb.Preview {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastID++
	p := &shownPreview{state: &pb.Preview{Id: strconv.Itoa(s.lastID)}}
	p.request(request)
	s.previews = append(s.previews, p)
	s.start(p)
	return clone(p.state)
}

// request puts what the client wants to see into the state of p.
func (p *shownPreview) request(request *pb.PreviewRequest) {
	p.state.File = cmp.Or(request.GetFile(), p.state.GetFile())
	if request.GetDeviceType() != "" {
		p.setDevice(request.GetDeviceType(), request.GetRuntime())
	}
}

func (p *shownPreview) setDevice(deviceType, runtime string) {
	p.state.DeviceType, p.state.Runtime = deviceType, runtime
	// An identifier is like com.apple.CoreSimulator.SimDeviceType.iPhone-16-Pro.
	p.state.DeviceName = strings.ReplaceAll(strings.TrimPrefix(path.Ext(deviceType), "."), "-", " ")
}

func clone(state *pb.Preview) *pb.Preview { return proto.CloneOf(state) }

// with calls do with a preview, and returns its state afterwards.
func (s *server) with(id string, do func(*shownPreview) error) (*pb.Preview, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.find(func(p *shownPreview) bool { return p.state.GetId() == id })
	if p == nil {
		return nil, errUnknownPreview
	}
	if err := do(p); err != nil {
		return nil, err
	}
	return clone(p.state), nil
}

func (s *server) find(match func(*shownPreview) bool) *shownPreview {
	if i := slices.IndexFunc(s.previews, match); i >= 0 {
		return s.previews[i]
	}
	return nil
}

// change shows another file or device. The stream goes on to another file, because the app contains all files.
func (s *server) change(id string, request *pb.PreviewRequest) (*pb.Preview, error) {
	return s.with(id, func(p *shownPreview) error {
		before := clone(p.state)
		p.request(request)
		switch {
		case p.state.GetPhase() == phaseStopped || p.state.GetDeviceType() != before.GetDeviceType() || p.state.GetRuntime() != before.GetRuntime():
			s.start(p)
		case p.state.GetFile() != before.GetFile():
			s.command(p, &pb.Command{Payload: &pb.Command_SwitchFile{SwitchFile: &pb.SwitchFile{File: p.state.GetFile()}}})
			s.listChanged()
		}
		return nil
	})
}

func (s *server) next(id string) (*pb.Preview, error) {
	return s.with(id, func(p *shownPreview) error {
		if err := p.notRunning(); err != nil {
			return err
		}
		s.command(p, &pb.Command{Payload: &pb.Command_NextPreview{NextPreview: &pb.NextPreview{}}})
		return nil
	})
}

// notRunning returns an error unless p has an app to operate.
func (p *shownPreview) notRunning() error {
	switch {
	case p.state.GetPhase() == phaseStopped:
		return errStopped
	case p.state.GetDeviceUdid() == "":
		return errNotStarted
	}
	return nil
}

func (s *server) rebuild(id string) (*pb.Preview, error) {
	return s.with(id, func(p *shownPreview) error {
		if p.state.GetPhase() == phaseStopped || !s.sources.builtAt().Equal(p.builtAt) {
			s.start(p) // with the app that is there now
			return nil
		}
		s.command(p, &pb.Command{Payload: &pb.Command_ForceRebuild{ForceRebuild: &pb.ForceRebuild{}}})
		return nil
	})
}

func (s *server) input(id string, inputs []*pb.Input) error {
	_, err := s.with(id, func(p *shownPreview) error {
		if err := p.notRunning(); err != nil {
			return err
		}
		if len(s.commands)+len(inputs) > maxWaitingInput && !slices.ContainsFunc(inputs, isTouchUp) {
			return errBusy
		}
		for _, input := range inputs {
			s.send(p.streamID, &pb.Command{Payload: &pb.Command_Input{Input: input}})
		}
		return nil
	})
	return err
}

// isTouchUp tells inputs without which a finger would stay on the screen.
func isTouchUp(input *pb.Input) bool { return input.GetTouchUp() != nil }

func (s *server) remove(id string) error {
	_, err := s.with(id, func(p *shownPreview) error {
		s.end(p)
		s.previews = slices.DeleteFunc(s.previews, func(other *shownPreview) bool { return other == p })
		s.listChanged()
		return nil
	})
	return err
}

// list returns all previews.
func (s *server) list() *pb.Previews {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.states()
}

func (s *server) states() *pb.Previews {
	all := &pb.Previews{}
	for _, p := range s.previews {
		all.Previews = append(all.Previews, clone(p.state))
	}
	return all
}

// start shows p in a new stream instead of its current one.
func (s *server) start(p *shownPreview) {
	s.end(p)
	p.reset(phasePreparing)
	p.startedAt, p.builtAt = time.Now(), s.sources.builtAt()
	s.listChanged()
	if p.state.GetDeviceType() != "" {
		s.addStream(p)
		return
	}
	state := p.state
	go func() {
		choice, err := s.sources.choose()
		s.mu.Lock()
		defer s.mu.Unlock()
		if p.state != state || !slices.Contains(s.previews, p) {
			return // the client has named a device in the meantime, or does not want the preview anymore
		}
		if err != nil {
			slog.Warn("Cannot choose a simulator", "err", err)
			s.stopped(p, "choosing a simulator: "+err.Error(), "")
			return
		}
		p.chosen = choice
		p.setDevice(choice.DeviceType, choice.Runtime)
		s.addStream(p)
		s.listChanged()
	}()
}

// reset forgets what the last stream has told, such as its simulator.
func (p *shownPreview) reset(phase string) {
	old := p.state
	p.state = &pb.Preview{Id: old.GetId(), File: old.GetFile(), DeviceType: old.GetDeviceType(), Runtime: old.GetRuntime(), DeviceName: old.GetDeviceName(), Phase: phase}
	p.frame = nil
}

func (s *server) addStream(p *shownPreview) {
	p.streamID = rand.Text()
	if p.startedFile != p.state.GetFile() {
		p.startedFile, p.previewIndex = p.state.GetFile(), 0
	}
	p.udid = s.simulatorFor(p)
	add := &pb.AddStream{File: p.state.GetFile(), DeviceType: p.state.GetDeviceType(), Runtime: p.state.GetRuntime(), PreviewIndex: p.previewIndex}
	if udid := p.udid; udid != "" {
		add.DeviceUdid = &udid // not that of p, which can change before Serve takes the command
	}
	s.command(p, &pb.Command{Payload: &pb.Command_AddStream{AddStream: add}})
}

// simulatorFor returns the UDID of the simulator to use for p, or "" for any one of its kind. Only one preview
// at a time can have the one that the user has named for axe, or as the default.
func (s *server) simulatorFor(p *shownPreview) string {
	if p.state.GetDeviceType() != p.chosen.DeviceType || p.state.GetRuntime() != p.chosen.Runtime ||
		s.find(func(other *shownPreview) bool { return other != p && other.udid == p.chosen.UDID }) != nil {
		return ""
	}
	return p.chosen.UDID
}

// end ends the stream of p, if there is one. Nothing that it still reports is about p anymore.
func (s *server) end(p *shownPreview) {
	if p.streamID != "" {
		s.send(p.streamID, &pb.Command{Payload: &pb.Command_RemoveStream{RemoveStream: &pb.RemoveStream{}}})
	}
	p.streamID, p.udid = "", ""
	p.turns++
}

// stopped records that p has no stream anymore, and why.
func (s *server) stopped(p *shownPreview, message, diagnostic string) {
	p.streamID, p.udid = "", ""
	p.turns++
	p.reset(phaseStopped)
	p.state.Message, p.state.Diagnostic = message, diagnostic
	s.listChanged()
}

// command sends a command that changes what p shows, if there is a stream. It makes what Serve has answered
// before worthless.
func (s *server) command(p *shownPreview, command *pb.Command) {
	s.send(p.streamID, command)
	p.turns++
	if p.waiting > 0 {
		p.needed = s.check(p)
	}
}

// check asks whether the simulator shows the current code, and returns the number of the question.
func (s *server) check(p *shownPreview) int64 {
	p.asked++
	s.send(p.streamID, &pb.Command{Payload: &pb.Command_Check{Check: &pb.Check{Number: p.asked}}})
	return p.asked
}

// send queues a command. It never blocks: Serve takes no command while it waits for the end of a stream, which
// in turn can wait for handle.
func (s *server) send(streamID string, command *pb.Command) {
	if streamID == "" {
		return // addStream tells all that the stream has to know
	}
	command.StreamId = streamID
	s.commands = append(s.commands, command)
	select {
	case s.queued <- struct{}{}:
	default:
	}
}

// forwardCommands passes the commands on to Serve until ctx is done.
func (s *server) forwardCommands(ctx context.Context, commands chan<- *pb.Command) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.queued:
		}
		for {
			s.mu.Lock()
			if len(s.commands) == 0 {
				s.mu.Unlock()
				break
			}
			next := s.commands[0]
			s.commands = s.commands[1:]
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case commands <- next:
			}
		}
	}
}

// handle takes an event of Serve.
func (s *server) handle(event *pb.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.find(func(p *shownPreview) bool { return p.streamID != "" && p.streamID == event.GetStreamId() })
	if p == nil {
		return // of a stream that was replaced
	}
	switch {
	case event.GetJpeg() != nil:
		if !bytes.Equal(p.frame, event.GetJpeg()) {
			p.frame = event.GetJpeg()
			p.frameVersion = s.nextVersion()
		}
		return

	case event.GetStreamStarted() != nil:
		started := event.GetStreamStarted()
		p.turns++
		p.state.PreviewCount, p.state.DeviceUdid, p.state.DeviceSet = started.GetPreviewCount(), started.GetDeviceUdid(), started.GetDeviceSet()
		// What can end the stream from now on, such as that the simulator is gone, is not about a file.
		p.startedFile, p.previewIndex = started.GetFile(), started.GetPreviewIndex()

	case event.GetStreamStatus().GetPhase() == "switch_failed":
		s.start(p) // builds the app again, and reports what is wrong if that does not help

	case event.GetStreamStatus() != nil:
		s.work.usedAt(time.Now()) // after an edit, also of a file that savedAt does not know, such as the network rules
		p.state.Phase, p.state.Diagnostic = event.GetStreamStatus().GetPhase(), event.GetStreamStatus().GetDiagnostic()
		p.turns++
		p.state.InputError = "" // was about what the app has shown before
		p.frame = nil           // clients wait for the next one, even if it is equal

	case event.GetStreamStopped() != nil:
		stopped := event.GetStreamStopped()
		switch {
		case p.state.GetFile() != p.startedFile:
			p.streamID = ""
			s.start(p) // the error is about a file that nobody wants to see anymore
		case stopped.GetReason() == "device_unavailable" && p.udid != "" && p.chosen.IsDefault:
			// Something else has taken the default simulator since axe chose it, or has deleted it.
			slog.Warn("Cannot use the default simulator, using another one like it", "udid", p.udid, "err", stopped.GetMessage())
			p.chosen.UDID, p.streamID = "", ""
			s.start(p)
		default:
			s.stopped(p, cmp.Or(stopped.GetMessage(), stopped.GetReason()), stopped.GetDiagnostic())
		}

	case event.GetInputStatus() != nil:
		p.state.InputError = event.GetInputStatus().GetError()

	case event.GetChecked() != nil:
		p.answered, p.problem = event.GetChecked().GetNumber(), event.GetChecked().GetProblem()
		p.state.Diagnostic = cmp.Or(p.state.GetDiagnostic(), p.problem)
		if p.problem == "" {
			p.state.Diagnostic = "" // was that of an earlier check
		}
	}
	s.listChanged()
}

func (s *server) listChanged() { s.listVersion = s.nextVersion() }

func (s *server) nextVersion() int {
	s.version++
	close(s.changed)
	s.changed = make(chan struct{})
	return s.version
}

// update is an event for clients.
type update struct {
	name string
	data []byte // JSON
}

// since returns what has changed after a version, the current version, and a channel that is closed by the next
// change. A client that is slow skips frames instead of falling behind. wantsFrames gets the ID of a preview.
func (s *server) since(version int, wantsFrames func(id string) bool) (updates []update, current int, changed <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listVersion > version || version == 0 {
		updates = append(updates, update{"previews", toJSON(s.states())})
	}
	for _, p := range s.previews {
		if p.frame != nil && p.frameVersion > version && wantsFrames(p.state.GetId()) {
			updates = append(updates, update{"frame", frameJSON(p.state.GetId(), p.frame)})
		}
	}
	return updates, s.version, s.changed
}

// toJSON also includes fields without a value, which is what clients expect of them.
func toJSON(m proto.Message) []byte {
	data, err := protojson.MarshalOptions{EmitUnpopulated: true}.Marshal(m)
	if err != nil {
		slog.Error("Cannot describe the previews", "err", err) // cannot happen: all text is valid UTF-8
	}
	return data
}

// frameJSON returns a pb.Frame as JSON. protojson would take a string, to be converted twice.
func frameJSON(id string, jpeg []byte) []byte {
	data, err := json.Marshal(struct {
		ID   string `json:"id"`
		JPEG []byte `json:"jpeg"`
	}{id, jpeg})
	if err != nil {
		slog.Error("Cannot describe a frame", "err", err) // cannot happen
	}
	return data
}

// wait returns the state of a preview once the simulator shows the code that is on disk now, or it is clear that
// it will not, or ctx is done. Its field current tells which.
func (s *server) wait(ctx context.Context, id string) (*pb.Preview, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.find(func(p *shownPreview) bool { return p.state.GetId() == id })
	if p == nil {
		return nil, errUnknownPreview
	}
	p.waiting++
	defer func() { p.waiting-- }()
	number := s.check(p)

	stillSince := -1 // p.turns when the screen was still, which the check with that number was asked after
	startedAgain := false
	for {
		isStopped := p.state.GetPhase() == phaseStopped
		isAnswered := p.answered >= max(number, p.needed) // the last check can be that of another request
		switch {
		case !slices.Contains(s.previews, p):
			return nil, errUnknownPreview
		case ctx.Err() != nil:
			return withCurrent(p.state, false), nil
		case isStopped && !startedAgain:
			// Only once: a build that fails and writes Swift files itself would never end.
			startedAgain = true
			s.startAfterEdit(ctx, p)
		case isStopped, isAnswered && p.problem != "":
			return withCurrent(p.state, false), nil
		case !isAnswered:
			s.waitForChange(ctx)
		case p.turns == stillSince:
			return withCurrent(p.state, true), nil
		case s.waitUntilStill(ctx, p):
			// The app can have crashed since the last check, and then the home screen is still.
			stillSince = p.turns
			number = s.check(p)
		}
	}
}

func withCurrent(state *pb.Preview, current bool) *pb.Preview {
	state = clone(state)
	state.Current = &current
	return state
}

// startAfterEdit starts p again, which has stopped, if Swift files were saved since its last start. Without a
// stream, nothing else follows them. The first build often fails. The lock is released meanwhile.
func (s *server) startAfterEdit(ctx context.Context, p *shownPreview) {
	startedAt := p.startedAt
	s.mu.Unlock()
	isSaved := s.sources.savedAt(ctx).After(startedAt)
	s.mu.Lock()
	// Another client can have started or removed it in the meantime.
	if isSaved && p.startedAt.Equal(startedAt) && slices.Contains(s.previews, p) {
		s.start(p)
	}
}

// Pace of waitUntilStill. A view that appears with an animation takes well under a second; the timeout is for
// previews that never stop moving.
const (
	stillInterval = 250 * time.Millisecond
	stillTimeout  = 3 * time.Second
)

// waitUntilStill waits until the screen has stopped changing, so that a screenshot does not show the app fading in.
// It returns false if something else has happened to p, whose result is still to come.
//
// A view that takes longer than stillInterval before it changes, for example because it loads data, passes for a
// still one. Nothing tells when such a view is complete.
func (s *server) waitUntilStill(ctx context.Context, p *shownPreview) bool {
	ctx, cancel := context.WithTimeout(ctx, stillTimeout)
	defer cancel()
	turns := p.turns
	for ctx.Err() == nil && p.turns == turns {
		before := p.frameVersion
		s.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-time.After(stillInterval):
		}
		s.mu.Lock()
		if p.frame != nil && p.frameVersion == before {
			break
		}
	}
	return p.turns == turns
}

// waitForChange waits with the lock released.
func (s *server) waitForChange(ctx context.Context) {
	changed := s.changed
	s.mu.Unlock()
	defer s.mu.Lock()
	select {
	case <-ctx.Done():
	case <-changed:
	}
}

// begin counts a use of s.clients or s.work, which the returned function ends.
func (s *server) begin(u *usage) (end func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u.current++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		u.current--
		u.usedAt(time.Now())
	}
}

// limits are for how long axe stays without use. Either both are set or none, and then it stays forever.
type limits struct {
	unused time.Duration // without any client
	idle   time.Duration // without work on the previews, also if a page is open
}

// waitUntilUnused returns why axe is not needed anymore, or "" when ctx is done.
func (s *server) waitUntilUnused(ctx context.Context, limits limits) (reason string) {
	for {
		unused, idle := s.unusedFor()
		if unused >= limits.unused {
			return fmt.Sprintf("Nobody has used the previews for %s", limits.unused)
		}
		if idle >= limits.idle {
			s.addEdits(ctx)
			if _, idle = s.unusedFor(); idle >= limits.idle {
				return fmt.Sprintf("Nobody has worked with the previews for %s", limits.idle)
			}
		}
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(limits.unused / 20):
		}
	}
}

// addEdits counts edits as work on the previews. That of a file that no preview uses is noticed only here, and not
// before it matters, because it takes a look at all files of the project.
func (s *server) addEdits(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute) // git can hang, and then axe would stay
	defer cancel()
	savedAt := s.sources.savedAt(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	// Counted from now, the time stands still while the Mac sleeps, like that of other work. The date of a file goes on.
	now := time.Now()
	s.work.usedAt(now.Add(-now.Sub(savedAt)))
}

// unusedFor returns for how long there has been no client, and for how long nobody has worked with the previews. A preview
// that is on its way counts as both.
func (s *server) unusedFor() (unused, idle time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	isStarting := s.find(isBusy) != nil
	for _, u := range []*usage{&s.clients, &s.work} {
		if u.current > 0 || isStarting {
			u.usedAt(time.Now())
		}
	}
	return time.Since(s.clients.last), time.Since(s.work.last)
}

func isBusy(p *shownPreview) bool {
	return !slices.Contains([]string{"running", "build_failed", phaseStopped}, p.state.GetPhase())
}
