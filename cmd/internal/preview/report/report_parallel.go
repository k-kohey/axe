package report

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/preview"
	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/simruntime"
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

// setupReportRuntime creates a shared simulator runtime and resolves the default device spec.
func setupReportRuntime(reuse *platform.Reuse) (runtime simruntime.Manager, setPath, deviceType, runtimeID string, err error) {
	simctl := &platform.RealSimctlRunner{}
	deviceType, runtimeID, err = platform.FindDefaultDeviceSpec(simctl)
	if err != nil {
		return nil, "", "", "", fmt.Errorf("resolving device spec: %w", err)
	}
	setPath, err = platform.AxeDeviceSetPath()
	if err != nil {
		return nil, "", "", "", err
	}
	if mkErr := os.MkdirAll(setPath, 0o755); mkErr != nil {
		return nil, "", "", "", fmt.Errorf("creating device set directory: %w", mkErr)
	}
	runtime, err = simruntime.New(simruntime.WithDeviceSetPath(setPath), simruntime.WithReuse(reuse))
	if err != nil {
		return nil, "", "", "", err
	}
	return runtime, setPath, deviceType, runtimeID, nil
}

// allFailures builds a captureResult where every preview in every file is failed.
func allFailures(blocks []fileBlocks, err error) captureResult {
	var result captureResult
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
// It pre-warms the build cache and dispatches file-level jobs to worker goroutines.
func runParallelCapture(ctx context.Context, opts ReportOptions, blocks []fileBlocks,
	preparer *build.Preparer, failFast bool) captureResult {

	// 1. Runtime setup
	runtime, setPath, deviceType, runtimeID, err := setupReportRuntime(opts.Reuse)
	if err != nil {
		return allFailures(blocks, err)
	}
	defer runtime.Shutdown(context.Background())

	// 2. Build prewarm
	conc := effectiveConcurrency(len(blocks), opts.Concurrency)
	slog.Info("parallel capture", "concurrency", conc, "files", len(blocks))

	if _, err := preparer.Prepare(ctx); err != nil {
		return allFailures(blocks, err)
	}

	// 3. Queue creation + job submission
	queue := newCaptureQueue()
	for fileIdx, fb := range blocks {
		queue.Enqueue(&captureJob{
			fileIdx: fileIdx,
			fb:      fb,
		})
	}
	queue.Seal()

	// 4. Result storage (preserves file x preview ordering)
	type outcome struct {
		capture *reportCapture
		failure *captureFailure
	}
	results := make([][]outcome, len(blocks))
	for i, fb := range blocks {
		results[i] = make([]outcome, len(fb.previews))
	}
	var resultMu sync.Mutex

	// 5. Worker goroutines
	var wg sync.WaitGroup
	var firstErr atomic.Pointer[errBox] // for failFast

	for workerIdx := range conc {
		wg.Go(func() {
			// Create a PreviewSession per worker. Build is cached by Preparer,
			// so only Boot + Install + injected libraries run per worker.
			br, tc, ar, fc := preview.DefaultSessionRunners()
			sess, sessErr := preview.NewPreviewSession(ctx, preview.SessionConfig{
				PC:             opts.PC,
				DeviceType:     deviceType,
				Runtime:        runtimeID,
				DeviceSetPath:  setPath,
				Preparer:       preparer,
				ReuseBuild:     opts.ReuseBuild,
				NetworkRules:   opts.NetworkRules,
				StoredValues:   opts.StoredValues,
				BuildRunner:    br,
				Toolchain:      tc,
				AppRunner:      ar,
				Copier:         fc,
				RuntimeManager: runtime,
			})
			if sessErr != nil {
				slog.Error("worker session creation failed",
					"worker", workerIdx, "err", sessErr)
				// Drain the queue: mark all remaining jobs as failed.
				for {
					job := queue.Dequeue()
					if job == nil {
						break
					}
					resultMu.Lock()
					for i, pb := range job.fb.previews {
						results[job.fileIdx][i] = outcome{
							failure: &captureFailure{
								file:      job.fb.file,
								index:     i,
								title:     pb.Title,
								startLine: pb.StartLine,
								err:       sessErr,
							},
						}
					}
					resultMu.Unlock()
					queue.Finish()
					if failFast {
						firstErr.CompareAndSwap(nil, &errBox{err: sessErr})
					}
				}
				return
			}
			defer sess.Close()

			for {
				if ctx.Err() != nil {
					return
				}
				if failFast && firstErr.Load() != nil {
					return
				}

				job := queue.Dequeue()
				if job == nil {
					return // all work done
				}

				// Capture all previews in this file sequentially.
				var fileErr error
				for i, pb := range job.fb.previews {
					fmt.Fprintf(os.Stderr, "[worker %d] Capturing %s (preview %d)\n",
						workerIdx, filepath.Base(job.fb.file), i)
					png, err := captureWithSession(ctx, sess, job.fb.file, i, opts)
					if err != nil {
						fileErr = err
						break // retry the whole file
					}
					resultMu.Lock()
					results[job.fileIdx][i] = outcome{
						capture: &reportCapture{
							file:      job.fb.file,
							index:     i,
							title:     pb.Title,
							startLine: pb.StartLine,
							png:       append([]byte(nil), png...),
						},
					}
					resultMu.Unlock()
				}

				if fileErr != nil {
					if job.retryCount < captureMaxRetries-1 && !isPermanent(fileErr) {
						job.retryCount++
						slog.Warn("file capture failed, retrying",
							"file", filepath.Base(job.fb.file),
							"attempt", job.retryCount, "err", fileErr)
						// Clear partial results before retry.
						resultMu.Lock()
						for i := range results[job.fileIdx] {
							results[job.fileIdx][i] = outcome{}
						}
						resultMu.Unlock()
						if err := sleepWithContext(ctx, time.Duration(job.retryCount)*500*time.Millisecond); err != nil {
							return
						}
						queue.Retry(job)
						continue
					}

					// Final failure: record all previews in this file as failed.
					resultMu.Lock()
					for i, pb := range job.fb.previews {
						results[job.fileIdx][i] = outcome{
							failure: &captureFailure{
								file:      job.fb.file,
								index:     i,
								title:     pb.Title,
								startLine: pb.StartLine,
								err:       fileErr,
							},
						}
					}
					resultMu.Unlock()
					queue.Finish()

					if failFast {
						firstErr.CompareAndSwap(nil, &errBox{err: fileErr})
					}
					continue
				}

				// File succeeded.
				queue.Finish()
			}
		})
	}
	wg.Wait()

	// 6. Flatten results in file-order, preview-order.
	//    In failFast mode, workers may have left some jobs unprocessed.
	//    Fill any zero-value outcomes as failures so callers see complete results.
	var failFastErr error
	if failFast {
		if b := firstErr.Load(); b != nil {
			failFastErr = b.err
		}
	}

	var merged captureResult
	for fileIdx, fileResults := range results {
		for prevIdx, o := range fileResults {
			switch {
			case o.capture != nil:
				merged.captures = append(merged.captures, *o.capture)
			case o.failure != nil:
				merged.failures = append(merged.failures, *o.failure)
			default:
				// Unprocessed job (failFast aborted before reaching it).
				pb := blocks[fileIdx].previews[prevIdx]
				merged.failures = append(merged.failures, captureFailure{
					file:      blocks[fileIdx].file,
					index:     prevIdx,
					title:     pb.Title,
					startLine: pb.StartLine,
					err:       fmt.Errorf("skipped due to earlier failure: %w", failFastErr),
				})
			}
		}
	}
	return merged
}

// runReportPNGParallel is the parallel variant of runReportPNG.
func runReportPNGParallel(opts ReportOptions, blocks []fileBlocks, preparer *build.Preparer) error {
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

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	result := runParallelCapture(ctx, opts, blocks, preparer, true)
	if len(result.failures) > 0 {
		f := result.failures[0]
		return fmt.Errorf("capturing %s preview %d: %w", filepath.Base(f.file), f.index, f.err)
	}

	for _, c := range result.captures {
		outputPath := computeOutputPath(opts.Output, c.file, c.index, outputIsDir)
		if err := os.WriteFile(outputPath, c.png, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// runReportDocumentParallel is the parallel variant of runReportDocument.
func runReportDocumentParallel(
	opts ReportOptions,
	blocks []fileBlocks,
	reportFileName string,
	render func([]reportCapture, []captureFailure, string, string) (string, error),
	preparer *build.Preparer,
) error {
	reportPath, assetsDir, err := prepareReportOutputPaths(opts.Output, reportFileName)
	if err != nil {
		return err
	}

	slog.Info("parallel report capture begin", "format", reportFileName, "fileCount", len(blocks))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	result := runParallelCapture(ctx, opts, blocks, preparer, false)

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

	if opener, lookErr := exec.LookPath("open"); lookErr == nil && reportFileName != manifestFile {
		if err := exec.Command(opener, reportPath).Start(); err != nil {
			slog.Warn("failed to open report", "err", err)
		}
	}

	if len(result.failures) > 0 {
		return fmt.Errorf("%d of %d preview captures failed (report generated with partial results)",
			len(result.failures), len(result.captures)+len(result.failures))
	}
	return nil
}
