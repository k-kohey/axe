package preview

import (
	"testing"

	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/preview/protocol"
)

// TestStreamManager_UsesSharedPreparer verifies that the StreamManager
// stores and exposes the Preparer passed at construction.
func TestStreamManager_UsesSharedPreparer(t *testing.T) {
	t.Parallel()

	output := []byte(`    FULL_PRODUCT_NAME = TestModule.app
    IPHONEOS_DEPLOYMENT_TARGET = 17.0
    PRODUCT_BUNDLE_IDENTIFIER = com.example.TestModule
    PRODUCT_MODULE_NAME = TestModule
    TARGET_NAME = TestModule
`)
	br := &fakeBuildRunner{fetchOutput: output}
	pc := ProjectConfig{Project: "/tmp/TestProject.xcodeproj", Scheme: "TestScheme"}
	preparer := build.NewPreparer(pc, build.ProjectDirs{Build: t.TempDir()}, false, br)

	sm := NewRuntimeStreamManager(newFakeSimRuntimeManager(), protocol.NewEventWriter(&syncBuffer{}),
		pc, "", preparer, &buildLog{},
		br, &fakeToolchainRunner{sdkPathResult: "/fake/sdk"}, &fakeAppRunner{}, &fakeFileCopier{}, &errSourceLister{}, false, 32, 0)

	if sm.preparer != preparer {
		t.Error("StreamManager.preparer should be the Preparer passed at construction")
	}
}
