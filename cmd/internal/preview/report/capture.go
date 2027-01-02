package report

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/preview"
	"github.com/k-kohey/axe/internal/preview/codegen"
	"github.com/k-kohey/axe/internal/simruntime"
)

type reportCapture struct {
	file      string
	index     int
	title     string
	startLine int
	png       []byte
	imageRef  string
}

// captureFailure is a preview without a picture.
type captureFailure struct {
	file      string
	index     int
	title     string
	startLine int
	err       error
}

// captureResult has every preview of the report, in the order of its files.
type captureResult struct {
	captures []reportCapture
	failures []captureFailure
	stopped  error // why the report did not go on, or nil
}

// outcome of a preview.
type outcome struct {
	png []byte
	err error
}

// notCaptured is the outcome of a preview that was not tried.
func notCaptured(reason error) outcome {
	return outcome{err: fmt.Errorf("not captured: %w", reason)}
}

const (
	defaultMaxConcurrency = 4
	captureMaxAttempts    = 3
)

// freezeClockTimeout limits how long the report waits for a fixed time in the status bar. It goes on
// without it, because only the next step decides whether the simulator hangs. Tests shorten it.
var freezeClockTimeout = time.Minute

// effectiveConcurrency returns the number of simulators for a report.
func effectiveConcurrency(totalFiles, requested int) int {
	if requested <= 0 {
		requested = defaultMaxConcurrency
	}
	return min(totalFiles, requested)
}

// capture takes the pictures of all previews. Each simulator captures one file after the other.
// The report stops if visit, which gets every preview that was tried, returns an error. Several
// simulators call it at once.
//
// A simulator that has stopped answering gets no more previews, because each of them could take as
// long as the limit of a step again. The others capture the remaining files. It is not restarted:
// that could end in the same way after another long wait, and the report is correct without it,
// because it has the reason for every preview that is missing.
func (r report) capture(ctx context.Context, visit func(file string, index int, o outcome) error) captureResult {
	n := effectiveConcurrency(len(r.blocks), r.opts.Concurrency)
	if n > 1 && r.opts.Device != "" {
		// --device itself asks for a single one.
		slog.Warn("DEVICE in .axerc is not used, because the report runs on several simulators. Pass --device or --concurrency 1 to use it")
	}
	slog.Info("preview report capture begin", "files", len(r.blocks), "simulators", n)

	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	outcomes := make([][]outcome, len(r.blocks)) // by file; a worker only writes those of its own files

	open, done, err := r.out.simulators(ctx, r.opts, r.preparer, n)
	if err != nil {
		return r.result(outcomes, err)
	}
	defer done()

	files := make(chan int, len(r.blocks))
	for i := range r.blocks {
		files <- i
	}
	close(files)

	lost := make([]error, n) // why a worker has no simulator, or none that works
	var workers sync.WaitGroup
	for worker := range n {
		workers.Go(func() {
			sess, err := open(ctx)
			if err != nil {
				lost[worker] = err
				if ctx.Err() == nil {
					slog.Warn("a simulator did not start", "worker", worker, "err", err)
				}
				return
			}
			defer sess.Close()

			prefix := ""
			if n > 1 {
				prefix = fmt.Sprintf("[worker %d] ", worker)
			}
			for i := range files {
				file, previews := r.blocks[i].file, r.blocks[i].previews
				for index := range previews {
					if ctx.Err() != nil {
						return
					}
					png, err := captureWithRetries(ctx, sess, prefix, file, index, r.opts)
					// Once ctx has ended, the error can be that of the worker that stopped the report.
					hangs := ctx.Err() == nil && errors.Is(err, simruntime.ErrNoAnswer)
					o := outcome{png, err}
					outcomes[i] = append(outcomes[i], o)
					if err := visit(file, index, o); err != nil {
						stop(err)
					}
					if hangs {
						lost[worker] = err
						rest := previews[index+1:]
						for range rest {
							outcomes[i] = append(outcomes[i], notCaptured(err))
						}
						slog.Warn("a simulator does not answer and gets no more previews", "worker", worker, "file", filepath.Base(file), "skipped", len(rest))
						return
					}
				}
			}
		})
	}
	workers.Wait()

	if !slices.Contains(lost, nil) {
		stop(lost[0])
	}
	return r.result(outcomes, context.Cause(ctx))
}

// result sorts the outcomes. Previews without one were not captured because of stopped.
func (r report) result(outcomes [][]outcome, stopped error) captureResult {
	result := captureResult{stopped: stopped}
	for i, fb := range r.blocks {
		for index, pb := range fb.previews {
			o := notCaptured(stopped)
			if index < len(outcomes[i]) {
				o = outcomes[i][index]
			}
			if o.err != nil {
				result.failures = append(result.failures, captureFailure{file: fb.file, index: index, title: pb.Title, startLine: pb.StartLine, err: o.err})
			} else {
				result.captures = append(result.captures, reportCapture{file: fb.file, index: index, title: pb.Title, startLine: pb.StartLine, png: o.png})
			}
		}
	}
	slog.Info("preview report capture done", "captures", len(result.captures), "failures", len(result.failures))
	return result
}

// captureWithRetries captures a preview, and tries again if that can help. Its output starts with prefix.
func captureWithRetries(ctx context.Context, sess session, prefix, file string, index int, opts ReportOptions) ([]byte, error) {
	name := fmt.Sprintf("%s (preview %d)", filepath.Base(file), index)
	for attempt := 1; ; attempt++ {
		fmt.Fprintf(os.Stderr, "%sCapturing %s\n", prefix, name)
		png, err := captureWithSession(ctx, sess, file, index, opts)
		if err == nil {
			return png, nil
		}
		slog.Warn("preview capture failed", "preview", name, "attempt", attempt, "maxAttempts", captureMaxAttempts, "err", err)
		if attempt == captureMaxAttempts || isPermanent(err) || sleepWithContext(ctx, time.Duration(attempt)*500*time.Millisecond) != nil {
			fmt.Fprintf(os.Stderr, "%s  Failed after %d attempt(s): %s: %v\n", prefix, attempt, name, err)
			return nil, err
		}
	}
}

// isPermanent reports whether capturing the preview again on the same simulator cannot help.
func isPermanent(err error) bool {
	var previewErr *codegen.PreviewError
	return errors.As(err, &previewErr) || errors.Is(err, simruntime.ErrNoAnswer)
}

// sleepWithContext blocks for at most d, returning early if ctx is cancelled.
func sleepWithContext(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// captureWithSession captures a single preview within an existing session
// and returns the PNG data.
func captureWithSession(ctx context.Context, sess session,
	file string, previewIndex int, opts ReportOptions) ([]byte, error) {
	err := sess.CapturePreview(ctx, preview.CaptureRequest{
		SourceFile:      file,
		PreviewSelector: strconv.Itoa(previewIndex),
	})
	if err != nil {
		return nil, err
	}
	png, err := takePicture(ctx, sess, opts)
	if err != nil {
		return nil, fmt.Errorf("on-ready: %w", err)
	}
	if len(png) == 0 {
		return nil, fmt.Errorf("screenshot data was empty")
	}
	return png, nil
}

// takePicture returns the picture of the preview on the screen once it had opts.RenderDelay to render.
func takePicture(ctx context.Context, sess session, opts ReportOptions) ([]byte, error) {
	// Keep the status clock from producing spurious visual changes on managed devices.
	if device, setPath := sess.Device(); opts.Format == reportFormatJSON && setPath != "" {
		status := func(ctx context.Context, action ...string) error {
			args := append([]string{"--set", setPath, "status_bar", device}, action...)
			if _, err := platform.RunSimctl(ctx, nil, args...); err != nil {
				return errors.Join(err, ctx.Err()) // the first only says that the process was killed
			}
			return nil
		}
		freeze, cancel := context.WithTimeout(ctx, freezeClockTimeout)
		err := status(freeze, "override", "--time", "9:41")
		cancel()
		if err == nil {
			defer func() {
				cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := status(cleanup, "clear"); err != nil {
					slog.Warn("Cannot clear simulator clock", "err", err)
				}
			}()
		} else {
			slog.Warn("Cannot freeze simulator clock", "err", err)
		}
	}
	if err := sleepWithContext(ctx, opts.RenderDelay); err != nil {
		return nil, err
	}
	return sess.Screenshot(ctx)
}
