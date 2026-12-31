package analysis

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
	"github.com/k-kohey/axe/internal/procgroup"
	"google.golang.org/protobuf/encoding/protojson"
)

var (
	xcodeLibPathOnce sync.Once
	xcodeLibPathVal  string
)

// xcodeToolchainLibPath returns the path to the Xcode toolchain's lib directory
// containing libIndexStore.dylib. The result is cached for the process lifetime.
// Returns empty string on failure (e.g. xcode-select not found or Xcode not installed).
func xcodeToolchainLibPath() string {
	xcodeLibPathOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		out, err := procgroup.Command(ctx, "xcode-select", "-p").Output()
		if err != nil {
			slog.Debug("xcode-select -p failed; DYLD_LIBRARY_PATH will not be set", "error", err)
			return
		}
		devPath := strings.TrimSpace(string(out))
		if devPath == "" {
			return
		}
		xcodeLibPathVal = filepath.Join(devPath, "Toolchains", "XcodeDefault.xctoolchain", "usr", "lib")
	})
	return xcodeLibPathVal
}

// indexReaderCommand builds the axe-index-reader command. The reader resolves relative paths
// recorded in the index store against its working directory, so it runs in sourceRoot, the
// base LoadIndexStore uses to absolutize them. Both paths must be absolute.
func indexReaderCommand(ctx context.Context, binPath, indexStorePath, sourceRoot, appModule string) *exec.Cmd {
	args := []string{indexStorePath}
	if sourceRoot != "" {
		args = append(args, "--source-root", sourceRoot)
	}
	if appModule != "" {
		args = append(args, "--app-module", appModule)
	}
	cmd := procgroup.Command(ctx, binPath, args...)
	cmd.Dir = sourceRoot
	return cmd
}

// readIndexStore invokes axe-index-reader on the given index store path
// and returns the full IndexStoreResult with per-file data and type→file map.
// sourceRoot, if non-empty, limits results to files under that directory. Files that several
// modules compile count as part of appModule if it is one of them.
func readIndexStore(ctx context.Context, indexStorePath, sourceRoot, appModule string) (*pb.IndexStoreResult, error) {
	binPath, err := ensureIndexReader()
	if err != nil {
		return nil, fmt.Errorf("ensuring index reader: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	cmd := indexReaderCommand(ctx, binPath, indexStorePath, sourceRoot, appModule)
	if libPath := xcodeToolchainLibPath(); libPath != "" {
		if existing := os.Getenv("DYLD_LIBRARY_PATH"); existing != "" {
			libPath = libPath + ":" + existing
		}
		cmd.Env = append(os.Environ(), "DYLD_LIBRARY_PATH="+libPath)
	}
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, fmt.Errorf("axe-index-reader failed: %w\n%s", err, ee.Stderr)
		}
		return nil, fmt.Errorf("running axe-index-reader: %w", err)
	}

	var result pb.IndexStoreResult
	if err := protojson.Unmarshal(out, &result); err != nil {
		return nil, fmt.Errorf("decoding axe-index-reader output: %w", err)
	}

	slog.Debug("Read index store",
		"files", len(result.GetFiles()),
		"typeMapEntries", len(result.GetTypeFileMap()),
	)
	return &result, nil
}
