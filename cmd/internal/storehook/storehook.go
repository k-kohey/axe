// Package storehook reads and writes the UserDefaults and the keychain items of
// a running simulator app without changing the app's code.
//
// Prepare builds a dylib and the environment that the app needs at launch. The
// dylib listens on a Unix socket inside the app process, and App talks to it.
//
// The package knows nothing about the program that launches the app. It imports
// the standard library, simdylib and a property list codec only, which a
// depguard rule enforces. See README.md for how to use it and for the limits.
package storehook

import (
	"context"
	_ "embed"

	"github.com/k-kohey/axe/internal/simdylib"
)

//go:embed hook_source/storehook.m
var hookSource string

// Injection is what a launcher adds to the app process.
type Injection struct {
	Library string            // absolute path to add to DYLD_INSERT_LIBRARIES
	Env     map[string]string // variables to set in the app process
}

// Prepare builds the dylib into dir and returns what makes an app listen on socket.
//
// dir must be an absolute path, and concurrent calls need a directory each. The app
// creates the socket, so every app needs its own. The directory of socket must exist,
// and its path must fit into the 103 bytes that macOS allows.
func Prepare(ctx context.Context, dir, socket, deploymentTarget string, tc simdylib.Toolchain) (Injection, error) {
	library, err := simdylib.Build(ctx, simdylib.Source{
		Name:       "storehook",
		Code:       hookSource,
		Frameworks: []string{"Foundation", "Security"},
	}, dir, deploymentTarget, tc)
	if err != nil {
		return Injection{}, err
	}
	return Injection{Library: library, Env: map[string]string{"STOREHOOK_SOCKET": socket}}, nil
}
