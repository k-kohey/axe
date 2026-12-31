// Package storehook reads and writes the UserDefaults and the keychain items of
// a running simulator app without changing the app's code.
//
// Prepare builds a dylib and the environment that the app needs at launch. The
// dylib listens on a Unix socket inside the app process, and App talks to it.
//
// LoadValues reads a file with values that the app stores before its own code runs.
//
// The package knows nothing about the program that launches the app. It imports
// the standard library, simdylib, configfile and a property list codec only, which
// a depguard rule enforces. See README.md for how to use it and for the limits.
package storehook

import (
	"context"
	_ "embed"
	"fmt"
	"maps"
	"os"
	"path/filepath"

	"github.com/k-kohey/axe/internal/simdylib"
)

//go:embed hook_source/storehook.m
var hookSource string

// Injection is what a launcher adds to the app process.
type Injection struct {
	Library string            // absolute path to add to DYLD_INSERT_LIBRARIES
	Env     map[string]string // variables to set in the app process

	valuesPath string
}

// WithoutValues returns an injection for further launches that leave alone what is stored.
// It deletes the copy of the values that Prepare has written.
func (i Injection) WithoutValues() (Injection, error) {
	if i.valuesPath == "" {
		return i, nil
	}
	env := maps.Clone(i.Env)
	delete(env, valuesVariable)
	return Injection{Library: i.Library, Env: env}, os.Remove(i.valuesPath)
}

const (
	socketVariable = "STOREHOOK_SOCKET"
	valuesVariable = "STOREHOOK_VALUES"
)

// Prepare builds the dylib into dir and returns what makes an app listen on socket.
//
// dir must be an absolute path, and concurrent calls need a directory each. The app
// creates the socket, so every app needs its own. The directory of socket must exist,
// and its path must fit into the 103 bytes that macOS allows.
//
// Every launch with the injection stores the values first, unless they are nil. Prepare
// writes them into dir, readable for the user only, where they stay until WithoutValues.
func Prepare(ctx context.Context, dir, socket, deploymentTarget string, values *Values, tc simdylib.Toolchain) (Injection, error) {
	library, err := simdylib.Build(ctx, simdylib.Source{
		Name:       "storehook",
		Code:       hookSource,
		Frameworks: []string{"Foundation", "Security"},
	}, dir, deploymentTarget, tc)
	if err != nil {
		return Injection{}, err
	}
	injection := Injection{Library: library, Env: map[string]string{socketVariable: socket}}
	if values == nil {
		return injection, nil
	}

	plan, err := values.plan()
	if err != nil {
		return Injection{}, fmt.Errorf("encoding the stored values: %w", err)
	}
	path := filepath.Join(dir, "storehook-values.plist")
	if err := os.WriteFile(path, plan, 0o600); err != nil {
		return Injection{}, fmt.Errorf("writing the stored values: %w", err)
	}
	injection.valuesPath = path
	injection.Env[valuesVariable] = path
	return injection, nil
}
