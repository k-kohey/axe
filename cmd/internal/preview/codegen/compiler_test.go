package codegen

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/k-kohey/axe/internal/preview/buildlock"
)

// fakeToolchain notes what it is asked for.
type fakeToolchain struct {
	sdkErr, compileErr, signErr error

	output    string // of the compiler
	compiling func() // is called meanwhile

	compiled []string // arguments of swiftc
	signed   string
}

func (f *fakeToolchain) SDKPath(_ context.Context, sdk string) (string, error) {
	return "/sdks/" + sdk, f.sdkErr
}

func (f *fakeToolchain) CompileSwift(_ context.Context, args []string) ([]byte, error) {
	f.compiled = args
	if f.compiling != nil {
		f.compiling()
	}
	return []byte(f.output), f.compileErr
}

func (f *fakeToolchain) CompileC(context.Context, []string) ([]byte, error) {
	return nil, nil
}

func (f *fakeToolchain) Codesign(_ context.Context, path string) error {
	f.signed = path
	return f.signErr
}

// valuesOf returns the arguments that follow flag.
func valuesOf(args []string, flag string) []string {
	var values []string
	for i, arg := range args[:len(args)-1] {
		if arg == flag {
			values = append(values, args[i+1])
		}
	}
	return values
}

func TestCompileThunk(t *testing.T) {
	t.Parallel()

	thunkDir := t.TempDir()
	tc := &fakeToolchain{}
	thunks := []string{"/thunks/thunk_3_HogeView.swift", "/thunks/thunk_3__main.swift"}
	cfg := CompileConfig{
		ModuleName:          "Hoge",
		BuiltProductsDir:    "/products",
		DeploymentTarget:    "15.0",
		SwiftVersion:        "6.0",
		SwiftFlags:          []string{"-enable-upcoming-feature", "ExistentialAny", "-DHOGE"},
		ExtraIncludePaths:   []string{"/include/a", "/include/b"},
		ExtraFrameworkPaths: []string{"/frameworks"},
		ExtraModuleMapFiles: []string{"/maps/a.modulemap", "/maps/b.modulemap"},
	}
	dylib, err := CompileThunk(t.Context(), thunks, cfg, thunkDir, t.TempDir(), 3, "Views/HogeView.swift", tc)
	if err != nil {
		t.Fatal(err)
	}

	if want := filepath.Join(thunkDir, "thunk_3.dylib"); dylib != want || tc.signed != want {
		t.Errorf("dylib = %s, signed = %s, want %s for both", dylib, tc.signed, want)
	}
	for flag, want := range map[string][]string{
		"-o":                       {dylib},
		"-sdk":                     {"/sdks/iphonesimulator"},
		"-target":                  {"arm64-apple-ios15.0-simulator"},
		"-module-name":             {"Hoge_PreviewReplacement_HogeView_3"},
		"-swift-version":           {"6"},
		"-I":                       {"/products", "/include/a", "/include/b"},
		"-F":                       {"/products", "/frameworks"},
		"-L":                       {"/products"},
		"-Xcc":                     {"-fmodule-map-file=/maps/a.modulemap", "-fmodule-map-file=/maps/b.modulemap"},
		"-enable-upcoming-feature": {"ExistentialAny"},
	} {
		if got := valuesOf(tc.compiled, flag); !slices.Equal(got, want) {
			t.Errorf("%s = %q, want %q", flag, got, want)
		}
	}
	// The thunk replaces private members, and symbols of the app are only found at runtime.
	for _, flag := range append([]string{"-emit-library", "-parse-as-library", "-enable-private-imports", "suppress", "-flat_namespace", "-DDEBUG", "-DHOGE"}, thunks...) {
		if !slices.Contains(tc.compiled, flag) {
			t.Errorf("swiftc is not given %s", flag)
		}
	}
	if slices.Contains(tc.compiled, "-continue-building-after-errors") {
		t.Error("swiftc goes on after an error, although nobody asked for all errors")
	}
}

func TestCompileThunk_OptionalSettings(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		cfg  CompileConfig
		want []string // at the end of the command
	}{
		{"none", CompileConfig{}, nil},
		// swiftc takes only these language versions, while SWIFT_VERSION can also name a compiler.
		{"Swift 6.0", CompileConfig{SwiftVersion: "6.0"}, []string{"-swift-version", "6"}},
		{"Swift 6", CompileConfig{SwiftVersion: "6"}, []string{"-swift-version", "6"}},
		{"Swift 5.10", CompileConfig{SwiftVersion: "5.10"}, []string{"-swift-version", "5"}},
		{"Swift 4.2", CompileConfig{SwiftVersion: "4.2"}, []string{"-swift-version", "4.2"}},
		{"Swift 4.0", CompileConfig{SwiftVersion: "4.0"}, []string{"-swift-version", "4"}},
		{"all errors", CompileConfig{ReportAllErrors: true}, []string{"-continue-building-after-errors"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tc := &fakeToolchain{}
			if _, err := CompileThunk(t.Context(), []string{"/main.swift"}, tt.cfg, "/thunks", t.TempDir(), 0, "HogeView.swift", tc); err != nil {
				t.Fatal(err)
			}
			if got := tc.compiled[slices.Index(tc.compiled, "/main.swift")+1:]; !slices.Equal(got, tt.want) {
				t.Errorf("arguments = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCompileThunk_Errors(t *testing.T) {
	t.Parallel()
	failure := errors.New("exit status 1")
	for name, tc := range map[string]*fakeToolchain{
		"no SDK":     {sdkErr: failure},
		"not signed": {signErr: failure},
	} {
		if dylib, err := CompileThunk(t.Context(), nil, CompileConfig{}, "/thunks", t.TempDir(), 0, "HogeView.swift", tc); !errors.Is(err, failure) {
			t.Errorf("%s: CompileThunk() = %q, %v, want %v", name, dylib, err, failure)
		}
	}

	const output = "/src/HogeView.swift:1:2: error: x"
	tc := &fakeToolchain{compileErr: failure, output: output}
	_, err := CompileThunk(t.Context(), nil, CompileConfig{}, "/thunks", t.TempDir(), 0, "HogeView.swift", tc)
	var compileErr *CompileError
	if !errors.As(err, &compileErr) || compileErr.Output != output || !errors.Is(err, failure) || !strings.Contains(err.Error(), output) {
		t.Errorf("error = %v, want a CompileError with what swiftc printed", err)
	}
	if tc.signed != "" {
		t.Error("signed a dylib that was not built")
	}
}

// swiftc must not read the built products while xcodebuild writes them, and the other way around.
func TestCompileThunk_LocksTheBuild(t *testing.T) {
	t.Parallel()
	buildDir := t.TempDir()
	build := buildlock.New(buildDir)
	impatient, cancel := context.WithCancel(t.Context())
	cancel()

	tc := &fakeToolchain{compiling: func() {
		if err := build.Lock(impatient); err == nil {
			build.Unlock()
			t.Error("a build can start while the thunk is compiled")
		}
	}}
	compile := func(ctx context.Context) error {
		_, err := CompileThunk(ctx, nil, CompileConfig{}, "/thunks", buildDir, 0, "HogeView.swift", tc)
		return err
	}
	if err := compile(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := build.Lock(impatient); err != nil {
		t.Fatalf("no build can start after the thunk was compiled: %v", err)
	}
	defer build.Unlock()
	tc.compiled = nil
	if err := compile(impatient); !errors.Is(err, context.Canceled) || tc.compiled != nil {
		t.Errorf("error = %v, arguments of swiftc = %q, want the thunk to wait for the build", err, tc.compiled)
	}
}
