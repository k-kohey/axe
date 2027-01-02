package platform

import (
	"context"
	"fmt"
	"strings"

	"github.com/k-kohey/axe/internal/procgroup"
)

// DeveloperDir returns the folder of the selected Xcode with its tools, which is
// /Applications/Xcode.app/Contents/Developer by default.
func DeveloperDir(ctx context.Context) (string, error) {
	out, err := procgroup.Command(ctx, "xcode-select", "-p").Output()
	if err != nil {
		return "", fmt.Errorf("locating Xcode: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}
