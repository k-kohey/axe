package codegen

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/k-kohey/axe/internal/preview/analysis"
)

// thunkFuncMap provides helper functions for thunk templates.
var thunkFuncMap = template.FuncMap{
	// escapeSwiftString escapes backslashes and double quotes for use inside Swift string literals.
	"escapeSwiftString": func(s string) string {
		s = strings.ReplaceAll(s, `\`, `\\`)
		s = strings.ReplaceAll(s, `"`, `\"`)
		return s
	},
	"replacementName": replacementName,
}

// replacementName names the declaration that replaces member. Names that need backticks
// (`default`) keep them around the whole identifier.
func replacementName(member string) string {
	const prefix = "__preview__"
	if escaped, ok := strings.CutPrefix(member, "`"); ok {
		return "`" + prefix + escaped
	}
	return prefix + member
}

// PerFileThunkTmpl generates a per-file thunk that imports only its own source file
// via @_private(sourceFile:). This scoping prevents private type name collisions
// across files because each thunk only sees the private types from its own file.
//
// Declarations and bodies are mapped to their original lines, so that compiler errors point
// at the user's code and can be traced back to a member (see CompileError.FailingMembers).
var PerFileThunkTmpl = template.Must(template.New("perFileThunk").Funcs(thunkFuncMap).Parse(
	`@_private(sourceFile: "{{ .FileName | escapeSwiftString }}") import {{ .ModuleName }}
import SwiftUI
{{ range .ExtraImports }}{{ . }}
{{ end }}
{{ $filePath := .AbsPath }}{{ range .Extensions }}{{ with .Context.Attributes }}{{ . }}
{{ end }}extension {{ .TypeName }} {{ with .Context.Requirements }}where {{ . }} {{ end }}{
{{ range .Properties }}{{ if .Line }}#sourceLocation(file: "{{ $filePath | escapeSwiftString }}", line: {{ .Line }})
{{ end }}    @_dynamicReplacement(for: {{ .Name }}) {{ with .Modifiers }}{{ . }} {{ end }}private var {{ .Name | replacementName }}: {{ .TypeExpr }} {
        #sourceLocation(file: "{{ $filePath | escapeSwiftString }}", line: {{ .BodyLine }})
{{ .Source }}
    }
#sourceLocation()
{{ end }}{{ range .Methods }}{{ if .Line }}#sourceLocation(file: "{{ $filePath | escapeSwiftString }}", line: {{ .Line }})
{{ end }}    @_dynamicReplacement(for: {{ .Selector }}) {{ with .Modifiers }}{{ . }} {{ end }}private func {{ .Name | replacementName }}{{ .Signature }} {
        #sourceLocation(file: "{{ $filePath | escapeSwiftString }}", line: {{ .BodyLine }})
{{ .Source }}
    }
#sourceLocation()
{{ end }}}
{{ end }}`))

// MainThunkTmpl generates the main thunk containing the preview wrapper and
// refresh entry point. It uses @_private(sourceFile:) import for the target file
// so that #Preview blocks can reference private/fileprivate types defined in
// that file.
var MainThunkTmpl = template.Must(template.New("mainThunk").Funcs(thunkFuncMap).Parse(
	`import SwiftUI
{{ range .ExtraImports }}{{ . }}
{{ end }}{{ if .HasPreview }}
@_private(sourceFile: "{{ .TargetFileName | escapeSwiftString }}") import {{ .ModuleName }}

struct _AxePreviewWrapper: View {
{{ range .PreviewProps }}    {{ .Source }}
{{ end }}
    var body: some View {
{{ .PreviewBody }}
    }
}
{{ end }}
import UIKit

@_cdecl("axe_preview_refresh")
public func _axePreviewRefresh() {
{{ if .HasPreview }}
    let hc = UIHostingController(rootView: AnyView(_AxePreviewWrapper()))
    for scene in UIApplication.shared.connectedScenes {
        guard let ws = scene as? UIWindowScene else { continue }
        guard let window = ws.windows.first else { continue }
        window.rootViewController = hc
        window.makeKeyAndVisible()
        break
    }
{{ end }}
}
`))

// PerFileThunkData holds the data used to render a per-file thunk template.
type PerFileThunkData struct {
	FileName     string
	AbsPath      string
	ModuleName   string
	ExtraImports []string
	Extensions   []ThunkExtension
}

// ThunkExtension is one extension in a per-file thunk. A type needs several when its members
// were declared under different constraints or availability.
type ThunkExtension struct {
	TypeName   string
	Context    analysis.ExtensionContext
	Properties []analysis.PropertyInfo
	Methods    []analysis.MethodInfo
}

// extensionsFor groups the members of types by the extension they have to be replaced in.
func extensionsFor(types []analysis.TypeInfo) []ThunkExtension {
	var extensions []ThunkExtension
	for _, t := range types {
		position := make(map[analysis.ExtensionContext]int)
		extension := func(c analysis.ExtensionContext) *ThunkExtension {
			i, ok := position[c]
			if !ok {
				i = len(extensions)
				position[c] = i
				extensions = append(extensions, ThunkExtension{TypeName: t.Name, Context: c})
			}
			return &extensions[i]
		}
		for _, p := range t.Properties {
			e := extension(p.Context)
			e.Properties = append(e.Properties, p)
		}
		for _, m := range t.Methods {
			e := extension(m.Context)
			e.Methods = append(e.Methods, m)
		}
	}
	return extensions
}

// MainThunkData holds the data used to render the main thunk template.
type MainThunkData struct {
	ModuleName     string
	TargetFileName string   // base name of the target source file (e.g. "ContentView.swift")
	ExtraImports   []string // imports from the target source file (e.g. "import DSTheme")
	HasPreview     bool
	PreviewProps   []analysis.PreviewableProperty
	PreviewBody    string
}

// GenerateThunks generates per-file thunks and a main thunk.
// Each per-file thunk has its own @_private(sourceFile:) import, so private types
// from different files never collide. The main thunk contains the preview wrapper
// and refresh entry point.
//
// Returns the list of all generated thunk paths (per-file + main).
func GenerateThunks(
	files []analysis.FileThunkData,
	moduleName string,
	thunkDir string,
	previewSelector string,
	targetSourceFile string,
	reloadCounter int,
) (thunkPaths []string, retErr error) {
	slog.Debug("Generating per-file thunks")

	if err := os.MkdirAll(thunkDir, 0o755); err != nil {
		return nil, fmt.Errorf("creating thunk dir: %w", err)
	}

	// Clean up old thunk files from the current cycle prefix.
	cleanOldThunkFiles(thunkDir, reloadCounter)

	perFilePaths := PerFileThunkPaths(files, thunkDir, reloadCounter)
	var generated []string
	for i, f := range files {
		if perFilePaths[i] == "" {
			continue // nothing to replace
		}
		if HasBaseNameCollision(f.AbsPath, generated) {
			slog.Warn("Duplicate Swift basenames detected; @_private(sourceFile:) may bind ambiguously", "file", f.AbsPath)
		}
		generated = append(generated, f.AbsPath)

		// Use per-file module name from index store if available.
		// Falls back to the main module name when the file's module is unknown
		// (e.g. index store not loaded or file not in index store).
		fileModuleName := f.ModuleName
		if fileModuleName == "" {
			fileModuleName = moduleName
		}

		td := PerFileThunkData{
			FileName:     f.FileName,
			AbsPath:      f.AbsPath,
			ModuleName:   fileModuleName,
			ExtraImports: f.Imports,
			Extensions:   extensionsFor(f.Types),
		}

		if err := writeTemplate(perFilePaths[i], PerFileThunkTmpl, td); err != nil {
			return nil, fmt.Errorf("generating per-file thunk for %s: %w", f.FileName, err)
		}

		thunkPaths = append(thunkPaths, perFilePaths[i])
	}

	// Collect imports from all files because the preview body may reference
	// symbols that are only imported in dependency files.
	seenImports := make(map[string]struct{})
	var mergedImports []string
	for _, f := range files {
		for _, imp := range f.Imports {
			if _, exists := seenImports[imp]; exists {
				continue
			}
			seenImports[imp] = struct{}{}
			mergedImports = append(mergedImports, imp)
		}
	}

	// Build main thunk data.
	mtd := MainThunkData{
		ModuleName:     moduleName,
		TargetFileName: filepath.Base(targetSourceFile),
		ExtraImports:   mergedImports,
	}

	if err := resolvePreview(&mtd, targetSourceFile, previewSelector); err != nil {
		return nil, err
	}

	mainThunkPath := filepath.Join(thunkDir, fmt.Sprintf("thunk_%d__main.swift", reloadCounter))
	if err := writeTemplate(mainThunkPath, MainThunkTmpl, mtd); err != nil {
		return nil, fmt.Errorf("generating main thunk: %w", err)
	}
	thunkPaths = append(thunkPaths, mainThunkPath)

	slog.Debug("Generated thunks", "count", len(thunkPaths), "files", len(files))
	return thunkPaths, nil
}

// PerFileThunkPaths returns where GenerateThunks writes the thunk of each file, in the order
// of files. The path is empty for files without members to replace, which get no thunk.
func PerFileThunkPaths(files []analysis.FileThunkData, thunkDir string, reloadCounter int) []string {
	paths := make([]string, len(files))
	// Compare case-insensitively: the default macOS file system would otherwise write
	// ItemView.swift and itemView.swift to the same thunk file.
	used := make(map[string]bool)
	for i, f := range files {
		if len(f.Types) == 0 {
			continue
		}
		base := strings.TrimSuffix(filepath.Base(f.AbsPath), filepath.Ext(f.AbsPath))
		name := base
		for n := 1; used[strings.ToLower(name)]; n++ {
			name = fmt.Sprintf("%s_%d", base, n)
		}
		used[strings.ToLower(name)] = true
		paths[i] = filepath.Join(thunkDir, fmt.Sprintf("thunk_%d_%s.swift", reloadCounter, name))
	}
	return paths
}

// GenerateMainOnlyThunk generates a single main thunk file without per-file
// dynamic replacements. It only contains the preview wrapper and refresh entry
// point, and is used when a preview is captured once.
//
// Returns the list of generated thunk paths (always a single main thunk).
func GenerateMainOnlyThunk(
	moduleName string,
	thunkDir string,
	targetSourceFile string,
	previewSelector string,
	imports []string,
	reloadCounter int,
) ([]string, error) {
	if err := os.MkdirAll(thunkDir, 0o755); err != nil {
		return nil, fmt.Errorf("creating thunk dir: %w", err)
	}

	cleanOldThunkFiles(thunkDir, reloadCounter)

	mtd := MainThunkData{
		ModuleName:     moduleName,
		TargetFileName: filepath.Base(targetSourceFile),
		ExtraImports:   imports,
	}

	if err := resolvePreview(&mtd, targetSourceFile, previewSelector); err != nil {
		return nil, err
	}

	mainThunkPath := filepath.Join(thunkDir, fmt.Sprintf("thunk_%d__main.swift", reloadCounter))
	if err := writeTemplate(mainThunkPath, MainThunkTmpl, mtd); err != nil {
		return nil, fmt.Errorf("generating main-only thunk: %w", err)
	}

	slog.Debug("Generated main-only thunk", "path", mainThunkPath)
	return []string{mainThunkPath}, nil
}

// resolvePreview parses #Preview blocks from targetSourceFile and populates
// the preview-related fields on mtd. If no previews are found, mtd is unchanged.
func resolvePreview(mtd *MainThunkData, targetSourceFile, previewSelector string) error {
	previews, err := analysis.PreviewBlocks(targetSourceFile)
	if err != nil {
		slog.Warn("Failed to parse #Preview blocks", "err", err)
	}
	if len(previews) > 0 {
		selected, err := analysis.SelectPreview(previews, previewSelector)
		if err != nil {
			return err
		}
		tp := analysis.TransformPreviewBlock(selected)
		mtd.HasPreview = true
		mtd.PreviewProps = tp.Properties
		mtd.PreviewBody = tp.BodySource
	}
	return nil
}

// HasBaseNameCollision reports whether newFile's basename (without extension,
// case-insensitive) collides with any file in existingFiles.
// If newFile is the same path as an existing file, it is not considered a collision.
func HasBaseNameCollision(newFile string, existingFiles []string) bool {
	newBase := strings.ToLower(strings.TrimSuffix(filepath.Base(newFile), filepath.Ext(newFile)))
	newClean := filepath.Clean(newFile)
	for _, f := range existingFiles {
		if filepath.Clean(f) == newClean {
			continue // same file, not a collision
		}
		base := strings.ToLower(strings.TrimSuffix(filepath.Base(f), filepath.Ext(f)))
		if base == newBase {
			return true
		}
	}
	return false
}

// writeTemplate renders a template to a file.
func writeTemplate(path string, tmpl *template.Template, data any) (retErr error) {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("creating file: %w", err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && retErr == nil {
			retErr = fmt.Errorf("closing file: %w", cerr)
		}
	}()

	if err := tmpl.Execute(f, data); err != nil {
		return fmt.Errorf("executing template: %w", err)
	}
	return nil
}

// cleanOldThunkFiles removes thunk Swift files from a previous cycle.
func cleanOldThunkFiles(thunkDir string, currentCounter int) {
	pattern := filepath.Join(thunkDir, fmt.Sprintf("thunk_%d_*.swift", currentCounter))
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return
	}
	for _, m := range matches {
		if err := os.Remove(m); err == nil {
			slog.Debug("Cleaned old thunk file", "path", m)
		}
	}
}
