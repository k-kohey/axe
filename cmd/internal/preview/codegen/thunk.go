package codegen

import (
	_ "embed"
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
}

// PerFileThunkTmpl generates a per-file thunk that imports only its own source file
// via @_private(sourceFile:). This scoping prevents private type name collisions
// across files because each thunk only sees the private types from its own file.
var PerFileThunkTmpl = template.Must(template.New("perFileThunk").Funcs(thunkFuncMap).Parse(
	`@_private(sourceFile: "{{ .FileName | escapeSwiftString }}") import {{ .ModuleName }}
import SwiftUI
{{ range .ExtraImports }}{{ . }}
{{ end }}
{{ $filePath := .AbsPath }}{{ range .Types }}extension {{ .Name }} {
{{ range .Properties }}    @_dynamicReplacement(for: {{ .Name }}) private var __preview__{{ .Name }}: {{ .TypeExpr }} {
        #sourceLocation(file: "{{ $filePath | escapeSwiftString }}", line: {{ .BodyLine }})
{{ .Source }}
        #sourceLocation()
    }
{{ end }}{{ range .Methods }}    @_dynamicReplacement(for: {{ .Selector }})
    private func __preview__{{ .Name }}{{ .Signature }} {
        #sourceLocation(file: "{{ $filePath | escapeSwiftString }}", line: {{ .BodyLine }})
{{ .Source }}
        #sourceLocation()
    }
{{ end }}}
{{ end }}`))

// MainThunkTmpl generates the main thunk, which holds the selected #Preview as the user
// wrote it. The compiler expands it, so everything the macro accepts works here too.
// previewSupportSource is compiled next to it and shows the result.
//
// It uses @_private(sourceFile:) import for the target file so that the #Preview can
// reference private/fileprivate types defined in that file.
var MainThunkTmpl = template.Must(template.New("mainThunk").Funcs(thunkFuncMap).Parse(
	`import SwiftUI
{{ range .ExtraImports }}{{ . }}
{{ end }}@_private(sourceFile: "{{ .TargetFileName | escapeSwiftString }}") import {{ .ModuleName }}

#sourceLocation(file: "{{ .TargetFilePath | escapeSwiftString }}", line: {{ .Preview.StartLine }})
{{ .Preview.Source }}
#sourceLocation()
`))

// previewSupportSource finds the compiled #Preview of the main thunk and shows it when
// the loader calls axe_preview_refresh.
//
//go:embed thunk_source/preview_support.swift
var previewSupportSource string

// PerFileThunkData holds the data used to render a per-file thunk template.
type PerFileThunkData struct {
	FileName     string
	AbsPath      string
	ModuleName   string
	ExtraImports []string
	Types        []analysis.TypeInfo
}

// MainThunkData holds the data used to render the main thunk template.
type MainThunkData struct {
	ModuleName     string
	TargetFilePath string   // path of the previewed source file
	TargetFileName string   // its base name (e.g. "ContentView.swift")
	ExtraImports   []string // imports from the target source file (e.g. "import DSTheme")
	Preview        analysis.PreviewBlock
}

// GenerateThunks generates per-file thunks and a main thunk.
// Each per-file thunk has its own @_private(sourceFile:) import, so private types
// from different files never collide. The main thunk contains the #Preview.
//
// Returns the list of all generated thunk paths (per-file + main + preview support).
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

	// Track basename usage to handle duplicate file names.
	baseNameCount := make(map[string]int)
	for _, f := range files {
		base := strings.TrimSuffix(filepath.Base(f.AbsPath), filepath.Ext(f.AbsPath))
		baseNameCount[base]++
	}
	for base, count := range baseNameCount {
		if count > 1 {
			slog.Warn("Duplicate Swift basenames detected; @_private(sourceFile:) may bind ambiguously", "basename", base, "count", count)
		}
	}
	baseNameSeen := make(map[string]int)

	// Generate per-file thunks.
	for _, f := range files {
		base := strings.TrimSuffix(filepath.Base(f.AbsPath), filepath.Ext(f.AbsPath))

		// Handle duplicate basenames by appending an index.
		fileName := base
		if baseNameCount[base] > 1 {
			idx := baseNameSeen[base]
			baseNameSeen[base]++
			if idx > 0 {
				fileName = fmt.Sprintf("%s_%d", base, idx)
			}
		}

		thunkFileName := fmt.Sprintf("thunk_%d_%s.swift", reloadCounter, fileName)
		thunkPath := filepath.Join(thunkDir, thunkFileName)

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
			Types:        f.Types,
		}

		if err := writeTemplate(thunkPath, PerFileThunkTmpl, td); err != nil {
			return nil, fmt.Errorf("generating per-file thunk for %s: %w", f.FileName, err)
		}

		thunkPaths = append(thunkPaths, thunkPath)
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

	preview, err := analysis.FindPreview(targetSourceFile, previewSelector)
	if err != nil {
		return nil, err
	}
	mainPaths, err := writeMainThunk(thunkDir, moduleName, targetSourceFile, preview, mergedImports, reloadCounter)
	if err != nil {
		return nil, err
	}
	thunkPaths = append(thunkPaths, mainPaths...)

	slog.Debug("Generated thunks", "count", len(thunkPaths), "files", len(files))
	return thunkPaths, nil
}

// GenerateMainOnlyThunk generates the main thunk without per-file dynamic
// replacements. This is the "degraded" / "lightweight" thunk that only shows the
// given preview. It is used when full thunk compilation fails or is not requested.
//
// Returns the list of generated thunk paths (main + preview support).
func GenerateMainOnlyThunk(
	moduleName string,
	thunkDir string,
	targetSourceFile string,
	preview analysis.PreviewBlock,
	imports []string,
	reloadCounter int,
) ([]string, error) {
	if err := os.MkdirAll(thunkDir, 0o755); err != nil {
		return nil, fmt.Errorf("creating thunk dir: %w", err)
	}

	cleanOldThunkFiles(thunkDir, reloadCounter)

	return writeMainThunk(thunkDir, moduleName, targetSourceFile, preview, imports, reloadCounter)
}

// writeMainThunk writes the main thunk for a preview that can use the private types of
// sourceFile, and the support code that shows it.
func writeMainThunk(
	thunkDir, moduleName, sourceFile string,
	preview analysis.PreviewBlock,
	imports []string,
	reloadCounter int,
) ([]string, error) {
	mainPath := filepath.Join(thunkDir, fmt.Sprintf("thunk_%d__main.swift", reloadCounter))
	if err := writeTemplate(mainPath, MainThunkTmpl, MainThunkData{
		ModuleName:     moduleName,
		TargetFilePath: sourceFile,
		TargetFileName: filepath.Base(sourceFile),
		ExtraImports:   imports,
		Preview:        preview,
	}); err != nil {
		return nil, fmt.Errorf("generating main thunk: %w", err)
	}

	supportPath := filepath.Join(thunkDir, fmt.Sprintf("thunk_%d__support.swift", reloadCounter))
	if err := os.WriteFile(supportPath, []byte(previewSupportSource), 0o600); err != nil {
		return nil, fmt.Errorf("writing preview support: %w", err)
	}
	return []string{mainPath, supportPath}, nil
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
