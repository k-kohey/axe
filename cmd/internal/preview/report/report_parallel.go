package report

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/k-kohey/axe/internal/preview/build"
)

// errBox wraps an error so that atomic.Pointer stores a uniform concrete type,
// avoiding the panic that atomic.Value triggers when CompareAndSwap receives
// different concrete error types from concurrent workers.
type errBox struct{ err error }

// sleepWithContext blocks for at most d, returning early if ctx is cancelled.
func sleepWithContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

const defaultMaxConcurrency = 4

// effectiveConcurrency returns the worker count for parallel capture.
func effectiveConcurrency(totalFiles, requested int) int {
	limit := defaultMaxConcurrency
	if requested > 0 {
		limit = requested
	}
	if totalFiles < limit {
		return totalFiles
	}
	return limit
}

// allFailures builds a captureResult where every preview in every file is failed.
func allFailures(blocks []fileBlocks, err error) captureResult {
	result := captureResult{stopped: err}
	for _, fb := range blocks {
		for i, pb := range fb.previews {
			result.failures = append(result.failures, captureFailure{
				file:      fb.file,
				index:     i,
				title:     pb.Title,
				startLine: pb.StartLine,
				err:       err,
			})
		}
	}
	return result
}

// runParallelCapture orchestrates multi-simulator capture.
// It gives each picture to save, if there is one, and then stops at the first failure.
func runParallelCapture(ctx context.Context, opts ReportOptions, blocks []fileBlocks,
	preparer *build.Preparer, out outside, save func(file string, index int, png []byte) error) captureResult {
	failFast := save != nil

	conc := effectiveConcurrency(len(blocks), opts.Concurrency)
	slog.Info("parallel capture", "concurrency", conc, "files", len(blocks))
	open, done, err := out.simulators(ctx, opts, preparer, conc)
	if err != nil {
		return allFailures(blocks, err)
	}
	defer done()

	files := make(chan int, len(blocks))
	for i := range blocks {
		files <- i
	}
	close(files)

	// Each worker writes the results of its own files only.
	type outcome struct {
		capture *reportCapture
		failure *captureFailure
	}
	results := make([][]outcome, len(blocks))
	for i, fb := range blocks {
		results[i] = make([]outcome, len(fb.previews))
	}

	var wg sync.WaitGroup
	var firstErr atomic.Pointer[errBox] // for failFast
	var startErr atomic.Pointer[errBox]

	for workerIdx := range conc {
		wg.Go(func() {
			sess, sessErr := open(ctx)
			if sessErr != nil {
				slog.Warn("a simulator did not start, the others take its files", "worker", workerIdx, "err", sessErr)
				startErr.CompareAndSwap(nil, &errBox{err: sessErr})
				return
			}
			defer sess.Close()

			prefix := fmt.Sprintf("[worker %d] ", workerIdx)
			for fileIdx := range files {
				fb := blocks[fileIdx]
				for i, pb := range fb.previews {
					if ctx.Err() != nil || (failFast && firstErr.Load() != nil) {
						return
					}
					png, err := captureWithRetries(ctx, sess, prefix, fb.file, i, opts)
					if err == nil && save != nil {
						err = save(fb.file, i, png)
					}
					if err != nil {
						results[fileIdx][i].failure = &captureFailure{
							file:      fb.file,
							index:     i,
							title:     pb.Title,
							startLine: pb.StartLine,
							err:       err,
						}
						firstErr.CompareAndSwap(nil, &errBox{err: fmt.Errorf("capturing %s preview %d: %w", filepath.Base(fb.file), i, err)})
						continue
					}
					results[fileIdx][i].capture = &reportCapture{
						file:      fb.file,
						index:     i,
						title:     pb.Title,
						startLine: pb.StartLine,
						png:       png,
					}
				}
			}
		})
	}
	wg.Wait()

	// Flatten results in file-order, preview-order.
	//    Workers leave jobs unprocessed after Ctrl-C and, in failFast mode, after a failure.
	//    Fill any zero-value outcomes as failures so callers see complete results.
	//    If no simulator starts, they leave all of them.
	stopErr := context.Cause(ctx)
	if b := startErr.Load(); b != nil && stopErr == nil {
		stopErr = b.err
	}
	if failFast {
		if b := firstErr.Load(); b != nil {
			stopErr = b.err
		}
	}

	merged := captureResult{stopped: stopErr}
	for fileIdx, fileResults := range results {
		for prevIdx, o := range fileResults {
			switch {
			case o.capture != nil:
				merged.captures = append(merged.captures, *o.capture)
			case o.failure != nil:
				merged.failures = append(merged.failures, *o.failure)
			default:
				pb := blocks[fileIdx].previews[prevIdx]
				merged.failures = append(merged.failures, captureFailure{
					file:      blocks[fileIdx].file,
					index:     prevIdx,
					title:     pb.Title,
					startLine: pb.StartLine,
					err:       fmt.Errorf("not captured: %w", stopErr),
				})
			}
		}
	}
	return merged
}

// runReportPNGParallel is the parallel variant of runReportPNG.
func runReportPNGParallel(ctx context.Context, opts ReportOptions, blocks []fileBlocks, preparer *build.Preparer, out outside) error {
	outputIsDir, err := resolveOutputMode(opts.Output, blocks)
	if err != nil {
		return err
	}
	if outputIsDir {
		if err := os.MkdirAll(opts.Output, 0o755); err != nil {
			return fmt.Errorf("creating output directory: %w", err)
		}
		if err := checkOutputCollisions(opts.Output, blocks); err != nil {
			return err
		}
	} else {
		parentDir := filepath.Dir(opts.Output)
		if err := os.MkdirAll(parentDir, 0o755); err != nil {
			return fmt.Errorf("creating output parent directory: %w", err)
		}
	}

	result := runParallelCapture(ctx, opts, blocks, preparer, out, func(file string, index int, png []byte) error {
		return os.WriteFile(computeOutputPath(opts.Output, file, index, outputIsDir), png, 0o644)
	})
	if len(result.failures) > 0 {
		return result.stopped
	}
	return nil
}

// runReportDocumentParallel is the parallel variant of runReportDocument.
func runReportDocumentParallel(
	ctx context.Context,
	opts ReportOptions,
	blocks []fileBlocks,
	reportFileName string,
	render func([]reportCapture, []captureFailure, string, string) (string, error),
	preparer *build.Preparer,
	out outside,
) error {
	reportPath, assetsDir, err := prepareReportOutputPaths(opts.Output, reportFileName)
	if err != nil {
		return err
	}

	slog.Info("parallel report capture begin", "format", reportFileName, "fileCount", len(blocks))

	result := runParallelCapture(ctx, opts, blocks, preparer, out, nil)

	slog.Info("parallel report capture done",
		"captureCount", len(result.captures), "failureCount", len(result.failures))

	var capturesWithRefs []reportCapture
	if len(result.captures) > 0 {
		capturesWithRefs, err = writeReportAssets(assetsDir, filepath.Dir(reportPath), result.captures)
		if err != nil {
			return err
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		slog.Warn("failed to get working directory", "err", err)
	}
	version := resolveVersion()
	content, err := render(capturesWithRefs, result.failures, cwd, version)
	if err != nil {
		return fmt.Errorf("rendering report: %w", err)
	}
	if err := os.WriteFile(reportPath, []byte(content), 0o644); err != nil {
		return err
	}
	slog.Info("parallel report written", "destination", reportPath, "bytes", len(content))

	if reportFileName != manifestFile {
		out.show(reportPath)
	}

	if len(result.failures) > 0 {
		return fmt.Errorf("%d of %d preview captures failed (report generated with partial results)",
			len(result.failures), len(result.captures)+len(result.failures))
	}
	return nil
}
