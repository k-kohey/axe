package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/faketool"
)

func TestRunLLDB(t *testing.T) {
	lldb := faketool.Install(t, "lldb", "echo attached; echo warning >&2")
	out, err := RunLLDB(4242, []string{"command script import /a b.py", "hoge"})
	if err != nil || out != "attached\nwarning\n" {
		t.Errorf("RunLLDB() = %q, %v", out, err)
	}
	// Without detach, the app would end together with lldb.
	want := []string{"-p", "4242", "--batch", "-o", "command script import /a b.py", "-o", "hoge", "-o", "detach", "-o", "quit"}
	if calls := lldb.Calls(t); len(calls) != 1 || !slices.Equal(calls[0], want) {
		t.Errorf("calls = %q, want %q", calls, want)
	}

	faketool.Install(t, "lldb", "echo 'attach failed'; exit 1")
	if out, err := RunLLDB(4242, nil); err == nil || !strings.Contains(out, "attach failed") {
		t.Errorf("RunLLDB() = %q, %v, want an error and the output", out, err)
	}
}

func TestRunLLDB_TakesTooLong(t *testing.T) {
	faketool.Install(t, "lldb", "sleep 60")
	tooLong := errors.New("too long")
	ctx, cancel := context.WithTimeoutCause(t.Context(), 50*time.Millisecond, tooLong)
	defer cancel()
	if _, err := runLLDB(ctx, 4242, nil); !errors.Is(err, tooLong) {
		t.Errorf("error = %v, want that it took too long", err)
	}
}

func TestExtractScripts(t *testing.T) {
	t.Parallel()
	dir, cleanup, err := ExtractScripts()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fetch_frontmost_view.py", "fetch_hierarchy.py", "fetch_swiftui_tree.py"} {
		if content, err := os.ReadFile(filepath.Join(dir, name)); err != nil || len(content) == 0 {
			t.Errorf("%s: %d bytes, %v", name, len(content), err)
		}
	}
	cleanup()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the scripts are still there: %v", err)
	}
}
