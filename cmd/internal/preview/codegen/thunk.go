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
	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
)

// thunkFuncMap provides helper functions for thunk templates.
var thunkFuncMap = template.FuncMap{
	// escapeSwiftString escapes backslashes and double quotes for use inside Swift string literals.
	"escapeSwiftString": func(s string) string {
		s = strings.ReplaceAll(s, `\`, `\\`)
		s = strings.ReplaceAll(s, `"`, `\"`)
		return s
	},
	"declaration": declaration,
}

// declaration returns the declaration that replaces m, without its modifiers and its code. It has
// another name than m. Names that need backticks (`default`) keep them around the whole identifier.
func declaration(m analysis.Member) string {
	const prefix = "__preview__"
	name := prefix + m.Name
	if escaped, ok := strings.CutPrefix(m.Name, "`"); ok {
		name = "`" + prefix + escaped
	}
	switch m.Kind {
	case pb.MemberSourceKind_MEMBER_SOURCE_KIND_SUBSCRIPT:
		return "subscript" + m.Signature // in which the parser has renamed a label instead
	case pb.MemberSourceKind_MEMBER_SOURCE_KIND_METHOD:
		return "func " + name + m.Signature
	default:
		return "var " + name + m.Signature
	}
}

// PerFileThunkTmpl generates a per-file thunk that imports only its own source file
// via @_private(sourceFile:). This scoping prevents private type name collisions
// across files because each thunk only sees the private types from its own file.
//
// The import names the file without its directory. That is enough, because it also names the
// module, and the compiler rejects a module that has two files with the same name.
//
// Declarations and bodies are mapped to their original lines, so that compiler errors point
// at the user's code and can be traced back to a member (see CompileError.FailingMembers).
var PerFileThunkTmpl = template.Must(template.New("perFileThunk").Funcs(thunkFuncMap).Parse(
	`@_private(sourceFile: "{{ .FileName | escapeSwiftString }}") import {{ .ModuleName }}
import SwiftUI
{{ range .ExtraImports }}{{ . }}
{{ end }}
{{ $filePath := .AbsPath | escapeSwiftString }}{{ range .Extensions }}{{ with .Context.Attributes }}{{ . }}
{{ end }}{{ if .TypeName }}extension {{ .TypeName }} {{ with .Context.Requirements }}where {{ . }} {{ end }}{
{{ end }}{{ range .Members }}{{ if .Line }}#sourceLocation(file: "{{ $filePath }}", line: {{ .Line }})
{{ end }}    @_dynamicReplacement(for: {{ .Selector }}) {{ with .Modifiers }}{{ . }} {{ end }}private {{ declaration . }} {
{{- range $i, $body := .Bodies }}{{ if $i }}    }{{ end }}{{ with .Accessor }} {{ . }} {{ "{" }}{{ end }}
        #sourceLocation(file: "{{ $filePath }}", line: {{ .Line }})
{{ .Source }}
        #sourceLocation(file: "{{ $filePath }}", line: {{ .EndLine }})
{{ end }}    }{{ with (index .Bodies 0).Accessor }} }{{ end }}
#sourceLocation()
{{ end }}{{ if .TypeName }}}
{{ end }}{{ end }}`))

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
	Extensions   []ThunkExtension
}

// ThunkExtension is one extension in a per-file thunk. A type needs several when its members
// were declared under different constraints or availability. Without TypeName, the members are
// at the top level instead.
type ThunkExtension struct {
	TypeName string
	Context  analysis.ExtensionContext
	Members  []analysis.Member
}

// extensionsFor groups the members of types by the extension they have to be replaced in.
func extensionsFor(types []analysis.TypeInfo) []ThunkExtension {
	var extensions []ThunkExtension
	for _, t := range types {
		position := make(map[analysis.ExtensionContext]int)
		for _, m := range t.Members {
			i, ok := position[m.Context]
			if !ok {
				i = len(extensions)
				position[m.Context] = i
				extensions = append(extensions, ThunkExtension{TypeName: t.Name, Context: m.Context})
			}
			extensions[i].Members = append(extensions[i].Members, m)
		}
	}
	return extensions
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

	perFilePaths := PerFileThunkPaths(files, thunkDir, reloadCounter)
	for i, f := range files {
		if perFilePaths[i] == "" {
			continue // nothing to replace
		}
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

// PerFileThunkPaths returns where GenerateThunks writes the thunk of each file, in the order
// of files. The path is empty for files without members to replace, which get no thunk.
func PerFileThunkPaths(files []analysis.FileThunkData, thunkDir string, reloadCounter int) []string {
	paths := make([]string, len(files))
	// Files of different modules can have the same name. Compare case-insensitively: the default
	// macOS file system would otherwise write ItemView.swift and itemView.swift to the same thunk.
	used := map[string]bool{"_main": true, "_support": true} // see writeMainThunk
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

// GenerateMainOnlyThunk generates the main thunk without per-file dynamic
// replacements. It only shows the given preview, and is used when a preview is captured
// once or when the source does not build.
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
