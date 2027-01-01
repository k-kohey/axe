package report

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	htmlpkg "html"
	"html/template"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/k-kohey/axe/internal/nethook"
	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/preview/analysis"
	"github.com/k-kohey/axe/internal/preview/build"
	"github.com/k-kohey/axe/internal/procgroup"
	"github.com/k-kohey/axe/internal/storehook"
)

// ReportOptions holds parameters for the preview report command.
type ReportOptions struct {
	AffectedBy, Baseline string
	Files                []string
	Output               string        // directory or file path
	RenderDelay          time.Duration // wait time before screenshot
	Format               string        // png, md, html, or json
	PC                   build.ProjectConfig
	Device               string
	Concurrency          int               // most simulators at once; 0 = auto
	ReuseBuild           bool              // skip xcodebuild and reuse artifacts from a previous build
	NetworkRules         *nethook.Rules    // nil leaves the app's network traffic alone
	StoredValues         *storehook.Values // the app starts with them; nil leaves alone what is stored
	Reuse                *platform.Reuse   // nil starts with fresh simulators and shuts them down
}

const (
	reportFormatJSON = "json"
	reportFormatPNG  = "png"
	reportFormatMD   = "md"
	reportFormatHTML = "html"

	markdownReportFileName = "axe_swiftui_preview_report.md"
	htmlReportFileName     = "axe_swiftui_preview_report.html"
	reportAssetsDirName    = "axe_swiftui_preview_report_assets"
)

// displayTitle returns the title or "(Untitled)" fallback.
func displayTitle(title string) string {
	if title == "" {
		return "(Untitled)"
	}
	return title
}

// escapeMDTableCell escapes characters that would break a Markdown table cell.
func escapeMDTableCell(s string) string {
	s = strings.ReplaceAll(s, "|", "\\|")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

// pluralizeWord returns singular when count is 1, plural otherwise.
func pluralizeWord(count int, singular, plural string) string {
	if count == 1 {
		return singular
	}
	return plural
}

// RunReport captures previews and writes them in the requested output format.
func RunReport(opts ReportOptions) error {
	return run(opts, outside{simulators: prepareSimulators, show: showInBrowser})
}

func run(opts ReportOptions, out outside) error {
	format, err := normalizeReportFormat(opts.Format)
	if err != nil {
		return err
	}
	slog.Info("preview report start", "format", format, "fileCount", len(opts.Files), "output", opts.Output)

	if opts.Baseline != "" && format != reportFormatJSON {
		return fmt.Errorf("--baseline requires --format json")
	}
	if opts.Baseline != "" {
		base, err := os.Stat(opts.Baseline)
		if err != nil {
			return fmt.Errorf("opening baseline: %w", err)
		}
		if output, err := os.Stat(opts.Output); err == nil && os.SameFile(base, output) {
			return fmt.Errorf("--baseline and --output must be different directories")
		}
	}
	opts.Format = format
	var blocks []fileBlocks
	if opts.AffectedBy == "" {
		blocks, err = validateReportFiles(opts.Files)
		if err != nil {
			return err
		}
	}
	dirs, err := build.NewProjectDirs(opts.PC.PrimaryPath())
	if err != nil {
		return fmt.Errorf("resolving build directories: %w", err)
	}
	br := build.NewRunner()
	preparer := build.NewPreparer(opts.PC, dirs, opts.ReuseBuild, br)

	var causes map[string][]string
	if opts.AffectedBy != "" {
		blocks, causes, err = affectedFiles(context.Background(), opts.AffectedBy, opts.PC, dirs, preparer)
		if err != nil {
			return err
		}
		if len(blocks) == 0 && format != reportFormatJSON {
			slog.Info("No affected previews")
			return nil
		}
	}
	ctx, stop := procgroup.NotifyContext(context.Background())
	defer stop()
	return report{opts, blocks, causes, preparer, out}.write(ctx)
}

// report is a report whose previews are known.
type report struct {
	opts     ReportOptions
	blocks   []fileBlocks
	causes   map[string][]string // changed files by source file, nil without AffectedBy
	preparer *build.Preparer
	out      outside
}

func (r report) write(ctx context.Context) error {
	switch r.opts.Format {
	case reportFormatJSON:
		if len(r.blocks) == 0 { // nothing is affected
			path, _, err := prepareReportOutputPaths(r.opts.Output, manifestFile)
			if err != nil {
				return err
			}
			return os.WriteFile(path, []byte("[]\n"), 0o644)
		}
		return r.writeDocument(ctx, manifestFile, func(captures []reportCapture, _ []captureFailure, cwd, _ string) (string, error) {
			base, err := readBaseline(r.opts.Baseline)
			if err != nil {
				return "", err
			}
			return r.manifest(base, captures, cwd)
		})
	case reportFormatMD:
		return r.writeDocument(ctx, markdownReportFileName, renderMarkdownReport)
	case reportFormatHTML:
		return r.writeDocument(ctx, htmlReportFileName, renderHTMLReport)
	default:
		return r.writePictures(ctx)
	}
}

// writePictures writes each picture at once and stops at the first failure.
func (r report) writePictures(ctx context.Context) error {
	output := r.opts.Output
	isDir, err := resolveOutputMode(output, r.blocks)
	if err != nil {
		return err
	}
	dir := output
	if !isDir {
		dir = filepath.Dir(output)
	} else if err := checkOutputCollisions(output, r.blocks); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating output directory: %w", err)
	}

	return r.capture(ctx, func(file string, index int, o outcome) error {
		if o.err != nil {
			return fmt.Errorf("capturing %s preview %d: %w", filepath.Base(file), index, o.err)
		}
		return os.WriteFile(computeOutputPath(output, file, index, isDir), o.png, 0o644)
	}).stopped
}

// writeDocument writes the pictures and a file that lists them. It goes on after a failure.
func (r report) writeDocument(ctx context.Context, name string, render func([]reportCapture, []captureFailure, string, string) (string, error)) error {
	reportPath, assetsDir, err := prepareReportOutputPaths(r.opts.Output, name)
	if err != nil {
		return err
	}

	result := r.capture(ctx, func(string, int, outcome) error { return nil })
	captures, err := writeReportAssets(assetsDir, filepath.Dir(reportPath), result.captures)
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		slog.Warn("failed to get working directory, source paths will use base names", "err", err)
	}
	content, err := render(captures, result.failures, cwd, resolveVersion())
	if err != nil {
		return fmt.Errorf("rendering report: %w", err)
	}
	if err := os.WriteFile(reportPath, []byte(content), 0o644); err != nil {
		return err
	}
	slog.Info("preview report written", "destination", reportPath, "bytes", len(content))
	if name != manifestFile {
		r.out.show(reportPath)
	}

	if len(result.failures) == 0 {
		return nil
	}
	err = fmt.Errorf("%d of %d preview captures failed (report generated with partial results)",
		len(result.failures), len(result.captures)+len(result.failures))
	if result.stopped != nil {
		err = fmt.Errorf("%w: %w", err, result.stopped)
	}
	return err
}

// resolveVersion returns a version string for the report.
// Uses the git commit hash if available, otherwise falls back to a timestamp.
func resolveVersion() string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "rev-parse", "--short", "HEAD").Output()
	if err == nil {
		hash := strings.TrimSpace(string(out))
		if hash != "" {
			return hash
		}
	}
	return time.Now().Format(time.RFC3339)
}

// fileBlocks pairs a source file with its parsed #Preview blocks.
type fileBlocks struct {
	file     string
	previews []analysis.PreviewBlock
}

// validateReportFiles checks that all files are .swift, exist, and contain #Preview blocks.
func validateReportFiles(files []string) ([]fileBlocks, error) {
	var result []fileBlocks
	for _, f := range files {
		if !strings.HasSuffix(f, ".swift") {
			return nil, fmt.Errorf("not a Swift file: %s", f)
		}

		abs, err := filepath.Abs(f)
		if err != nil {
			return nil, fmt.Errorf("resolving path: %w", err)
		}
		if _, err := os.Stat(abs); err != nil {
			return nil, fmt.Errorf("accessing file %s: %w", abs, err)
		}

		blocks, err := analysis.PreviewBlocks(abs)
		if err != nil {
			return nil, fmt.Errorf("parsing %s: %w", filepath.Base(abs), err)
		}
		if len(blocks) == 0 {
			return nil, fmt.Errorf("no #Preview blocks found in %s", filepath.Base(abs))
		}

		result = append(result, fileBlocks{
			file:     abs,
			previews: blocks,
		})
	}
	return result, nil
}

// resolveOutputMode determines whether output is a directory or a single file.
// Returns true if output is a directory, false if a single file.
//
// Priority: if the path already exists as a directory, treat as directory.
// Otherwise, use file extension as heuristic (has extension -> file, no extension -> directory).
func resolveOutputMode(output string, blocks []fileBlocks) (bool, error) {
	totalPreviews := 0
	for _, fb := range blocks {
		totalPreviews += len(fb.previews)
	}

	// If path already exists as a directory, treat as directory regardless of extension.
	if info, err := os.Stat(output); err == nil && info.IsDir() {
		return true, nil
	}

	// If output has a file extension, treat as file path.
	if ext := filepath.Ext(output); ext != "" {
		if totalPreviews > 1 {
			return false, fmt.Errorf("output is a file path but %d previews found; use a directory for multiple previews", totalPreviews)
		}
		return false, nil
	}

	// No extension and not an existing directory -> treat as new directory.
	return true, nil
}

// checkOutputCollisions detects when multiple source files would produce the same
// output file name (e.g. Sources/FooView.swift and Tests/FooView.swift).
func checkOutputCollisions(output string, blocks []fileBlocks) error {
	seen := make(map[string]string) // output path -> source file
	for _, fb := range blocks {
		for i := range len(fb.previews) {
			p := computeOutputPath(output, fb.file, i, true)
			if prev, ok := seen[p]; ok {
				return fmt.Errorf("output collision: %s and %s both map to %s",
					filepath.Base(prev), filepath.Base(fb.file), filepath.Base(p))
			}
			seen[p] = fb.file
		}
	}
	return nil
}

// sourceBaseName returns the file name without directory and extension.
func sourceBaseName(sourceFile string) string {
	return strings.TrimSuffix(filepath.Base(sourceFile), filepath.Ext(sourceFile))
}

// computeOutputPath returns the file path for a screenshot.
func computeOutputPath(output, sourceFile string, index int, isDir bool) string {
	if !isDir {
		return output
	}
	return filepath.Join(output, fmt.Sprintf("%s--preview-%d.png", sourceBaseName(sourceFile), index))
}

func normalizeReportFormat(format string) (string, error) {
	f := strings.ToLower(strings.TrimSpace(format))
	if f == "" {
		f = reportFormatPNG
	}
	switch f {
	case reportFormatPNG, reportFormatMD, reportFormatHTML, reportFormatJSON:
		return f, nil
	default:
		return "", fmt.Errorf("unsupported --format %q (supported: png, md, html, json)", format)
	}
}

// captureGroup groups captures belonging to the same source file.
type captureGroup struct {
	file     string
	captures []reportCapture
}

// groupCapturesByFile groups captures by source file, preserving encounter order.
func groupCapturesByFile(captures []reportCapture) []captureGroup {
	var groups []captureGroup
	index := make(map[string]int)
	for _, c := range captures {
		i, ok := index[c.file]
		if !ok {
			i = len(groups)
			index[c.file] = i
			groups = append(groups, captureGroup{file: c.file})
		}
		groups[i].captures = append(groups[i].captures, c)
	}
	return groups
}

// resolveSourceDisplay returns a display-friendly source path.
// If the file is under cwd, a relative path is returned; otherwise filepath.Base.
func resolveSourceDisplay(file, cwd string) string {
	if cwd != "" {
		if rel, err := filepath.Rel(cwd, file); err == nil && !strings.HasPrefix(rel, "..") {
			return rel
		}
	}
	return filepath.Base(file)
}

// resolveImageSrc returns the image src string for a capture.
// Prefers imageRef (file path) over inline base64 data URI.
func resolveImageSrc(c reportCapture) string {
	if c.imageRef != "" {
		return c.imageRef
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(c.png)
}

func prepareReportOutputPaths(output, reportFileName string) (string, string, error) {
	if strings.TrimSpace(output) == "" {
		return "", "", fmt.Errorf("--output is required for document report formats")
	}
	// Check existing path first: an existing directory (even with dots in name) is valid.
	if info, err := os.Stat(output); err == nil {
		if !info.IsDir() {
			return "", "", fmt.Errorf("--output must be a directory path: %s", output)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", fmt.Errorf("checking output path %s: %w", output, err)
	}
	if err := os.MkdirAll(output, 0o755); err != nil {
		return "", "", fmt.Errorf("creating report output directory: %w", err)
	}
	assetsDir := filepath.Join(output, reportAssetsDirName)
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		return "", "", fmt.Errorf("creating report assets directory: %w", err)
	}
	reportPath := filepath.Join(output, reportFileName)
	return reportPath, assetsDir, nil
}

func writeReportAssets(assetsDir, reportDir string, captures []reportCapture) ([]reportCapture, error) {
	out := make([]reportCapture, len(captures))
	seen := make(map[string]struct{})
	for i, c := range captures {
		assetName := reportAssetName(c.file, c.index)
		if _, exists := seen[assetName]; exists {
			assetName = fmt.Sprintf("%s-%d.png", strings.TrimSuffix(assetName, ".png"), i)
		}
		seen[assetName] = struct{}{}

		assetPath := filepath.Join(assetsDir, assetName)
		if err := os.WriteFile(assetPath, c.png, 0o644); err != nil {
			return nil, fmt.Errorf("writing report asset %s: %w", assetName, err)
		}

		relRef, err := filepath.Rel(reportDir, assetPath)
		if err != nil {
			return nil, fmt.Errorf("computing report asset path: %w", err)
		}

		out[i] = c
		out[i].imageRef = filepath.ToSlash(relRef)
	}

	slog.Info("preview report assets written", "directory", assetsDir, "count", len(captures))
	return out, nil
}

func reportAssetName(sourceFile string, index int) string {
	sum := sha256.Sum256([]byte(sourceFile))
	return fmt.Sprintf("%s--%x--preview-%d.png", sourceBaseName(sourceFile), sum[:4], index)
}

func renderMarkdownReport(captures []reportCapture, failures []captureFailure, cwd, version string) (string, error) {
	const columns = 2

	var b strings.Builder
	b.WriteString("# SwiftUI Preview Report\n\n")

	groups := groupCapturesByFile(captures)

	fmt.Fprintf(&b, "_Generated by `axe preview report --format md`_\n\n")
	fmt.Fprintf(&b, "_%s_\n\n", version)
	fmt.Fprintf(&b, "- Files: **%d**\n", len(groups))
	fmt.Fprintf(&b, "- Previews: **%d**\n\n", len(captures))

	if len(groups) > 0 {
		b.WriteString("## Overview\n\n")
		b.WriteString("| File | Preview Count |\n")
		b.WriteString("| --- | ---: |\n")
		for _, g := range groups {
			fmt.Fprintf(&b, "| `%s` | %d |\n", filepath.Base(g.file), len(g.captures))
		}
		b.WriteString("\n")
	}

	if len(failures) > 0 {
		fmt.Fprintf(&b, "## Failures (%d)\n\n", len(failures))
		b.WriteString("| File | Preview | Error |\n")
		b.WriteString("| --- | ---: | --- |\n")
		for _, f := range failures {
			fmt.Fprintf(&b, "| `%s` | %d — %s | %s |\n",
				filepath.Base(f.file), f.index, escapeMDTableCell(displayTitle(f.title)), escapeMDTableCell(f.err.Error()))
		}
		b.WriteString("\n")
	}

	for _, g := range groups {
		base := filepath.Base(g.file)
		fmt.Fprintf(&b, "## %s (%d %s)\n\n", base, len(g.captures), pluralizeWord(len(g.captures), "preview", "previews"))
		b.WriteString("<table>\n")
		for i, c := range g.captures {
			if i%columns == 0 {
				b.WriteString("<tr>\n")
			}

			title := displayTitle(c.title)
			alt := htmlpkg.EscapeString(fmt.Sprintf("%s preview %d", base, c.index))
			imgSrc := resolveImageSrc(c)
			source := resolveSourceDisplay(c.file, cwd)

			fmt.Fprintf(&b, "<td valign=\"top\" width=\"50%%\" align=\"center\">\n")
			fmt.Fprintf(&b, "<img src=\"%s\" alt=\"%s\" width=\"100%%\" />\n", htmlpkg.EscapeString(imgSrc), alt)
			fmt.Fprintf(&b, "<br/><strong>Preview %d</strong><br/>\n", c.index)
			fmt.Fprintf(&b, "<sub>Title: <code>%s</code></sub><br/>\n", htmlpkg.EscapeString(title))
			fmt.Fprintf(&b, "<sub>Source: <code>%s:%d</code></sub>\n", htmlpkg.EscapeString(source), c.startLine)
			b.WriteString("</td>\n")

			isRowEnd := i%columns == columns-1 || i == len(g.captures)-1
			if isRowEnd {
				if i%columns != columns-1 {
					b.WriteString("<td></td>\n")
				}
				b.WriteString("</tr>\n")
			}
		}
		b.WriteString("</table>\n\n")
		b.WriteString("---\n\n")
	}

	return b.String(), nil
}

// htmlReportData holds the data passed to the HTML report template.
type htmlReportData struct {
	FileCount    int
	PreviewCount int
	Version      string
	Groups       []htmlGroupData
	Failures     []htmlFailureData
}

// htmlFailureData represents a failed preview capture in the HTML report.
type htmlFailureData struct {
	FileName string
	Index    int
	Title    string
	ErrorMsg string
}

// htmlGroupData represents one source file and its preview cards.
type htmlGroupData struct {
	AnchorID     string
	FileName     string
	PreviewCount int
	Cards        []htmlCardData
}

// htmlCardData represents a single preview card.
type htmlCardData struct {
	Index     int
	Title     string
	ImageSrc  template.URL // data: URIs and relative paths are both safe here
	Alt       string
	Source    string
	StartLine int
	Delay     string
}

//go:embed templates/report.html
var htmlReportTmplSource string

var htmlReportTmpl = template.Must(
	template.New("report").Funcs(template.FuncMap{
		"pluralize": pluralizeWord,
	}).Parse(htmlReportTmplSource),
)

func renderHTMLReport(captures []reportCapture, failures []captureFailure, cwd, version string) (string, error) {
	groups := groupCapturesByFile(captures)

	data := htmlReportData{
		FileCount:    len(groups),
		PreviewCount: len(captures),
		Version:      version,
	}
	for i, g := range groups {
		base := filepath.Base(g.file)
		gd := htmlGroupData{
			AnchorID:     fmt.Sprintf("file-%d", i),
			FileName:     base,
			PreviewCount: len(g.captures),
		}
		for j, c := range g.captures {
			gd.Cards = append(gd.Cards, htmlCardData{
				Index:     c.index,
				Title:     displayTitle(c.title),
				ImageSrc:  template.URL(resolveImageSrc(c)), //nolint:gosec // resolveImageSrc returns only our generated data URIs or asset paths
				Alt:       fmt.Sprintf("%s preview %d", base, c.index),
				Source:    resolveSourceDisplay(c.file, cwd),
				StartLine: c.startLine,
				Delay:     fmt.Sprintf("%.2fs", float64(j)*0.08),
			})
		}
		data.Groups = append(data.Groups, gd)
	}
	for _, f := range failures {
		data.Failures = append(data.Failures, htmlFailureData{
			FileName: filepath.Base(f.file),
			Index:    f.index,
			Title:    displayTitle(f.title),
			ErrorMsg: f.err.Error(),
		})
	}

	var b strings.Builder
	if err := htmlReportTmpl.Execute(&b, data); err != nil {
		return "", fmt.Errorf("executing HTML report template: %w", err)
	}
	return b.String(), nil
}
