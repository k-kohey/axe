package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/preview"
	"github.com/k-kohey/axe/internal/preview/report"
	"github.com/k-kohey/axe/internal/preview/web"
	"github.com/k-kohey/axe/internal/storehook"
)

// The README says: flags win over .axerc, and a single project in the current directory comes in
// between.
func TestProjectSettings(t *testing.T) {
	t.Parallel()
	full := map[string]string{
		"PROJECT": "RC.xcodeproj", "SCHEME": "RC", "CONFIGURATION": "RCDebug",
	}
	tests := map[string]struct {
		flags                              projectSettings
		rc                                 map[string]string
		detectedProject, detectedWorkspace string
		want                               projectSettings
		wantErr                            string
	}{
		"only .axerc": {rc: full,
			want: projectSettings{project: "RC.xcodeproj", scheme: "RC", configuration: "RCDebug"}},
		"workspace in .axerc": {rc: map[string]string{"WORKSPACE": "RC.xcworkspace", "SCHEME": "RC"},
			want: projectSettings{workspace: "RC.xcworkspace", scheme: "RC"}},
		"flags win": {rc: full, detectedProject: "Dir.xcodeproj",
			flags: projectSettings{project: "Flag.xcodeproj", scheme: "Flag", configuration: "Release"},
			want:  projectSettings{project: "Flag.xcodeproj", scheme: "Flag", configuration: "Release"}},
		"workspace flag wins over a project": {rc: full, detectedProject: "Dir.xcodeproj",
			flags: projectSettings{workspace: "Flag.xcworkspace"},
			want:  projectSettings{workspace: "Flag.xcworkspace", scheme: "RC", configuration: "RCDebug"}},
		"project in the directory wins over .axerc": {rc: map[string]string{"WORKSPACE": "RC.xcworkspace", "SCHEME": "RC"},
			detectedProject: "Dir.xcodeproj", want: projectSettings{project: "Dir.xcodeproj", scheme: "RC"}},
		"workspace in the directory wins over .axerc": {rc: map[string]string{"PROJECT": "RC.xcodeproj", "SCHEME": "RC"},
			detectedWorkspace: "Dir.xcworkspace", want: projectSettings{workspace: "Dir.xcworkspace", scheme: "RC"}},
		"only flags, without .axerc": {flags: projectSettings{project: "Flag.xcodeproj", scheme: "Flag"},
			want: projectSettings{project: "Flag.xcodeproj", scheme: "Flag"}},

		"build info needs no project and no scheme": {flags: projectSettings{buildInfo: "flag.json"},
			rc: map[string]string{"BUILD_INFO": "rc.json"}, want: projectSettings{buildInfo: "flag.json"}},
		"build info in .axerc": {rc: map[string]string{"BUILD_INFO": "rc.json"},
			want: projectSettings{buildInfo: "rc.json"}},

		"a flag for xcodebuild wins over build info in .axerc": {rc: map[string]string{"BUILD_INFO": "rc.json", "PROJECT": "RC.xcodeproj"},
			flags: projectSettings{scheme: "Flag"}, want: projectSettings{project: "RC.xcodeproj", scheme: "Flag"}},
		"build info in the directory of a project": {flags: projectSettings{buildInfo: "flag.json", project: "ios/Flag.xcodeproj"},
			want: projectSettings{buildInfo: "flag.json", project: "ios/Flag.xcodeproj"}},
		"build info in .axerc and the directory of a workspace": {flags: projectSettings{workspace: "ios/Flag.xcworkspace"},
			rc: map[string]string{"BUILD_INFO": "rc.json"}, want: projectSettings{buildInfo: "rc.json", workspace: "ios/Flag.xcworkspace"}},
		"build info with a project and a workspace": {flags: projectSettings{buildInfo: "flag.json", project: "Flag.xcodeproj", workspace: "Flag.xcworkspace"},
			wantErr: "--project and --workspace"},
		"build info and a scheme":        {flags: projectSettings{buildInfo: "flag.json", scheme: "Flag"}, wantErr: "--build-info and --scheme"},
		"build info and a configuration": {flags: projectSettings{buildInfo: "flag.json", configuration: "Release"}, wantErr: "--build-info and --configuration"},

		"both flags": {flags: projectSettings{project: "a", workspace: "b", scheme: "c"}, wantErr: "--project and --workspace"},
		"both in .axerc": {rc: map[string]string{"PROJECT": "a", "WORKSPACE": "b", "SCHEME": "c"}, detectedProject: "Dir.xcodeproj",
			wantErr: "PROJECT and WORKSPACE in .axerc"},
		"both in .axerc, but a flag decides": {rc: map[string]string{"PROJECT": "a", "WORKSPACE": "b", "SCHEME": "c"},
			flags: projectSettings{project: "Flag.xcodeproj"}, want: projectSettings{project: "Flag.xcodeproj", scheme: "c"}},
		"no project": {rc: map[string]string{"SCHEME": "RC"}, wantErr: "--project or --workspace is required"},
		"no scheme":  {detectedProject: "Dir.xcodeproj", wantErr: "--scheme is required"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			detect := func() (string, string) { return tt.detectedProject, tt.detectedWorkspace }
			got, err := tt.flags.withDefaults(tt.rc, detect)
			if tt.wantErr != "" {
				assertError(t, err, tt.wantErr)
			} else if err != nil || got != tt.want {
				t.Errorf("settings = %+v, %v, want %+v", got, err, tt.want)
			}
		})
	}
}

const (
	validRules  = `{"rules": [{"url": "*", "fail": "timedOut"}]}`
	validValues = `{"defaults": [{"key": "a", "value": 1}]}`
)

// project prepares a directory with an .axerc, and with the files that the tests name.
func project(t *testing.T, axerc ...string) (dir string) {
	t.Helper()
	emptyDirectory(t)
	writeFile(t, ".axerc", strings.Join(append([]string{"PROJECT=Hoge.xcodeproj", "SCHEME=Hoge"}, axerc...), "\n"))
	writeFile(t, "HogeView.swift", "")
	writeFile(t, "config/rules.json", validRules)
	writeFile(t, "config/values.json", validValues)
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// invocation is what a preview command asks its backend for.
type invocation struct {
	run    preview.RunOptions
	report report.ReportOptions
	serve  preview.Options
	web    web.Options
	build  preview.ProjectConfig

	reuse         bool
	rules, values bool
}

// invoke runs a command line and returns what it asks for.
func invoke(t *testing.T, args ...string) invocation {
	t.Helper()
	replaceBackend(t)
	var got invocation
	calls := 0
	note := func(rules *nethook.Rules, values *storehook.Values, reuse *platform.Reuse) {
		calls++
		got.rules, got.values, got.reuse = rules != nil, values != nil, reuse != nil
	}
	backend.prepareSimulators = nothingToPrepare
	backend.run = func(o preview.RunOptions) error {
		note(o.NetworkRules, o.StoredValues, o.Reuse)
		o.NetworkRules, o.StoredValues, o.Reuse, o.OnScreenshot = nil, nil, nil, nil
		got.run = o
		return nil
	}
	backend.report = func(o report.ReportOptions) error {
		note(o.NetworkRules, o.StoredValues, o.Reuse)
		o.NetworkRules, o.StoredValues, o.Reuse = nil, nil, nil
		got.report = o
		return nil
	}
	backend.serve = func(o preview.Options) error {
		note(o.NetworkRules, o.StoredValues, o.Reuse)
		o.NetworkRules, o.StoredValues, o.Reuse = nil, nil, nil
		got.serve = o
		return nil
	}
	backend.web = func(o web.Options) error {
		note(o.NetworkRules, o.StoredValues, o.Reuse)
		o.NetworkRules, o.StoredValues, o.Reuse = nil, nil, nil
		got.web = o
		return nil
	}
	backend.build = func(pc preview.ProjectConfig) error {
		calls++
		got.build = pc
		return nil
	}
	if _, err := axe(t, args...); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("%d calls of the backend, want 1", calls)
	}
	return got
}

// The defaults are those of the README. --fresh depends on the machine, so every test sets it.
func TestPreviewFlagsReachTheBackend(t *testing.T) {
	dir := project(t, "DEVICE=RC-UDID")
	source := filepath.Join(dir, "HogeView.swift")
	pc := preview.ProjectConfig{Project: filepath.Join(dir, "Hoge.xcodeproj"), Scheme: "Hoge"}
	flagPC := preview.ProjectConfig{Workspace: filepath.Join(dir, "Fuga.xcworkspace"), Scheme: "Fuga", Configuration: "Release"}
	tests := map[string]struct {
		args string
		want invocation
	}{
		"oneshot": {"HogeView.swift --fresh=false", invocation{reuse: true,
			run: preview.RunOptions{Options: preview.Options{PC: pc}, SourceFile: source, PreferredDevice: "RC-UDID"}}},
		"oneshot with flags": {"HogeView.swift --preview Dark --reuse-build --fresh --device UDID --workspace Fuga.xcworkspace --scheme Fuga --configuration Release",
			invocation{run: preview.RunOptions{Options: preview.Options{PC: flagPC}, SourceFile: source, PreferredDevice: "UDID", PreviewSelector: "Dark", ReuseBuild: true}}},
		"oneshot with an expression": {"HogeView.swift --expr HogeView() --fresh=false", invocation{reuse: true,
			run: preview.RunOptions{Options: preview.Options{PC: pc}, SourceFile: source, PreferredDevice: "RC-UDID", Expr: "HogeView()"}}},

		"watch": {"watch HogeView.swift --fresh=false", invocation{reuse: true,
			run: preview.RunOptions{Options: preview.Options{PC: pc, MaxThunkFiles: 32}, SourceFile: source, PreferredDevice: "RC-UDID", Watch: true, NoHeadless: true}}},
		"watch with flags": {"watch HogeView.swift --preview 1 --reuse-build --strict --headless --max-thunk-files 0 --pre-thunk-depth 1 --fresh --device UDID",
			invocation{run: preview.RunOptions{Options: preview.Options{PC: pc, Strict: true, PreThunkDepth: 1}, SourceFile: source,
				PreferredDevice: "UDID", Watch: true, PreviewSelector: "1", ReuseBuild: true}}},

		"serve": {"serve --fresh=false", invocation{reuse: true, serve: preview.Options{PC: pc, MaxThunkFiles: 32}}},
		"serve with flags": {"serve --strict --max-thunk-files 5 --pre-thunk-depth 1 --fresh",
			invocation{serve: preview.Options{PC: pc, Strict: true, MaxThunkFiles: 5, PreThunkDepth: 1}}},

		"web": {"web HogeView.swift --fresh=false", invocation{reuse: true,
			web: web.Options{Options: preview.Options{PC: pc, MaxThunkFiles: 32}, SourceFile: source, PreferredDevice: "RC-UDID"}}},
		"web without a file": {"web --device UDID --fresh",
			invocation{web: web.Options{Options: preview.Options{PC: pc, MaxThunkFiles: 32}, PreferredDevice: "UDID"}}},
		"web with flags": {"web HogeView.swift --port 8123 --strict --fresh",
			invocation{web: web.Options{Options: preview.Options{PC: pc, Strict: true, MaxThunkFiles: 32}, SourceFile: source, PreferredDevice: "RC-UDID", Port: 8123}}},

		// Screenshots are compared with each other, so a report starts afresh everywhere.
		"report": {"report HogeView.swift FugaView.swift -o out", invocation{
			report: report.ReportOptions{Files: []string{"HogeView.swift", "FugaView.swift"}, Output: "out", RenderDelay: 10 * time.Second,
				Format: "png", PC: pc, Device: "RC-UDID"}}},
		"report with flags": {"report --affected-by main --baseline old --output out --wait 2s --format json --concurrency 3 --reuse-build --fresh=false",
			invocation{reuse: true, report: report.ReportOptions{Files: []string{}, AffectedBy: "main", Baseline: "old", Output: "out",
				RenderDelay: 2 * time.Second, Format: "json", Concurrency: 3, ReuseBuild: true, PC: pc, Device: "RC-UDID"}}},
		"report on one simulator": {"report HogeView.swift FugaView.swift -o out --device UDID", invocation{
			report: report.ReportOptions{Files: []string{"HogeView.swift", "FugaView.swift"}, Output: "out", RenderDelay: 10 * time.Second,
				Format: "png", PC: pc, Device: "UDID", Concurrency: 1}}},

		"build": {"build", invocation{build: pc}},
		"build with flags": {"build --project Fuga.xcodeproj --scheme Fuga --configuration Release", invocation{build: preview.ProjectConfig{
			Project: filepath.Join(dir, "Fuga.xcodeproj"), Scheme: "Fuga", Configuration: "Release"}}},
		"build info": {"HogeView.swift --build-info app.json --fresh", invocation{run: preview.RunOptions{SourceFile: source, PreferredDevice: "RC-UDID",
			Options: preview.Options{PC: preview.ProjectConfig{Project: pc.Project, Scheme: "Hoge", BuildInfoPath: filepath.Join(dir, "app.json"), Root: dir}}}}},
		"flags before the command": {"--scheme Fuga --device UDID watch HogeView.swift --fresh", invocation{
			run: preview.RunOptions{Options: preview.Options{PC: preview.ProjectConfig{Project: pc.Project, Scheme: "Fuga"}, MaxThunkFiles: 32},
				SourceFile: source, PreferredDevice: "UDID", Watch: true, NoHeadless: true}}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := invoke(t, append([]string{"preview"}, strings.Fields(tt.args)...)...); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got  %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

var commandsWithData = map[string][]string{
	"oneshot": {"preview", "HogeView.swift"},
	"watch":   {"preview", "watch", "HogeView.swift"},
	"serve":   {"preview", "serve"},
	"web":     {"preview", "web", "HogeView.swift"},
	"report":  {"preview", "report", "HogeView.swift", "--output", "out"},
}

func TestPreviewDataReachesTheBackend(t *testing.T) {
	for name, args := range commandsWithData {
		t.Run(name, func(t *testing.T) {
			for _, tt := range []struct {
				axerc, flags  []string
				rules, values bool
			}{
				{},
				{flags: []string{"--network-rules", "config/rules.json"}, rules: true},
				{flags: []string{"--stored-values", "config/values.json"}, values: true},
				{axerc: []string{"NETWORK_RULES=config/rules.json"}, rules: true},
				{axerc: []string{"STORED_VALUES=config/values.json"}, values: true},
				{axerc: []string{"NETWORK_RULES=missing.json", "STORED_VALUES=missing.json"}, // the flags win
					flags: []string{"--network-rules", "config/rules.json", "--stored-values", "config/values.json"}, rules: true, values: true},
			} {
				project(t, tt.axerc...)
				got := invoke(t, append(slices.Clip(args), tt.flags...)...)
				if got.rules != tt.rules || got.values != tt.values {
					t.Errorf(".axerc %q, flags %q: rules %v, values %v", tt.axerc, tt.flags, got.rules, got.values)
				}
			}
		})
	}
}

// What is wrong has to stop a command before it builds or boots anything.
func TestPreviewCommandsReject(t *testing.T) {
	replaceBackend(t)
	called := errors.New("the command has started")
	backend.prepareSimulators = nothingToPrepare
	backend.run = func(preview.RunOptions) error { return called }
	backend.report = func(report.ReportOptions) error { return called }
	backend.build = func(preview.ProjectConfig) error { return called }
	backend.serve = func(preview.Options) error { return called }
	backend.web = func(web.Options) error { return called }

	reject := func(t *testing.T, wantErr string, args ...string) {
		t.Helper()
		_, err := axe(t, args...)
		if errors.Is(err, called) {
			t.Error(err)
		}
		assertError(t, err, wantErr)
	}

	for name, args := range commandsWithData {
		for _, file := range []struct{ flag, variable, content, wantErr string }{
			{"--network-rules", "NETWORK_RULES", `{"rules": [{"url": "*"}]}`, "broken.json: rules[0]"},
			{"--stored-values", "STORED_VALUES", `{"keychain": [{"value": "a"}]}`, "broken.json: keychain[0]"},
		} {
			t.Run(name+" "+file.flag, func(t *testing.T) {
				project(t)
				writeFile(t, "broken.json", file.content)
				reject(t, file.wantErr, append(slices.Clip(args), file.flag, "broken.json")...)
			})
			t.Run(name+" "+file.variable, func(t *testing.T) {
				project(t, file.variable+"=broken.json")
				writeFile(t, "broken.json", file.content)
				reject(t, file.wantErr, args...)
			})
		}
		t.Run(name+" without Xcode", func(t *testing.T) {
			project(t)
			backend.prepareSimulators = func(context.Context) error { return errors.New("no compiler") }
			defer func() { backend.prepareSimulators = nothingToPrepare }()
			reject(t, "no compiler", args...)
		})
	}
	for name, args := range map[string][]string{
		"oneshot": {"preview", "HogeView.swift"}, "watch": {"preview", "watch", "HogeView.swift"}, "serve": {"preview", "serve"},
		"web":    {"preview", "web", "HogeView.swift"},
		"report": {"preview", "report", "HogeView.swift", "-o", "out"}, "build": {"preview", "build"},
	} {
		t.Run(name+" without a project", func(t *testing.T) {
			emptyDirectory(t)
			reject(t, "--project or --workspace is required", args...)
		})
	}

	project(t)
	for _, tt := range []struct {
		wantErr string
		args    []string
	}{
		{"source file not found", []string{"Missing.swift"}},
		{"source file not found", []string{"watch", "Missing.swift"}},
		{"source file not found", []string{"web", "Missing.swift"}},
		{"--expr is blank", []string{"HogeView.swift", "--expr", ""}}, // as from an unset shell variable
		{"--expr is blank", []string{"HogeView.swift", "--expr", " \n"}},
		{"[expr preview]", []string{"HogeView.swift", "--expr", "HogeView()", "--preview", "1"}},
		{"--max-thunk-files", []string{"watch", "HogeView.swift", "--max-thunk-files", "-1"}},
		{"--pre-thunk-depth", []string{"watch", "HogeView.swift", "--pre-thunk-depth", "-1"}},
		{"--max-thunk-files", []string{"serve", "--max-thunk-files", "-1"}},
		{"--pre-thunk-depth", []string{"serve", "--pre-thunk-depth", "-1"}},
		{"unknown flag: --max-thunk-files", []string{"web", "HogeView.swift", "--max-thunk-files", "1"}},
		{"unknown flag: --device", []string{"serve", "--device", "UDID"}}, // every AddStream command names one
		{"unknown flag: --device", []string{"build", "--device", "UDID"}},
		{"unknown flag: --build-info", []string{"build", "--build-info", "app.json"}},
		{"unknown flag: --stored-values", []string{"build", "--stored-values", "config/values.json"}},
		{"unknown flag: --scheme", []string{"simulator", "list", "--scheme", "Hoge"}},
		{"unknown flag: --scheme", []string{"defaults", "list", "--scheme", "Hoge"}},
		{"unknown flag: --scheme", []string{"keychain", "list", "--scheme", "Hoge"}},
		{"unknown flag: --app", []string{"HogeView.swift", "--app", "Hoge"}},
		{"--device and --concurrency 2", []string{"report", "HogeView.swift", "-o", "out", "--device", "UDID", "-j", "2"}},
		{"--output is required", []string{"report", "HogeView.swift"}},
		{"requires at least 1 arg", []string{"report", "-o", "out"}},
		{"HogeView.swift", []string{"report", "HogeView.swift", "-o", "out", "--affected-by", "main"}},
		{"unknown command", []string{"build", "HogeView.swift"}},
		{"unknown command", []string{"serve", "HogeView.swift"}},
	} {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			reject(t, tt.wantErr, append([]string{"preview"}, tt.args...)...)
		})
	}
}

func TestOneshotPrintsTheScreenshot(t *testing.T) {
	project(t)
	replaceBackend(t)
	backend.prepareSimulators = nothingToPrepare
	backend.run = func(o preview.RunOptions) error { return o.OnScreenshot(context.Background(), []byte("png")) }
	if out, err := axe(t, "preview", "HogeView.swift"); err != nil || out != "png" {
		t.Errorf("output = %q, %v, want only the image", out, err)
	}
}
