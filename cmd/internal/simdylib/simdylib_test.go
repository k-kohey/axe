package simdylib_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/k-kohey/axe/internal/simdylib"
)

// fakeToolchain writes a placeholder where the compiler would write the dylib
// and counts how often each tool ran.
type fakeToolchain struct {
	sdk         string
	sdkErr      error
	compileErr  error
	codesignErr error

	compiles [][]string
	signed   []string
}

func (f *fakeToolchain) SDKPath(context.Context, string) (string, error) {
	return f.sdk, f.sdkErr
}

func (f *fakeToolchain) CompileC(_ context.Context, args []string) ([]byte, error) {
	f.compiles = append(f.compiles, args)
	if f.compileErr != nil {
		return []byte("loader.m:1: error"), f.compileErr
	}
	return nil, os.WriteFile(args[slices.Index(args, "-o")+1], []byte("dylib"), 0o600)
}

func (f *fakeToolchain) Codesign(_ context.Context, path string) error {
	f.signed = append(f.signed, path)
	return f.codesignErr
}

func source() simdylib.Source {
	return simdylib.Source{Name: "hoge", Code: "int hoge;", Frameworks: []string{"Foundation", "UIKit"}}
}

func TestBuildCompilesAndSigns(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "not", "created", "yet")
	tc := &fakeToolchain{sdk: "/sdk"}

	got, err := simdylib.Build(context.Background(), source(), dir, "17.0", tc)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	want := filepath.Join(dir, "hoge.dylib")
	if got != want {
		t.Errorf("path = %q, want %q", got, want)
	}
	if !slices.Equal(tc.signed, []string{want}) {
		t.Errorf("signed = %v, want only %q", tc.signed, want)
	}
	if len(tc.compiles) != 1 {
		t.Fatalf("compiled %d times, want 1", len(tc.compiles))
	}
	command := strings.Join(tc.compiles[0], " ")
	for _, part := range []string{
		"-target arm64-apple-ios17.0-simulator", "-isysroot /sdk", "-framework Foundation", "-framework UIKit",
	} {
		if !strings.Contains(command, part) {
			t.Errorf("compiler command %q does not contain %q", command, part)
		}
	}
	code, err := os.ReadFile(tc.compiles[0][len(tc.compiles[0])-1])
	if err != nil || string(code) != "int hoge;" {
		t.Errorf("compiled source = %q, %v", code, err)
	}
}

func TestBuildReusesDylibUntilAnInputChanges(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		change      func(src *simdylib.Source, sdk, target *string)
		wantRebuild bool
	}{
		{"nothing", func(*simdylib.Source, *string, *string) {}, false},
		{"source", func(s *simdylib.Source, _, _ *string) { s.Code = "int fuga;" }, true},
		{"SDK", func(_ *simdylib.Source, sdk, _ *string) { *sdk = "/sdk2" }, true},
		{"deployment target", func(_ *simdylib.Source, _, target *string) { *target = "18.0" }, true},
		{"frameworks", func(s *simdylib.Source, _, _ *string) { s.Frameworks = []string{"Foundation"} }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			src, sdk, target := source(), "/sdk", "17.0"
			first, err := simdylib.Build(context.Background(), src, dir, target, &fakeToolchain{sdk: sdk})
			if err != nil {
				t.Fatalf("first Build: %v", err)
			}

			tt.change(&src, &sdk, &target)
			tc := &fakeToolchain{sdk: sdk}
			second, err := simdylib.Build(context.Background(), src, dir, target, tc)
			if err != nil {
				t.Fatalf("second Build: %v", err)
			}

			if second != first {
				t.Errorf("path changed from %q to %q", first, second)
			}
			if rebuilt := len(tc.compiles) > 0; rebuilt != tt.wantRebuild {
				t.Errorf("rebuilt = %v, want %v", rebuilt, tt.wantRebuild)
			}
		})
	}
}

func TestBuildDoesNotTrustAnIncompleteResult(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		spoil func(dir string) error
	}{
		{"dylib is gone", func(dir string) error { return os.Remove(filepath.Join(dir, "hoge.dylib")) }},
		{"another version was compiled but not signed", func(dir string) error {
			other := source()
			other.Code = "int fuga;"
			_, err := simdylib.Build(context.Background(), other, dir, "17.0",
				&fakeToolchain{sdk: "/sdk", codesignErr: errors.New("codesign failed")})
			if err == nil {
				return errors.New("no error from Build")
			}
			return nil
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			if _, err := simdylib.Build(context.Background(), source(), dir, "17.0", &fakeToolchain{sdk: "/sdk"}); err != nil {
				t.Fatal(err)
			}
			if err := tt.spoil(dir); err != nil {
				t.Fatal(err)
			}

			tc := &fakeToolchain{sdk: "/sdk"}
			if _, err := simdylib.Build(context.Background(), source(), dir, "17.0", tc); err != nil {
				t.Fatal(err)
			}
			if len(tc.signed) != 1 {
				t.Errorf("signed %d times, want a new build", len(tc.signed))
			}
		})
	}
}

func TestBuildReportsWhichStepFailed(t *testing.T) {
	t.Parallel()

	failure := errors.New("tool failed")
	tests := []struct {
		name string
		tc   *fakeToolchain
		want string
	}{
		{"SDK path", &fakeToolchain{sdkErr: failure}, "getting simulator SDK path"},
		{"compile", &fakeToolchain{compileErr: failure}, "compiling hoge"},
		{"codesign", &fakeToolchain{codesignErr: failure}, "codesigning hoge"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			_, err := simdylib.Build(context.Background(), source(), dir, "17.0", tt.tc)
			if !errors.Is(err, failure) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q wrapping the tool's error", err, tt.want)
			}

			// A failed build must not be mistaken for a cached one.
			retry := &fakeToolchain{sdk: "/sdk"}
			if _, err := simdylib.Build(context.Background(), source(), dir, "17.0", retry); err != nil {
				t.Fatalf("retry: %v", err)
			}
			if len(retry.compiles) != 1 {
				t.Errorf("retry compiled %d times, want 1", len(retry.compiles))
			}
		})
	}
}
