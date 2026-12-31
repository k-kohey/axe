package platform

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"howett.net/plist"
)

// skipIntelligenceNotice keeps the notification "Apple Intelligence is ready" out of the
// pictures of a simulator that has never been booted. iOS 26 shows it once, during the first
// boot or soon after, on top of whatever app is open.
//
// There is no setting for that. But iOS stores when it has shown the notification, and does
// not show it if there is a date already. A version of iOS that ignores the date shows it again.
func skipIntelligenceNotice(deviceDir string) error {
	content, err := plist.Marshal(map[string]any{"DateOfLastAppleIntelligenceReadinessCFU": time.Now()}, plist.BinaryFormat)
	if err != nil {
		return fmt.Errorf("encoding the date: %w", err)
	}
	path := filepath.Join(deviceDir, "data", "Library", "Preferences", "com.apple.generativeexperiences.corefollowup.plist")
	return os.WriteFile(path, content, 0o600)
}
