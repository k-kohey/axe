package platform

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/k-kohey/axe/internal/procgroup"
)

// RunLLDB executes lldb in batch mode, attached to the given process.
// Each command is passed as a separate -o argument.
// Returns the combined stdout/stderr output and any error.
func RunLLDB(pid int, commands []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	args := []string{"-p", strconv.Itoa(pid), "--batch"}
	for _, c := range commands {
		args = append(args, "-o", c)
	}
	args = append(args, "-o", "detach", "-o", "quit")

	cmd := procgroup.Command(ctx, "lldb", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("lldb failed: %w", err)
	}
	return string(out), nil
}
