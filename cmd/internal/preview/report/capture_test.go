package report

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/k-kohey/axe/internal/preview"
	"github.com/k-kohey/axe/internal/preview/analysis"
	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/preview/codegen"
	"github.com/k-kohey/axe/internal/simruntime"
)

// fakeSimulators show previews such as "A.swift#0", the first one of A.swift. The name is also
// the content of the picture.
type fakeSimulators struct {
	t       *testing.T
	prepare func() error
	start   func(ctx context.Context, sim int) error                 // simulators count from 1
	show    func(ctx context.Context, sim int, preview string) error // nil shows every preview
	picture func(preview string) ([]byte, error)                     // nil takes the name
	setPath string                                                   // of the device set that axe manages
	opened  func(path string)                                        // gets the finished report

	mu      sync.Mutex
	device  string
	planned int
	started int
	running int
	shown   []string // every attempt, in order
	done    bool
}

func (f *fakeSimulators) outside() outside {
	return outside{
		simulators: func(_ context.Context, opts ReportOptions, _ *build.Preparer, n int) (openSession, func(), error) {
			f.device, f.planned = opts.Device, n
			if f.prepare != nil {
				if err := f.prepare(); err != nil {
					return nil, nil, err
				}
			}
			return f.open, f.finish, nil
		},
		show: func(path string) {
			if f.opened != nil {
				f.opened(path)
			}
		},
	}
}

func (f *fakeSimulators) write(ctx context.Context, opts ReportOptions, blocks []fileBlocks) error {
	return report{opts: opts, blocks: blocks, out: f.outside()}.write(ctx)
}

func (f *fakeSimulators) open(ctx context.Context) (session, error) {
	f.mu.Lock()
	f.started++
	sim := f.started
	f.mu.Unlock()
	if f.start != nil {
		if err := f.start(ctx, sim); err != nil {
			return nil, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running++
	return &fakeSession{simulators: f, sim: sim}, nil
}

func (f *fakeSimulators) finish() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.running != 0 {
		f.t.Errorf("%d simulators still run when the report is done with all of them", f.running)
	}
	f.done = true
}

// checkStopped fails the test if the report leaves a simulator running.
func (f *fakeSimulators) checkStopped() {
	f.t.Helper()
	if !f.done || f.running != 0 {
		f.t.Errorf("the report left %d simulators running, done = %v", f.running, f.done)
	}
}

type fakeSession struct {
	simulators *fakeSimulators
	sim        int
	screen     string
}

func (s *fakeSession) CapturePreview(ctx context.Context, req preview.CaptureRequest) error {
	f := s.simulators
	name := filepath.Base(req.SourceFile) + "#" + req.PreviewSelector
	f.mu.Lock()
	f.shown = append(f.shown, name)
	f.mu.Unlock()
	if f.show != nil {
		if err := f.show(ctx, s.sim, name); err != nil {
			return err
		}
	}
	s.screen = name
	return nil
}

func (s *fakeSession) Device() (udid, setPath string) { return "DEVICE", s.simulators.setPath }

func (s *fakeSession) Screenshot(ctx context.Context) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if s.simulators.picture != nil {
		return s.simulators.picture(s.screen)
	}
	return []byte(s.screen), nil
}

func (s *fakeSession) Close() {
	f := s.simulators
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running--
}

// swiftFile has as many previews as titles.
func swiftFile(name string, titles ...string) fileBlocks {
	fb := fileBlocks{file: "/src/" + name}
	for i, title := range titles {
		fb.previews = append(fb.previews, analysis.PreviewBlock{Title: title, StartLine: 10 * (i + 1)})
	}
	return fb
}

// document is what a reader finds in a Markdown report.
type document struct {
	captured []string // what the pictures show
	failed   map[string]string
}

func readDocument(t *testing.T, dir string) document {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, markdownReportFileName))
	if err != nil {
		t.Fatal(err)
	}
	doc := document{failed: map[string]string{}}
	for _, m := range regexp.MustCompile(`<img src="([^"]+)"`).FindAllStringSubmatch(string(data), -1) {
		picture, err := os.ReadFile(filepath.Join(dir, m[1]))
		if err != nil {
			t.Fatal(err)
		}
		doc.captured = append(doc.captured, string(picture))
	}
	for _, m := range regexp.MustCompile("(?m)^\\| `(.+)` \\| (\\d+) — .* \\| (.*) \\|$").FindAllStringSubmatch(string(data), -1) {
		doc.failed[m[1]+"#"+m[2]] = m[3]
	}
	return doc
}

// failedPreviews returns the names of the previews that failed, in order.
func (d document) failedPreviews() []string {
	var names []string
	for name := range d.failed {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func checkList(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

// eachVariant runs test with one simulator and with several.
func eachVariant(t *testing.T, test func(t *testing.T, concurrency int)) {
	for _, concurrency := range []int{1, 2} {
		t.Run(fmt.Sprintf("concurrency %d", concurrency), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { test(t, concurrency) })
		})
	}
}

func TestReport_WritesEveryPreview(t *testing.T) {
	blocks := []fileBlocks{swiftFile("A.swift", "", "Dark"), swiftFile("B.swift", "Hoge"), swiftFile("C.swift", "Fuga")}
	all := []string{"A.swift#0", "A.swift#1", "B.swift#0", "C.swift#0"}
	eachVariant(t, func(t *testing.T, concurrency int) {
		for _, format := range []string{"png", "md", "html", "json"} {
			dir := filepath.Join(t.TempDir(), "report")
			var opened []string
			sims := &fakeSimulators{t: t, opened: func(path string) { opened = append(opened, path) }}
			sims.show = func(_ context.Context, _ int, preview string) error {
				if preview == "A.swift#0" {
					time.Sleep(time.Minute) // the other files are ready first
				}
				return nil
			}
			opts := ReportOptions{Format: format, Output: dir, Concurrency: concurrency}
			if err := sims.write(t.Context(), opts, blocks); err != nil {
				t.Fatalf("%s: %v", format, err)
			}
			sims.checkStopped()

			var pictures, wantOpened []string
			switch format {
			case "png":
				for _, name := range []string{"A--preview-0", "A--preview-1", "B--preview-0", "C--preview-0"} {
					pictures = append(pictures, readFile(t, filepath.Join(dir, name+".png")))
				}
			case "md":
				pictures = readDocument(t, dir).captured
				wantOpened = []string{filepath.Join(dir, "axe_swiftui_preview_report.md")}
			case "html":
				html := readFile(t, filepath.Join(dir, "axe_swiftui_preview_report.html"))
				for _, m := range regexp.MustCompile(`<img [^>]*src="(axe_[^"]+)"`).FindAllStringSubmatch(html, -1) {
					pictures = append(pictures, readFile(t, filepath.Join(dir, m[1])))
				}
				wantOpened = []string{filepath.Join(dir, "axe_swiftui_preview_report.html")}
			case "json":
				var lines []string
				for _, entry := range readManifest(t, dir) {
					pictures = append(pictures, readFile(t, filepath.Join(dir, entry.Image)))
					lines = append(lines, fmt.Sprintf("%s:%d %s", entry.Source, entry.Line, entry.Title))
				}
				checkList(t, "manifest", lines, []string{"A.swift:10 ", "A.swift:20 Dark", "B.swift:10 Hoge", "C.swift:10 Fuga"})
			}
			checkList(t, format+" pictures", pictures, all)
			checkList(t, format+" reports opened", opened, wantOpened)
		}
	})
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func readManifest(t *testing.T, dir string) []manifestEntry {
	t.Helper()
	var entries []manifestEntry
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(dir, "previews.json"))), &entries); err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestReport_NumberOfSimulators(t *testing.T) {
	for _, tt := range []struct{ files, concurrency, want int }{
		{files: 1, concurrency: 0, want: 1},
		{files: 2, concurrency: 0, want: 2},
		{files: 9, concurrency: 0, want: 4},
		{files: 9, concurrency: 1, want: 1},
		{files: 9, concurrency: 6, want: 6},
		{files: 3, concurrency: 6, want: 3},
	} {
		t.Run(fmt.Sprintf("%d files, -j %d", tt.files, tt.concurrency), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var blocks []fileBlocks
				for i := range tt.files {
					blocks = append(blocks, swiftFile(fmt.Sprintf("%d.swift", i), ""))
				}
				busy, most := 0, 0
				sims := &fakeSimulators{t: t}
				sims.show = func(context.Context, int, string) error {
					sims.mu.Lock()
					busy++
					most = max(most, busy)
					sims.mu.Unlock()
					time.Sleep(time.Second)
					sims.mu.Lock()
					busy--
					sims.mu.Unlock()
					return nil
				}
				opts := ReportOptions{Format: "json", Output: t.TempDir(), Concurrency: tt.concurrency}
				if err := sims.write(t.Context(), opts, blocks); err != nil {
					t.Fatal(err)
				}
				if sims.planned != tt.want || sims.started != tt.want || most != tt.want {
					t.Errorf("prepared %d, started %d and used %d simulators at once, want %d", sims.planned, sims.started, most, tt.want)
				}
			})
		})
	}
}

func TestReport_SingleSimulatorIsTheGivenDevice(t *testing.T) {
	t.Parallel()
	sims := &fakeSimulators{t: t}
	opts := ReportOptions{Format: "json", Output: t.TempDir(), Device: "MY-DEVICE", Concurrency: 1}
	if err := sims.write(t.Context(), opts, []fileBlocks{swiftFile("A.swift", ""), swiftFile("B.swift", "")}); err != nil {
		t.Fatal(err)
	}
	if sims.device != "MY-DEVICE" {
		t.Errorf("the report uses the device %q", sims.device)
	}
}

// failing returns a fakeSimulators.show that fails for the preview the first times.
func failing(name string, times int, err error) func(context.Context, int, string) error {
	return func(_ context.Context, _ int, preview string) error {
		if preview == name && times > 0 {
			times--
			return err
		}
		return nil
	}
}

func count(list []string, name string) int {
	return len(list) - len(slices.DeleteFunc(slices.Clone(list), func(s string) bool { return s == name }))
}

var errCrash = errors.New("no response from loader")

func TestReport_TriesAgain(t *testing.T) {
	eachVariant(t, func(t *testing.T, concurrency int) {
		blocks := []fileBlocks{swiftFile("A.swift", ""), swiftFile("B.swift", "")}
		for _, format := range []string{"png", "md"} {
			dir := t.TempDir()
			sims := &fakeSimulators{t: t, show: failing("A.swift#0", 2, errCrash)}
			opts := ReportOptions{Format: format, Output: dir, Concurrency: concurrency}
			if err := sims.write(t.Context(), opts, blocks); err != nil {
				t.Errorf("%s: %v", format, err)
			}
			if format == "md" {
				checkList(t, "captured", readDocument(t, dir).captured, []string{"A.swift#0", "B.swift#0"})
			}
		}
	})
}

func TestReport_GoesOnAfterFailure(t *testing.T) {
	for name, tt := range map[string]struct {
		err      error
		attempts int
	}{
		"crash":                        {errCrash, 3},
		"preview that cannot be shown": {fmt.Errorf("capture: %w", &codegen.PreviewError{Message: "not available"}), 1},
	} {
		t.Run(name, func(t *testing.T) {
			eachVariant(t, func(t *testing.T, concurrency int) {
				dir := t.TempDir()
				sims := &fakeSimulators{t: t, show: failing("A.swift#1", 99, tt.err)}
				blocks := []fileBlocks{swiftFile("A.swift", "", "", ""), swiftFile("B.swift", "")}
				opts := ReportOptions{Format: "md", Output: dir, Concurrency: concurrency}
				if err := sims.write(t.Context(), opts, blocks); err == nil || strings.Contains(err.Error(), "%!") {
					t.Errorf("the report ends with %v", err)
				}
				doc := readDocument(t, dir)
				checkList(t, "captured", doc.captured, []string{"A.swift#0", "A.swift#2", "B.swift#0"})
				checkList(t, "failed", doc.failedPreviews(), []string{"A.swift#1"})
				if !strings.Contains(doc.failed["A.swift#1"], tt.err.Error()) {
					t.Errorf("the report explains the failure with %q", doc.failed["A.swift#1"])
				}
				if n := count(sims.shown, "A.swift#1"); n != tt.attempts {
					t.Errorf("tried %d times, want %d", n, tt.attempts)
				}
				sims.checkStopped()
			})
		})
	}
}

func TestReport_PNGStopsAtFirstFailure(t *testing.T) {
	eachVariant(t, func(t *testing.T, concurrency int) {
		sims := &fakeSimulators{t: t}
		sims.show = func(ctx context.Context, _ int, preview string) error {
			if preview == "B.swift#0" {
				return &codegen.PreviewError{Message: "not available"}
			}
			select {
			case <-time.After(time.Second):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		blocks := []fileBlocks{swiftFile("A.swift", "", "", ""), swiftFile("B.swift", ""), swiftFile("C.swift", ""), swiftFile("D.swift", "")}
		opts := ReportOptions{Format: "png", Output: t.TempDir(), Concurrency: concurrency}
		err := sims.write(t.Context(), opts, blocks)
		var previewErr *codegen.PreviewError
		if !errors.As(err, &previewErr) || !strings.Contains(err.Error(), "B.swift preview 0") {
			t.Errorf("error = %v, want that of B.swift preview 0", err)
		}
		if slices.Contains(sims.shown, "C.swift#0") || slices.Contains(sims.shown, "D.swift#0") {
			t.Errorf("the report goes on after the failure: %q", sims.shown)
		}
		sims.checkStopped()
	})
}

func TestReport_PNGKeepsWhatItCaptured(t *testing.T) {
	eachVariant(t, func(t *testing.T, concurrency int) {
		dir := t.TempDir()
		sims := &fakeSimulators{t: t}
		sims.show = func(_ context.Context, _ int, preview string) error {
			if preview == "A.swift#1" {
				if got, err := os.ReadFile(filepath.Join(dir, "A--preview-0.png")); err != nil || string(got) != "A.swift#0" {
					t.Errorf("the first picture shows %q, %v", got, err)
				}
				return &codegen.PreviewError{Message: "not available"}
			}
			return nil
		}
		opts := ReportOptions{Format: "png", Output: dir, Concurrency: concurrency}
		if err := sims.write(t.Context(), opts, []fileBlocks{swiftFile("A.swift", "", ""), swiftFile("B.swift", "")}); err == nil {
			t.Error("the report hides the failure from its caller")
		}
	})
}

func TestReport_PNGNamesThePreviewThatFailed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		sims := &fakeSimulators{t: t}
		sims.show = func(_ context.Context, _ int, preview string) error {
			if preview == "A.swift#0" {
				return errCrash // and the report tries it again, or would do so
			}
			time.Sleep(100 * time.Millisecond)
			return &codegen.PreviewError{Message: "not available"}
		}
		opts := ReportOptions{Format: "png", Output: t.TempDir()}
		err := sims.write(t.Context(), opts, []fileBlocks{swiftFile("A.swift", ""), swiftFile("B.swift", "")})
		if err == nil || !strings.Contains(err.Error(), "B.swift") || strings.Contains(err.Error(), "A.swift") {
			t.Errorf("error = %v, want that of B.swift", err)
		}
	})
}

func TestReport_WithoutSimulator(t *testing.T) {
	broken := errors.New("cannot boot")
	for name, breakThem := range map[string]func(*fakeSimulators){
		"preparation fails": func(f *fakeSimulators) { f.prepare = func() error { return broken } },
		"start fails":       func(f *fakeSimulators) { f.start = func(context.Context, int) error { return broken } },
	} {
		t.Run(name, func(t *testing.T) {
			eachVariant(t, func(t *testing.T, concurrency int) {
				for _, format := range []string{"png", "json", "md"} {
					dir := t.TempDir()
					sims := &fakeSimulators{t: t}
					breakThem(sims)
					blocks := []fileBlocks{swiftFile("A.swift", "", ""), swiftFile("B.swift", "")}
					opts := ReportOptions{Format: format, Output: dir, Concurrency: concurrency}
					if err := sims.write(t.Context(), opts, blocks); !errors.Is(err, broken) {
						t.Errorf("%s: error = %v, want the reason", format, err)
					}
					if format == "md" {
						checkList(t, "failed", readDocument(t, dir).failedPreviews(), []string{"A.swift#0", "A.swift#1", "B.swift#0"})
					}
				}
			})
		})
	}
}

func TestReport_OneSimulatorDoesNotStart(t *testing.T) {
	for _, format := range []string{"png", "md"} {
		t.Run(format, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dir := t.TempDir()
				sims := &fakeSimulators{t: t}
				sims.start = func(_ context.Context, sim int) error {
					if sim == 1 {
						return errors.New("cannot boot")
					}
					time.Sleep(time.Minute)
					return nil
				}
				blocks := []fileBlocks{swiftFile("A.swift", ""), swiftFile("B.swift", ""), swiftFile("C.swift", "")}
				opts := ReportOptions{Format: format, Output: dir}
				if err := sims.write(t.Context(), opts, blocks); err != nil {
					t.Errorf("the other simulators could have captured everything: %v", err)
				}
				sims.checkStopped()
			})
		})
	}
}

// hang is what a step on a simulator returns that has stopped answering, after its limit.
func hang() error {
	time.Sleep(10 * time.Minute)
	return fmt.Errorf("launch: %w within 10m0s: %w", simruntime.ErrNoAnswer, context.DeadlineExceeded)
}

// Each further step on a simulator that hangs would take another ten minutes.
func TestReport_EverySimulatorHangs(t *testing.T) {
	for name, start := range map[string]func(context.Context, int) error{
		"all start": nil,
		"only one starts": func(_ context.Context, sim int) error {
			if sim == 2 {
				return errors.New("cannot boot")
			}
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			eachVariant(t, func(t *testing.T, concurrency int) {
				for _, format := range []string{"png", "json", "md"} {
					dir := t.TempDir()
					sims := &fakeSimulators{t: t, start: start}
					sims.show = func(context.Context, int, string) error { return hang() }
					blocks := []fileBlocks{swiftFile("A.swift", "", ""), swiftFile("B.swift", "", ""), swiftFile("C.swift", "")}
					opts := ReportOptions{Format: format, Output: dir, Concurrency: concurrency}
					began := time.Now()
					if err := sims.write(t.Context(), opts, blocks); err == nil || strings.Contains(err.Error(), "%!") {
						t.Errorf("%s: the report ends with %v", format, err)
					}
					if took := time.Since(began); took != 10*time.Minute {
						t.Errorf("%s: the report takes %v, want the 10m of a single step", format, took)
					}
					sims.checkStopped()
					if format != "md" {
						continue
					}
					doc := readDocument(t, dir)
					checkList(t, "failed", doc.failedPreviews(), []string{"A.swift#0", "A.swift#1", "B.swift#0", "B.swift#1", "C.swift#0"})
					for preview, reason := range doc.failed {
						if !strings.Contains(reason, "no answer within 10m0s") && !strings.Contains(reason, "cannot boot") {
							t.Errorf("%s failed because of %q", preview, reason)
						}
					}
				}
			})
		})
	}
}

func TestReport_OneSimulatorHangs(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		sims := &fakeSimulators{t: t}
		sims.show = func(_ context.Context, _ int, preview string) error {
			if preview == "A.swift#1" {
				return hang()
			}
			return nil
		}
		blocks := []fileBlocks{swiftFile("A.swift", "", "", ""), swiftFile("B.swift", ""), swiftFile("C.swift", ""), swiftFile("D.swift", "")}
		began := time.Now()
		if err := sims.write(t.Context(), ReportOptions{Format: "md", Output: dir, Concurrency: 2}, blocks); err == nil {
			t.Error("the report hides the failures from its caller")
		}
		if took := time.Since(began); took != 10*time.Minute {
			t.Errorf("the report takes %v, want the 10m of a single step", took)
		}
		doc := readDocument(t, dir)
		checkList(t, "captured", doc.captured, []string{"A.swift#0", "B.swift#0", "C.swift#0", "D.swift#0"})
		checkList(t, "failed", doc.failedPreviews(), []string{"A.swift#1", "A.swift#2"})
		for preview, reason := range doc.failed {
			if !strings.Contains(reason, "no answer within 10m0s") {
				t.Errorf("%s failed because of %q", preview, reason)
			}
		}
		sims.checkStopped()
	})
}

// Not parallel: it reads the log. The interrupted steps of the other simulators fail with the error
// that stopped the report, which does not mean that they hang too.
func TestReport_PNGBlamesOnlyTheSimulatorThatHangs(t *testing.T) {
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(previous)
	synctest.Test(t, func(t *testing.T) {
		sims := &fakeSimulators{t: t}
		sims.show = func(ctx context.Context, _ int, preview string) error {
			if preview == "A.swift#0" {
				return hang()
			}
			<-ctx.Done()
			return fmt.Errorf("launch: %w", context.Cause(ctx))
		}
		blocks := []fileBlocks{swiftFile("A.swift", ""), swiftFile("B.swift", ""), swiftFile("C.swift", "")}
		err := sims.write(t.Context(), ReportOptions{Format: "png", Output: t.TempDir()}, blocks)
		if !errors.Is(err, simruntime.ErrNoAnswer) || !strings.Contains(err.Error(), "A.swift preview 0") {
			t.Errorf("error = %v, want that of A.swift preview 0", err)
		}
	})
	if n := strings.Count(log.String(), "a simulator does not answer"); n != 1 {
		t.Errorf("the log blames %d simulators, want 1:\n%s", n, &log)
	}
}

// A simulator that dies during the report fails every preview at once, so it takes the files away
// from the others, which need the time of --wait for each preview. Right would be that only the
// preview it was busy with is at risk: another simulator captures the rest, or the worker starts a
// new one. What to do needs a decision, because a preview that always crashes looks the same.
// Turn this test around when it is fixed.
func TestKnownBug_DeadSimulatorFailsTheFilesThatAreLeft(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		sims := &fakeSimulators{t: t}
		sims.show = func(_ context.Context, sim int, _ string) error {
			if sim == 1 {
				return errCrash
			}
			return nil
		}
		var blocks []fileBlocks
		for _, name := range []string{"A.swift", "B.swift", "C.swift", "D.swift"} {
			blocks = append(blocks, swiftFile(name, ""))
		}
		opts := ReportOptions{Format: "md", Output: dir, Concurrency: 2, RenderDelay: 10 * time.Second}
		if err := sims.write(t.Context(), opts, blocks); err == nil {
			t.Error("the report hides the failures from its caller")
		}
		if doc := readDocument(t, dir); len(doc.captured) != 1 || len(doc.failed) != 3 {
			t.Errorf("captured %q, failed %q: if the other simulator takes over now, turn this test around", doc.captured, doc.failedPreviews())
		}
	})
}

func TestReport_Interrupted(t *testing.T) {
	blocks := []fileBlocks{swiftFile("A.swift", "", "", ""), swiftFile("B.swift", "", ""), swiftFile("C.swift", "")}
	wait := func(ctx context.Context) error {
		<-ctx.Done()
		return fmt.Errorf("compile thunk: %w", ctx.Err())
	}
	for name, newShow := range map[string]func() func(context.Context, int, string) error{
		"while it captures": func() func(context.Context, int, string) error {
			return func(ctx context.Context, _ int, preview string) error {
				if preview == "A.swift#0" {
					return nil
				}
				return wait(ctx)
			}
		},
		"before it tries again": func() func(context.Context, int, string) error { return failing("A.swift#1", 1, errCrash) },
	} {
		t.Run(name, func(t *testing.T) {
			eachVariant(t, func(t *testing.T, concurrency int) {
				dir := t.TempDir()
				ctx, interrupt := context.WithCancel(t.Context())
				sims := &fakeSimulators{t: t, show: newShow()}
				time.AfterFunc(100*time.Millisecond, interrupt)
				opts := ReportOptions{Format: "md", Output: dir, Concurrency: concurrency, RenderDelay: 10 * time.Millisecond}
				if err := sims.write(ctx, opts, blocks); err == nil {
					t.Error("an interrupted report passes for a complete one")
				}
				sims.checkStopped()
				doc := readDocument(t, dir)
				if n := len(doc.captured) + len(doc.failed); n != 6 {
					t.Errorf("the report says what happened to %d of 6 previews: %+v", n, doc)
				}
				for preview, reason := range doc.failed {
					if reason == "" || strings.Contains(reason, "%!") {
						t.Errorf("%s failed because of %q", preview, reason)
					}
				}
			})
		})
	}
}

// Not parallel: the signal reaches every report of the process.
func TestReport_CtrlC(t *testing.T) {
	file := filepath.Join(t.TempDir(), "A.swift")
	if err := os.WriteFile(file, []byte("import SwiftUI\n#Preview { Text(\"1\") }\n#Preview { Text(\"2\") }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sims := &fakeSimulators{t: t}
	sims.show = func(ctx context.Context, _ int, _ string) error {
		if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
			t.Error(err)
		}
		<-ctx.Done()
		return ctx.Err()
	}
	err := run(ReportOptions{Format: "png", Output: filepath.Join(t.TempDir(), "out"), Files: []string{file}}, sims.outside())
	if err == nil {
		t.Error("an interrupted report passes for a complete one")
	}
	checkList(t, "shown", sims.shown, []string{"A.swift#0"})
	sims.checkStopped()
}

func TestReport_RenderDelay(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var ready, taken time.Time
		sims := &fakeSimulators{t: t}
		sims.show = func(context.Context, int, string) error { ready = time.Now(); return nil }
		sims.picture = func(string) ([]byte, error) { taken = time.Now(); return []byte("x"), nil }
		opts := ReportOptions{Format: "json", Output: t.TempDir(), RenderDelay: 10 * time.Second}
		if err := sims.write(t.Context(), opts, []fileBlocks{swiftFile("A.swift", "")}); err != nil {
			t.Fatal(err)
		}
		if delay := taken.Sub(ready); delay != 10*time.Second {
			t.Errorf("the picture is taken %v after the preview is ready, want 10s", delay)
		}
	})
}

func TestReport_NoPicture(t *testing.T) {
	t.Parallel()
	for name, picture := range map[string]func() ([]byte, error){
		"empty": func() ([]byte, error) { return nil, nil },
		"error": func() ([]byte, error) { return nil, errCrash },
	} {
		synctest.Test(t, func(t *testing.T) {
			sims := &fakeSimulators{t: t, picture: func(string) ([]byte, error) { return picture() }}
			opts := ReportOptions{Format: "png", Output: filepath.Join(t.TempDir(), "a.png")}
			err := sims.write(t.Context(), opts, []fileBlocks{swiftFile("A.swift", "")})
			if err == nil {
				t.Errorf("%s: the report passes off an empty file as a picture", name)
			}
			if name == "error" && !errors.Is(err, errCrash) {
				t.Errorf("error = %v, want the reason", err)
			}
		})
	}
}

// A JSON report compares pictures, so the clock of the simulator must not change them. axe leaves
// the clock of a device alone that it does not manage.
func TestReport_FreezesClock(t *testing.T) {
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	writeFile(t, filepath.Join(bin, "xcrun"), "#!/bin/sh\necho \"$@\" >> '"+calls+"'\n")
	if err := os.Chmod(filepath.Join(bin, "xcrun"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	for name, tt := range map[string]struct {
		format, setPath, want string
	}{
		"json":         {"json", "/devices", "simctl --set /devices status_bar DEVICE override --time 9:41\npicture\nsimctl --set /devices status_bar DEVICE clear\n"},
		"other format": {"md", "/devices", "picture\n"},
		"other device": {"json", "", "picture\n"},
	} {
		writeFile(t, calls, "")
		sims := &fakeSimulators{t: t, setPath: tt.setPath}
		sims.picture = func(string) ([]byte, error) {
			writeFile(t, calls, readFile(t, calls)+"picture\n")
			return []byte("x"), nil
		}
		if err := sims.write(t.Context(), ReportOptions{Format: tt.format, Output: t.TempDir()}, []fileBlocks{swiftFile("A.swift", "")}); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, calls); got != tt.want {
			t.Errorf("%s: calls =\n%s, want\n%s", name, got, tt.want)
		}
	}
}

// Not parallel: it replaces xcrun and the limit.
func TestReport_DoesNotWaitLongForTheClock(t *testing.T) {
	bin := t.TempDir()
	writeFile(t, filepath.Join(bin, "xcrun"), "#!/bin/sh\nexec sleep 20\n")
	if err := os.Chmod(filepath.Join(bin, "xcrun"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	previous := freezeClockTimeout
	freezeClockTimeout = 100 * time.Millisecond
	defer func() { freezeClockTimeout = previous }()

	dir := t.TempDir()
	sims := &fakeSimulators{t: t, setPath: "/devices"}
	began := time.Now()
	if err := sims.write(t.Context(), ReportOptions{Format: "json", Output: dir}, []fileBlocks{swiftFile("A.swift", "")}); err != nil {
		t.Error(err)
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("the report waits %v for a simulator that does not set its clock", took)
	}
	if n := len(readManifest(t, dir)); n != 1 {
		t.Errorf("the report has %d previews, want 1", n)
	}
}
