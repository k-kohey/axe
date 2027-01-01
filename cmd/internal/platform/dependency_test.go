package platform

import (
	"os"
	"testing"

	"github.com/k-kohey/axe/internal/faketool"
)

func TestCheckIDBCompanion(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if err := CheckIDBCompanion(); err == nil {
		t.Error("no error without idb_companion")
	}
	faketool.Install(t, "idb_companion", "")
	if err := CheckIDBCompanion(); err != nil {
		t.Errorf("with idb_companion in %s: %v", os.Getenv("PATH"), err)
	}
}
