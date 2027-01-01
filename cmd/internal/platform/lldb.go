package platform

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/k-kohey/axe/internal/procgroup"
)

// lldbTimeout is a limit for a session. On an overloaded Mac, one can take half of it.
const lldbTimeout = 60 * time.Second

// RunLLDB executes lldb in batch mode, attached to the given process.
// Each command is passed as a separate -o argument.
// Returns the combined stdout/stderr output and any error.
func RunLLDB(pid int, commands []string) (string, error) {
	ctx, cancel := context.WithTimeoutCause(context.Background(), lldbTimeout,
		fmt.Errorf("lldb did not finish within %v", lldbTimeout))
	defer cancel()
	return runLLDB(ctx, pid, commands)
}

func runLLDB(ctx context.Context, pid int, commands []string) (string, error) {
	args := []string{"-p", strconv.Itoa(pid), "--batch"}
	for _, c := range commands {
		args = append(args, "-o", c)
	}
	args = append(args, "-o", "detach", "-o", "quit")

	cmd := procgroup.Command(ctx, "lldb", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			err = context.Cause(ctx)
		}
		return string(out), fmt.Errorf("lldb failed: %w", err)
	}
	return string(out), nil
}
