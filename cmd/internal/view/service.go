package view

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/k-kohey/axe/internal/platform"
)

// inspector looks into an app on a simulator.
type inspector struct {
	app    string // "" means the one of .axerc
	device string

	findProcess func(name, device string) (pid int, err error)
	runLLDB     func(pid int, commands []string) (output string, err error)
	demangle    func(names []string) map[string]string

	snapshots string // directory of the snapshots, "" before the first one
}

func newInspector(app, device string) *inspector {
	return &inspector{
		app:    app,
		device: device,
		findProcess: func(name, device string) (int, error) {
			return platform.FindProcess(&platform.RealSimctlRunner{}, &platform.RealProcessLister{}, name, device)
		},
		runLLDB:  platform.RunLLDB,
		demangle: demangleNames,
	}
}

var validAddress = regexp.MustCompile(`^0x[0-9a-fA-F]+$`)

func validateAddress(addr string) error {
	if !validAddress.MatchString(addr) {
		return fmt.Errorf("invalid address format: %q", addr)
	}
	return nil
}

// run attaches LLDB to the app and runs commands of the embedded scripts.
func (i *inspector) run(commands ...lldbCommand) (string, error) {
	name, err := platform.ResolveAppName(i.app)
	if err != nil {
		return "", err
	}
	pid, err := i.findProcess(name, i.device)
	if err != nil {
		return "", err
	}
	scripts, cleanup, err := platform.ExtractScripts()
	if err != nil {
		return "", err
	}
	defer cleanup()

	var lines []string
	for _, c := range commands {
		lines = append(lines, fmt.Sprintf("command script import %s/%s.py", scripts, c.name))
	}
	for _, c := range commands {
		lines = append(lines, c.name+" "+c.args)
	}
	slog.Info("Attaching to process", "name", name, "pid", pid)
	output, err := i.runLLDB(pid, lines)
	if err != nil {
		return output, fmt.Errorf("%w%s", err, lldbErrors(output))
	}
	return output, nil
}

// lldbErrors returns what LLDB printed about a failure, to append it to an error.
func lldbErrors(output string) string {
	var b strings.Builder
	for line := range strings.Lines(output) {
		if message, ok := strings.CutPrefix(line, "error: "); ok {
			b.WriteString(": " + strings.TrimSpace(message))
		}
	}
	return b.String()
}

// lldbCommand is a command that the script of the same name adds to LLDB.
type lldbCommand struct{ name, args string }

// withTempDir gives use a directory for files that LLDB and the app write.
func withTempDir(use func(dir string) error) error {
	dir, err := os.MkdirTemp("", "axe-view-*")
	if err != nil {
		return fmt.Errorf("creating temp dir: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			slog.Debug("Failed to remove temp dir", "dir", dir, "err", err)
		}
	}()
	return use(dir)
}

// fetchHierarchy returns all views of the app.
func (i *inspector) fetchHierarchy() (*rawBplistData, error) {
	var data *rawBplistData
	err := withTempDir(func(dir string) error {
		file := filepath.Join(dir, "hierarchy.bplist")
		if _, err := i.run(lldbCommand{"fetch_hierarchy", file}); err != nil {
			return err
		}
		var err error
		data, err = parseBplistFile(file)
		return err
	})
	return data, err
}

// fetchFrontmost returns the view of the frontmost view controller, or all views if that is not
// among them.
func (i *inspector) fetchFrontmost() (*rawBplistData, error) {
	var data *rawBplistData
	err := withTempDir(func(dir string) error {
		file := filepath.Join(dir, "hierarchy.bplist")
		frontmost := filepath.Join(dir, "frontmost.txt")
		_, err := i.run(lldbCommand{"fetch_hierarchy", file}, lldbCommand{"fetch_frontmost_view", frontmost})
		if err != nil {
			return err
		}
		if data, err = parseBplistFile(file); err != nil {
			return err
		}
		address, err := os.ReadFile(frontmost)
		node := findNodeByAddress(data.Views, strings.TrimSpace(string(address)))
		if err != nil || node == nil {
			slog.Warn("Cannot tell which views are frontmost, showing all", "address", string(address), "err", err)
			return nil
		}
		data.Views = []rawViewNode{*node}
		return nil
	})
	return data, err
}

// fetchSwiftUI returns what the SwiftUI view at the address consists of, for ParseSwiftUIJSON.
func (i *inspector) fetchSwiftUI(address string) ([]byte, error) {
	if err := validateAddress(address); err != nil {
		return nil, err
	}
	var data []byte
	err := withTempDir(func(dir string) error {
		file := filepath.Join(dir, "swiftui.json")
		output, err := i.run(lldbCommand{"fetch_swiftui_tree", address + " " + file})
		if err != nil {
			if strings.Contains(output, "SWIFTUI_VIEW_DEBUG_NOT_SET") {
				return fmt.Errorf("SWIFTUI_VIEW_DEBUG=287 is not set in the target process.\n\n" +
					"Launch the app with the environment variable:\n\n" +
					"  export SIMCTL_CHILD_SWIFTUI_VIEW_DEBUG=287\n" +
					"  xcrun simctl terminate booted <BUNDLE_ID>\n" +
					"  xcrun simctl launch booted <BUNDLE_ID>")
			}
			return fmt.Errorf("failed to fetch SwiftUI tree: %w", err)
		}
		if data, err = os.ReadFile(file); err != nil {
			return fmt.Errorf("failed to read SwiftUI JSON: %w", err)
		}
		if message := extractJSONError(data); message != "" {
			return fmt.Errorf("SwiftUI tree error: %s", message)
		}
		return nil
	})
	return data, err
}

// detailOf describes a view. If there is a picture of it, it is saved to a file, which stays.
func (i *inspector) detailOf(node rawViewNode, classmap, demangled map[string]string) UIKitView {
	detail := buildDetailNode(node, classmap, demangled)
	if validatePNG(node.ImageData) {
		path, err := i.saveSnapshot(node)
		if err != nil {
			slog.Warn("Failed to save snapshot", "error", err)
		}
		detail.Snapshot = path
	}
	return detail
}

func (i *inspector) saveSnapshot(node rawViewNode) (string, error) {
	if err := validateAddress(node.Address); err != nil {
		return "", err
	}
	if i.snapshots == "" {
		dir, err := os.MkdirTemp("", "axe-snapshots-*")
		if err != nil {
			return "", err
		}
		i.snapshots = dir
	}
	path := filepath.Join(i.snapshots, fmt.Sprintf("axe_snapshot_%s.png", node.Address))
	if err := os.WriteFile(path, node.ImageData, 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// RunTree fetches the view hierarchy and returns a TreeOutput.
// If frontmost is true, only the frontmost view controller's subtree is returned.
func RunTree(appName string, maxDepth int, frontmost bool, device string) (TreeOutput, error) {
	return newInspector(appName, device).tree(maxDepth, frontmost)
}

func (i *inspector) tree(maxDepth int, frontmost bool) (TreeOutput, error) {
	fetch := i.fetchHierarchy
	if frontmost {
		fetch = i.fetchFrontmost
	}
	data, err := fetch()
	if err != nil {
		return TreeOutput{}, err
	}
	if maxDepth <= 0 {
		maxDepth = -1
	}
	return buildTree(data, maxDepth, i.demangle(collectClassNames(data))), nil
}

// RunDetail fetches the detail for a specific view address.
// swiftUI should be "none", "compact", or "full".
func RunDetail(appName string, address string, swiftUI string, device string) (DetailOutput, error) {
	return newInspector(appName, device).detail(address, swiftUI)
}

func (i *inspector) detail(address, swiftUI string) (DetailOutput, error) {
	data, err := i.fetchHierarchy()
	if err != nil {
		return DetailOutput{}, err
	}
	node := findNodeByAddress(data.Views, address)
	if node == nil {
		return DetailOutput{}, fmt.Errorf("no view found at address %s", address)
	}
	detail := DetailOutput{UIKit: i.detailOf(*node, data.Classmap, i.demangle(collectClassNames(data)))}

	// A separate LLDB session avoids ObjC/Swift language-switch issues within a single session.
	if detail.UIKit.IsHostingView && swiftUI != "none" {
		nodes, err := i.swiftUITree(address, swiftUI == "compact")
		if err != nil {
			fmt.Fprintf(os.Stderr, "\nNote: SwiftUI tree could not be retrieved. _viewDebugData() may not be supported for this view.\n%v\n", err)
		} else if len(nodes) > 0 {
			detail.SwiftUI = &SwiftUIOutput{Tree: nodes}
		}
	}
	return detail, nil
}

func (i *inspector) swiftUITree(address string, compact bool) ([]SwiftUINode, error) {
	data, err := i.fetchSwiftUI(address)
	if err != nil {
		return nil, err
	}
	return ParseSwiftUIJSON(data, compact)
}

// extractJSONError checks if data is a JSON object with an "error" key and returns the message.
func extractJSONError(data []byte) string {
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil {
		return ""
	}
	if msg, ok := obj["error"].(string); ok {
		return msg
	}
	return ""
}
