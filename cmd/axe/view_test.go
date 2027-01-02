package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/k-kohey/axe/internal/view"
)

func TestView(t *testing.T) {
	tests := []struct {
		args    string
		want    string // call of the backend
		wantErr string
	}{
		{args: "", want: "tree of  on booted, depth 0, frontmost false"},
		{args: "--app Hoge --simulator UDID --depth 3 --frontmost", want: "tree of Hoge on UDID, depth 3, frontmost true"},
		{args: "0x1a --app Hoge", want: "detail 0x1a of Hoge on booted, SwiftUI none"},
		{args: "0x1a --simulator UDID --swiftui compact", want: "detail 0x1a of  on UDID, SwiftUI compact"},
		{args: "0x1a --swiftui full", want: "detail 0x1a of  on booted, SwiftUI full"},
		{args: "-i --app Hoge --simulator UDID", want: "interactive Hoge on UDID"},
		{args: "-i 0x1a", wantErr: "--interactive cannot be used with the address"},
		{args: "-i --depth 3", wantErr: "--depth cannot be used with --interactive"},
		{args: "0x1a --frontmost", wantErr: "--frontmost cannot be used with the address"},
		{args: "--swiftui full", wantErr: "--swiftui cannot be used without the address"},
		{args: "HogeView", wantErr: "must start with 0x"},
		{args: "0x1a --swiftui all", wantErr: "none, compact, full"},
		{args: "0x1a 0x1b", wantErr: "accepts at most 1 arg"},
	}
	replaceBackend(t)
	for _, tt := range tests {
		var got string
		backend.viewTree = func(app string, depth int, frontmost bool, device string) (view.TreeOutput, error) {
			got = fmt.Sprintf("tree of %s on %s, depth %d, frontmost %v", app, device, depth, frontmost)
			return view.TreeOutput{Views: []view.UIKitView{{Class: "HogeTree"}}}, nil
		}
		backend.viewDetail = func(app, address, swiftUI, device string) (view.DetailOutput, error) {
			got = fmt.Sprintf("detail %s of %s on %s, SwiftUI %s", address, app, device, swiftUI)
			return view.DetailOutput{UIKit: view.UIKitView{Class: "HogeDetail"}}, nil
		}
		backend.viewInteractive = func(app, device string) error {
			got = fmt.Sprintf("interactive %s on %s", app, device)
			return nil
		}
		out, err := axe(t, append([]string{"view"}, strings.Fields(tt.args)...)...)
		if tt.wantErr != "" {
			assertError(t, err, tt.wantErr)
		} else if err != nil {
			t.Errorf("view %s: %v", tt.args, err)
		}
		if got != tt.want {
			t.Errorf("view %s: %s, want %s", tt.args, got, tt.want)
		}
		if kind, _, _ := strings.Cut(tt.want, " "); kind != "interactive" && strings.Contains(strings.ToLower(out), "class: hoge"+kind) != (kind != "") {
			t.Errorf("view %s prints %q", tt.args, out)
		}
	}

	failure := errors.New("no such app")
	backend.viewTree = func(string, int, bool, string) (view.TreeOutput, error) { return view.TreeOutput{}, failure }
	backend.viewDetail = func(string, string, string, string) (view.DetailOutput, error) { return view.DetailOutput{}, failure }
	for _, args := range [][]string{{"view"}, {"view", "0x1a"}} {
		if out, err := axe(t, args...); !errors.Is(err, failure) || out != "" {
			t.Errorf("%q: %q, %v, want only the error", args, out, err)
		}
	}
}

type fakeProcesses string

func (f fakeProcesses) ListProcesses() (string, error) { return string(f), nil }

func TestPs(t *testing.T) {
	useSimulators(t, "B")
	backend.processes = fakeProcesses("  4711 /Library/CoreSimulator/Devices/AAAA-1/data/Containers/Bundle/Application/B/Hoge.app/Hoge\n" +
		"  4712 /Library/Developer/axe/Simulator Devices/B/data/Containers/Bundle/Application/B/Hoge.app/Hoge\n")
	out, err := axe(t, "ps")
	if err != nil {
		t.Fatal(err)
	}
	// The bundle IDs are unknown.
	want := []string{"PID|APP|BUNDLE ID|DEVICE|UDID", "4711|Hoge|iPhone 16 Pro|AAAA-1", "4712|Hoge|axe iPhone 16 Pro (1)|B"}
	if got := rows(out); !slices.Equal(got, want) {
		t.Errorf("ps = %q, want %q", got, want)
	}

	backend.processes = fakeProcesses("")
	if out, err := axe(t, "ps"); err != nil || !strings.Contains(out, "No app processes") {
		t.Errorf("ps without apps = %q, %v", out, err)
	}
}
