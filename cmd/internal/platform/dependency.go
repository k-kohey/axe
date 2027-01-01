package platform

import (
	"fmt"
	"os/exec"
)

// CheckIDBCompanion validates that idb_companion is available in PATH.
func CheckIDBCompanion() error {
	if _, err := exec.LookPath("idb_companion"); err != nil {
		return fmt.Errorf("idb_companion not found in PATH. Install via: brew install facebook/fb/idb-companion")
	}
	return nil
}
