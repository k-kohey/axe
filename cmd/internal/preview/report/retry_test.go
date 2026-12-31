package report

import (
	"errors"
	"fmt"
	"testing"

	"github.com/k-kohey/axe/internal/preview/codegen"
)

func TestIsPermanent(t *testing.T) {
	if !isPermanent(fmt.Errorf("capture: %w", &codegen.PreviewError{Message: "not available"})) {
		t.Error("a preview that cannot be shown is captured again")
	}
	if isPermanent(errors.New("no response from loader")) {
		t.Error("a crash, which may be a matter of timing, is not captured again")
	}
}
