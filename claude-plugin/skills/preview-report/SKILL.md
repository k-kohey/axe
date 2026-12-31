---
name: preview-report
description: Capture previews of multiple SwiftUI files and generate a visual report. Use when the user wants to see all previews at once, create PR documentation, or batch-check UI across files.
argument-hint: <file1.swift> [file2.swift...]
disable-model-invocation: true
allowed-tools: Bash(axe *), Bash(cat *), Bash(git diff *), Read, Glob, Grep
---

# Batch Preview Report

Capture screenshots of all `#Preview` blocks across multiple SwiftUI files and generate a report.

## Steps

### 1. Determine target files

If `$ARGUMENTS` specifies files, use those directly. `$ARGUMENTS` may contain only View names (e.g. `ContentView`) instead of file paths, so resolve each to a `.swift` path (e.g. `TodoApp/ContentView.swift`) using Glob.

Every file has to contain a `#Preview`. Otherwise the command fails.

If no arguments are provided, axe finds the previews that the uncommitted changes affect.

### 2. Generate the report

With files:

```bash
axe preview report <files> --format md --output <output-dir>
```

Without arguments:

```bash
axe preview report --affected-by HEAD --format md --output <output-dir>
```

If this writes no report, no preview of the app is affected. It leaves out untracked files, and previews in local packages, widgets and other targets. To capture those, name the files.

This generates:
- `axe_swiftui_preview_report.md` — Markdown report with embedded image references
- `axe_swiftui_preview_report_assets/*.png` — Individual preview screenshots

### 3. Display the results

Read the generated Markdown report with the Read tool. Then read each preview image in the assets directory to show them to the user.

### 4. Summarize

Provide a summary of all captured previews, noting:
- Total number of `#Preview` blocks found
- Any previews that failed to capture (and likely reasons from stderr)
- Quick observations about the UI state of each view

## Options

- Use another Git revision for `--affected-by`, such as `origin/main`, to capture the previews that a whole branch affects
- Use `-j <n>` to control parallel simulator count for faster capture
- Use `--reuse-build` to skip rebuilding if no source file has changed since the last build
- Replace `--format md` with `--format html` for an interactive HTML report with lightbox

## Use Cases

- **PR review**: Capture all changed views before creating a pull request
- **Visual regression**: Compare previews across branches
- **Documentation**: Generate a visual catalog of UI components

## Prerequisites

Run this if the command fails because `axe` is not found::

```bash
curl -fsSL https://raw.githubusercontent.com/k-kohey/axe/main/install.sh | sh
```
