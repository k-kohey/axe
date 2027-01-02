<p align="center">
  <img src="docs/icon.png" alt="axe" width="128">
</p>

<h1 align="center">axe</h1>

<p align="center">SwiftUI live preview with hot-reload, and view hierarchy inspection, all from the command line.</p>

## Features

### 🖥️ VS Code / Cursor Extension

Open a Swift file with `#Preview` and the preview starts automatically. See [vscode-extension/README.md](vscode-extension/README.md).

axe is a CLI tool for running SwiftUI Previews with hot-reload support.
It works standalone, and also as an HTTP server that you can pair with any frontend.
As a reference implementation, a VS Code / Cursor extension is available:
https://marketplace.visualstudio.com/items?itemName=k-kohey.axe-extension
Multi-simulator management, preview frame streaming, and input forwarding are all handled by axe as the backend.

### 🌐 Preview in the Browser

Without VS Code, open the same preview on a local web page, for example in the browser panel of an AI agent. It follows every edit, takes clicks and text, and you can drag it to any size:

```bash
axe preview serve MyView.swift
```

The same command is the backend for your own client (Emacs, Vim, an AI agent, etc.). It describes its HTTP interface with OpenAPI. See [`axe preview serve`](#axe-preview-serve).

<img src="docs/demo.gif" alt="VS Code Extension demo">

### 🔀 Pull Request Previews with GitHub Actions

See how a pull request changes your UI without checking it out. The axe action posts screenshots as review comments on the diff.

It finds the `#Preview` blocks of the app affected by the changed Swift files, including through their dependencies, and captures them. With `compare-with-base: true` it also captures them at the merge base, posts Before/After screenshots, and comments only on the ones that are new or look different.

<img src="docs/github_actions_demo.png" alt="A review comment from the axe action with Before and After screenshots of the changed preview" width="600">

Add the action to a macOS job of a `pull_request` workflow:

```yaml
- uses: actions/checkout@v4
  with:
    ref: ${{ github.event.pull_request.head.sha }}
    fetch-depth: 0
    persist-credentials: false
- uses: k-kohey/axe@v0.0.18
  with:
    project: App.xcodeproj # or workspace: App.xcworkspace
    scheme: App
```

**[See the full workflow, with permissions and job conditions →](#github-actions)**

### 🤖 AI Agent Coding Support

CLI-first design enables AI agents to operate SwiftUI Previews directly.

Since every operation is available through the CLI, AI agents such as Claude Code can use axe without a GUI. The simulator runs headlessly.
A Claude Code plugin is provided with skills for capturing previews, working on a view with a live preview, and inspecting view hierarchies — all driven autonomously by the agent. Files with multiple `#Preview` blocks are fully supported.

Install the Claude Code plugin:
```bash
# Register the marketplace
claude plugin marketplace add k-kohey/axe

# Install the plugin
claude plugin install axe-preview@axe
```

All features are accessible via the CLI, making it straightforward to capture previews from multiple processes or integrate with CI.

<img src="docs/ai_agent_skill_demo.gif" alt="AI Agent Coding Support demo">

### 📸 Report

Batch-capture screenshots of every `#Preview` block and generate a Storybook-style report.

`axe preview report` captures screenshots of all `#Preview` blocks in the specified Swift files and outputs them as PNG, Markdown, or HTML. Useful for visual review in PRs or automated UI catalog generation. Host the generated HTML to use it as a living storybook.

<img src="docs/report_demo.png" alt="Preview Report demo">

### 🔍 View Hierarchy Inspection

Dump the UIKit/SwiftUI view hierarchy via LLDB, with an interactive TUI browser and per-view PNG snapshots.

Processing images is generally slower than processing text. The `axe view` command provides a text-based alternative for quickly inspecting views or helping AI agents understand view structure.

<img src="docs/inspect_demo.png" alt="View Hierarchy Inspection demo">


## Requirements

- macOS 15 or later (Apple Silicon)
- Xcode (command-line tools), in a [supported version](#supported-versions)

On first use, axe compiles a small helper program, which shows the screen of the simulator and passes touches and keys on to it. It stays in `~/Library/Caches/axe`.

### Supported Versions

| | Supported major versions | As of December 2026 |
|---|---|---|
| Xcode | Latest two | 27, 26 |
| iOS Simulator | Latest three. The oldest is best effort. | 27, 26, 18 (best effort) |

We develop and fix axe for the latest two iOS versions. We expect the oldest one to mostly work, but a problem that occurs only there has low priority and may stay unfixed.

When Apple releases a new major version, the oldest one in each row loses support, and we remove any code that exists only for it.

The iOS row is about the simulator that runs the preview. Your app can have a lower deployment target.

## Install

```bash
curl -fsSL https://raw.githubusercontent.com/k-kohey/axe/main/install.sh | sh
```

Or download a binary from the [Releases](https://github.com/k-kohey/axe/releases) page.

## Quick Start

Create a `.axerc` in your project root so you don't have to pass flags every time:

```
PROJECT=MyApp.xcodeproj
SCHEME=MyApp
```

Then preview any Swift file containing `#Preview`:

```bash
# Oneshot: capture screenshot to stdout
axe preview MyView.swift > screenshot.png

# Watch mode: hot-reload on file changes
axe preview watch MyView.swift
```

## Usage

### `axe preview`

Launch a SwiftUI preview on a headless iOS Simulator.

The `preview` command has several subcommands:

| Command | Description |
|---|---|
| `axe preview <file>` | Oneshot: capture a PNG screenshot to stdout, then exit |
| `axe preview watch <file>` | Watch for file changes and hot-reload |
| `axe preview serve [file]` | Show previews with hot reload in the browser, and to other programs over HTTP |
| `axe preview report` | Capture screenshots of all `#Preview` blocks |
| `axe preview build` | Only build the app for previews, for example to fill the cache |
| `axe preview defaults` | Read and write the UserDefaults of a running preview (see [UserDefaults and Keychain](#userdefaults-and-keychain)) |
| `axe preview keychain` | Read and write the keychain items of a running preview (see [UserDefaults and Keychain](#userdefaults-and-keychain)) |
| `axe preview simulator` | Manage simulators for preview |

#### Oneshot Mode (default)

```bash
axe preview MyView.swift > screenshot.png
axe preview <source-file.swift> [flags]
```

Builds and launches the preview, captures a **PNG screenshot to stdout**, then exits (exit 0 on success, exit 1 on failure).

| Flag | Description |
|---|---|
| `--preview` | Select a `#Preview` block by title or index (e.g. `--preview "Dark Mode"` or `--preview 1`) |
| `--expr` | Show a Swift expression instead of a `#Preview` (see below). Mutually exclusive with `--preview` |
| `--reuse-build` | Skip xcodebuild and reuse previous build artifacts. Apart from the `#Preview` block itself, later changes to the source are not shown |
| `--fresh` | Boot the simulator and install the app even if a previous run left them ready, and shut the simulator down on exit (default in CI, see [Simulator Management](#simulator-management)) |

##### Preview without a `#Preview`

With `--expr`, the source file needs no `#Preview`. Pass a Swift expression that returns a SwiftUI `View`, a `UIView` or a `UIViewController`:

```bash
# A View with arguments
axe preview HogeView.swift --expr 'HogeView(title: "a")' > a.png

# A private type of HogeView.swift, with a constant for its binding
axe preview HogeView.swift --expr 'HogeRow(isOn: .constant(true))' > row.png

# State instead of a constant
axe preview HogeView.swift --expr '@Previewable @State var isOn = true; HogeRow(isOn: $isOn)' > row.png

# Several statements
axe preview HogeView.swift --expr 'let label = UILabel(); label.text = "a"; return label' > label.png
```

- The expression can use the imports and the private types of the source file, and no other private types.
- A view that needs a newer iOS than the app's deployment target and iOS 17 has to be wrapped in `if #available(...)`, as in the app.
- An environment object that the expression does not provide crashes the preview, as it does in the app. Add it with `.environmentObject(...)` or `.environment(...)`.
- `@Previewable` also works in an app whose deployment target is older than iOS 17. The simulator must run iOS 17 or later.
- Only oneshot mode supports `--expr`. `watch`, `serve` and `report` need a `#Preview`.

#### `axe preview watch`

```bash
axe preview watch MyView.swift
axe preview watch <source-file.swift> [flags]
```

Watch the source file for changes and hot-reload the preview. Body-only changes are hot-reloaded without rebuilding; structural changes trigger a full rebuild automatically. When an untracked dependency file changes, axe attempts an incremental reload (adding the file to the tracked set) before falling back to a full rebuild.

Errors do not end the session. When the source does not build, the last successful build stays on screen and the next change to a Swift file retries the build; undoing the change that broke it is enough to continue with hot reload. The VS Code extension and the page of `axe preview serve` show the error below the preview in the meantime. When the preview itself crashes, saving a Swift file shows it again. The extension and the page tell why, unless it crashes later, for example after a tap. Files in folders that you add in the meantime count, too, unless git ignores them. When single members cannot be hot-reloaded, axe lists them and rebuilds the app when you edit them; everything else is still hot-reloaded.

A file that changes during three builds in a row counts as generated by the build. axe names it, and what builds write to it no longer triggers a rebuild. When you save such a file yourself, it counts as edited again. Previewed files always count as edited, so do not preview a file that every build changes.

| Flag | Description |
|---|---|
| `--preview` | Select a `#Preview` block by title or index |
| `--reuse-build` | Start with the app from a previous build instead of building first. The app is still built when there is none, when the source file or a dependency was saved after the build, or when its Index Store is missing |
| `--strict` | Fail instead of excluding code that cannot be hot-reloaded |
| `--headless` | Run without a Simulator window. Xcode 27 has no Simulator app, so there is no window either way; pass a simulator of `xcrun simctl list devices` with `--device` to see it in Device Hub |
| `--max-thunk-files` | Maximum number of tracked files for incremental thunk generation (default `32`, `0` = unlimited) |
| `--pre-thunk-depth` | Dependency depth for initial thunk generation (`0` = target only, `1` = direct deps; default `0`) |
| `--fresh` | Boot the simulator and install the app even if a previous run left them ready, and shut the simulator down on exit (default in CI, see [Simulator Management](#simulator-management)) |

#### `axe preview serve`

```bash
axe preview serve MyView.swift
axe preview serve [source-file.swift] [flags]
```

Show the preview on a local web page, whose address axe prints. Like `watch`, it follows every edit. When the source does not build, the page shows the error below the last preview that worked. Clicks and drags on the preview are touches. What you type goes into the text field that has the focus, also from an input method for Japanese or Chinese, for example. Menus on the page choose another file or device; for another device, the preview starts again, with the same `#Preview`. Without a source file, choose one on the page. Drag an edge or a corner of the device to change its size, and double-click the edge to fit it into the window again.

The preview starts on the simulator that `--device` or `DEVICE` in `.axerc` names, or else on that of `axe preview simulator default`, or on another one like it if that is in use. Without either, it starts on any simulator of the latest iPhone, and for another device that you choose, axe also takes any simulator with that device type and iOS version.

Only this Mac can connect, and websites cannot use the server through your browser or show the page in a frame. The address contains a random part that works like a password. With `--port`, which makes the address predictable, there is none: then any program of any user on this Mac can use the server, and run Swift code as you.

Unless it runs in a terminal, axe ends by itself when nobody uses it anymore:

- after 10 minutes without a client, such as an open page
- after an hour in which nobody has worked with the previews, even if a page is still open. Work is an edit of a Swift file of the project, an input, and every other request except `events`. A build or a request that is still in progress keeps axe running. When axe ends, the page tells why it stands still. To go on, start axe again and open the new address. With the same `--port`, the open page goes on by itself.

##### Other clients

The VS Code / Cursor extension, which shows this page in a tab, and AI agents use the same server. Without a terminal, axe prints one line with its address on stdout:

```json
{"hello":{"protocolVersion":2,"url":"http://127.0.0.1:49415/<random>/"}}
```

`openapi.json` below that address describes all requests. For example, to see what an edit looks like:

```bash
# Show a file, and answer as soon as it is on the screen
curl "${url}previews?wait=600" -d '{"file":"MyView.swift"}'

# After an edit: answer as soon as the simulator shows the code on disk, or with what is wrong
curl "${url}previews/1?wait=120"

# The answer contains deviceSet and deviceUdid, which simctl and similar tools need
xcrun simctl --set "$deviceSet" io "$deviceUdid" screenshot out.png
```

With `"current": true` in the answer, the simulator shows the code on disk. Otherwise `diagnostic` contains the error of the compiler, for example. A program that starts axe for itself should keep `events?owner=true` open: axe ends with that connection, and does not end before for lack of use. The VS Code / Cursor extension does so.

Until version 0.0.18, `serve` exchanged JSON Lines on stdin and stdout instead. Clients for that interface do not work with later versions. Version 0.0.18 of axe also does not work with later versions of the extension.

##### In the Claude desktop app

The [Claude Code plugin](#-ai-agent-coding-support) has a skill that lets Claude start the preview, show it in the browser panel and work with it. To start it yourself from the preview panel instead, add this to `.claude/launch.json` of your project:

```json
{
  "version": "0.0.1",
  "configurations": [
    {
      "name": "swiftui-preview",
      "runtimeExecutable": "axe",
      "runtimeArgs": ["preview", "serve", "--port", "8123"],
      "port": 8123
    }
  ]
}
```

Several sessions and worktrees can use the same configuration. If port 8123 is in use, the app takes another free one and passes it to axe in place of the `8123` after `--port`. Each session then has its own server, and axe chooses another simulator for each, unless `DEVICE` in `.axerc` names one: only one session at a time can use that. To insist on the port, add `"autoPort": false`. Then the second start fails.

The server goes on when Claude has finished its answer. Stop it in the menu "Dev servers" of the browser panel, or leave that to axe, which ends by itself as described above.

| Flag | Description |
|---|---|
| `--port` | Port of the server, which then needs no password (default `0`: any free port) |
| `--strict` | Fail instead of excluding code that cannot be hot-reloaded |
| `--max-thunk-files` | Maximum number of tracked files for incremental thunk generation (default `32`, `0` = unlimited) |
| `--pre-thunk-depth` | Dependency depth for initial thunk generation (`0` = target only, `1` = direct deps; default `0`) |
| `--fresh` | Boot the simulator and install the app even if a previous run left them ready, and shut the simulator down on exit (default in CI, see [Simulator Management](#simulator-management)) |

#### Common Flags

Oneshot mode, `watch`, `serve` and `report` share these flags, except for what the last column says. Other commands only accept what they use.

| Flag | Description | Commands |
|---|---|---|
| `--project` | Path to `.xcodeproj` | also `build` |
| `--workspace` | Path to `.xcworkspace` (mutually exclusive with `--project`) | also `build` |
| `--scheme` | Xcode scheme to build (required) | also `build` |
| `--configuration` | Build configuration (e.g. `Debug`) | also `build` |
| `--build-info` | BuildInfo JSON of an app built by another build system, instead of `--scheme` and `--configuration`. `--project` or `--workspace` then only names the folder of the sources (see [Other Build Systems](#other-build-systems-buildinfo)) | |
| `--network-rules` | JSON file with rules that stub, fail or proxy the app's requests (see [Network Rules](#network-rules)) | |
| `--stored-values` | JSON file with UserDefaults and keychain items that the app starts with, such as a login session (see [UserDefaults and Keychain](#userdefaults-and-keychain)) | |
| `--device` | Simulator UDID to use (searches axe set first, then standard Xcode set). `defaults` and `keychain` use it to choose a running preview | also `defaults` and `keychain` |

When a flag is not specified, axe uses the value in [`.axerc`](#configuration-axerc). For the project, a single `.xcworkspace` or `.xcodeproj` in the current directory comes before `.axerc`.

#### `axe preview report`

Capture `#Preview` blocks as screenshots (`png`), Markdown (`md`), HTML (`html`) or a JSON manifest with PNG assets (`json`).

Use `--affected-by` instead of file arguments to follow the declarations that Swift code
uses, directly or through other files, in the scheme's Index Store. This compares the
current working tree against the given revision and considers tracked Swift files. It only
captures previews in the app's own module, not those in local packages, widgets and other
targets.
If no preview is affected, it succeeds, and only `--format json` writes a report, which is empty.

```bash
axe preview report --affected-by origin/main --format json -o ./report
```

JSON reports write `previews.json` with source lines, image paths and changed
dependencies. Add `--baseline ./previous-report` to list only new or visually
changed previews. Run both reports from corresponding directories in each
checkout. See the [PR workflow](#github-actions) for pairing rules and limitations.

```bash
# Single file → single file
axe preview report Sources/FooView.swift -o screenshot.png

# Multiple files → directory (auto-created)
axe preview report Sources/FooView.swift Sources/BarView.swift -o ./screenshots/

# Markdown report + external PNG assets (directory required)
axe preview report Sources/FooView.swift Sources/BarView.swift --format md -o ./preview-report

# HTML report (responsive, dark-mode, lightbox) + external PNG assets
axe preview report Sources/FooView.swift Sources/BarView.swift --format html -o ./preview-report
```

When `--output` is a directory, screenshots are saved as `<basename>--preview-<index>.png`.
For `--format md` or `--format html`, `--output` must be a directory, and axe writes:
- `axe_swiftui_preview_report.md` (or `.html`)
- `axe_swiftui_preview_report_assets/*.png`
The project build is reused automatically after the first capture.

If a preview cannot be captured, the command fails. `png` stops there. The other formats go on with the remaining previews, and `md` and `html` list the reason for each one that is missing.
A simulator that does not answer for 10 minutes is not used again. If the report goes on, the other simulators capture the remaining files, but not the rest of the file it was busy with.

| Flag | Description |
|---|---|
| `-o`, `--output` | Output path. Required. For `--format png`: directory or file. For the other formats: directory only |
| `--format` | Output format: `png` (default), `md`, `html` or `json` |
| `--wait` | Rendering delay before capture (default `10s`) |
| `-j`, `--concurrency` | Maximum number of simulators that capture files in parallel (default `0` = up to 4, or `1` with `--device`). Several simulators do not use `DEVICE` in `.axerc` |
| `--reuse-build` | Skip xcodebuild and reuse previous build artifacts. Apart from the `#Preview` block itself, later changes to the source are not shown |
| `--affected-by` | Capture the previews affected by changes since a Git revision, instead of file arguments |
| `--baseline` | Directory of an earlier JSON report. Lists only new or visually changed previews (`--format json` only) |
| `--fresh` | On by default: boots the simulator and installs the app again. What earlier runs of the app stored, such as UserDefaults, stays. `--fresh=false` starts sooner by reusing a running simulator (see [Simulator Management](#simulator-management)) |

See [Common Flags](#common-flags) for `--project`, `--scheme`, `--device` and others.

#### Simulator Management

axe manages its own isolated simulator device set, separate from your normal simulators. When `--device` specifies a UDID from the standard Xcode simulator set, axe uses it directly and does **not** shut it down on exit.

Booting a simulator and installing an app on it take most of the time until a preview shows. axe therefore keeps what it can use again:

- After `axe preview`, `watch` or `serve` exits, its simulator keeps running for 10 minutes, and the next run continues with it. axe keeps one such simulator at most and shuts it down when the time is over.
- An app is not installed again if the one on the simulator has exactly the same content.

If a preview does not come up this way, axe installs the app again, restarts the simulator if necessary, and tries once more. The app's data stays on the simulator either way. `--fresh` turns all of this off for a run; it is the default for `axe preview report` and when the `CI` environment variable is set.

```bash
# List managed simulators
axe preview simulator list

# List available device types and runtimes
axe preview simulator list --available

# Add a simulator
axe preview simulator add \
  --device-type com.apple.CoreSimulator.SimDeviceType.iPhone-17-Pro \
  --runtime com.apple.CoreSimulator.SimRuntime.iOS-27-0

# Set the default simulator
axe preview simulator default <udid>

# Remove a simulator, even if it is still running after a preview
axe preview simulator remove <udid>
```

### `axe view`

Inspect the UIKit view hierarchy of a running app on a simulator.

```bash
axe view [0xADDRESS] [flags]
```

The app is the one of `--app` or of `APP_NAME` in `.axerc`. `axe ps` lists the names of the running apps.

The app can also be a preview that `axe preview watch` or `serve` shows. `axe ps` lists previews last, with a bundle ID that starts with `axe.`. If the app runs more than once, `axe view` inspects the one that `axe ps` lists first, so your app takes precedence over its preview. It prints a warning then, except in interactive mode. Choose another simulator with `--simulator`:

```bash
axe ps
axe view --app MyApp --simulator <udid>
```

**Tree mode** (default):

```bash
# Full view hierarchy
axe view --app MyApp

# Frontmost view controller only
axe view --frontmost

# Limit depth
axe view --depth 3
```

**Detail mode** (with address):

```bash
# Detailed info + PNG snapshot for a specific view
axe view 0x10150e5a0

# Include SwiftUI tree
axe view 0x10150e5a0 --swiftui compact
```

**Interactive mode**:

```bash
axe view -i
```

| Flag | Description |
|---|---|
| `--app` | Target app process name (overrides `APP_NAME` in `.axerc`) |
| `--depth` | Maximum tree depth to display (tree mode only) |
| `--frontmost` | Show only the frontmost view controller's subtree (tree mode only) |
| `--swiftui` | SwiftUI tree mode: `none`, `compact`, `full` (detail mode only) |
| `-i`, `--interactive` | Interactive TUI navigation |
| `--simulator` | Target simulator by UDID or name, as `axe ps` lists it |

### Global Flags

| Flag | Description |
|---|---|
| `-v`, `--verbose` | Verbose output |

## GitHub Actions

Axe captures the previews that the changed Swift files affect, including changes to
dependencies of a preview, and posts the images on the changed lines. Asset-only changes
are not detected. Previews outside of the app's own module, such as those in local packages
and widgets, are not captured.

| Input | Description |
|---|---|
| `project`, `workspace`, `scheme` | The app to build. Not needed if configured in `.axerc` |
| `compare-with-base` | Set to `true` to post Before/After images. Default: `false` |

By default, axe builds only the PR head, so it also posts previews that look the same as before.
With `compare-with-base: true`:

- Axe also captures the merge base and skips previews with identical images. It matches previews
  by file, title and occurrence. Dynamic content can cause false positives, and so can
  UserDefaults that the app stored while the merge base was captured.
- The job takes longer, because it builds and captures twice. The second build reuses the first one
  and compiles only what the pull request changes.
- Both revisions must build with the same scheme and relative project path. Axe checks out the merge
  base in the workspace and then switches back. This fails if an earlier step of the job modified a
  file that the pull request also changes.
- The job fails if a preview cannot be captured at the merge base, for example because the pull
  request fixes its crash.
- Axe does not repeat earlier steps for the merge base. If one of them generates the Xcode project,
  the merge base does not build when the pull request adds or removes files that the project lists.
  Submodules stay at the commit of the PR head.

Use the action once per workflow run. A second use, for another scheme, would publish to the same branch.

PNGs remain in Git history on a new `axe-previews/pr-<number>-<run>-<attempt>`
branch per publication. Only capture content suitable for the repository’s audience.

The example skips forks. The job needs write permissions to push the images and to comment.
The action does not pass the token to the build, but code that runs in the build, such as a
package plugin or a macro, could still get hold of it. Only build dependencies you trust, and
keep `persist-credentials: false`: without it, the checkout stores the token where the build can read it.

Specify a [release](https://github.com/k-kohey/axe/releases) from `v0.0.17` onward. The action
installs the CLI of that release. A full commit SHA also works if you need an immutable
reference, but the CLI is then built from source, which takes longer.

The runner must select a [supported Xcode version](#supported-versions). A self-hosted runner
also needs `python3` and the [GitHub CLI](https://cli.github.com). Building the CLI from source needs Go.

With `v0.0.16`, a workflow had one job to capture and another one to post. There is no `mode` input
and no `captured` output anymore: replace both jobs by the one below.

<details>
<summary>Example pull request workflow</summary>

Add this workflow to the app repository. Set the scheme and project
for your app, or omit them if configured in `.axerc`. Use `workspace` in place
of `project` for an Xcode workspace.

```yaml
name: SwiftUI previews
on:
  pull_request:
    paths: ['**/*.swift']
concurrency:
  group: axe-previews-${{ github.event.number }}
  cancel-in-progress: true
jobs:
  previews:
    if: github.event.pull_request.head.repo.full_name == github.repository
    runs-on: macos-latest
    permissions:
      contents: write
      pull-requests: write
    steps:
      - uses: actions/checkout@v4
        with:
          ref: ${{ github.event.pull_request.head.sha }}
          fetch-depth: 0
          persist-credentials: false
      - uses: k-kohey/axe@v0.0.18
        with:
          project: App.xcodeproj
          scheme: App
```

</details>

## VS Code Extension

A VS Code / Cursor extension that runs `axe preview` automatically when you open a Swift file containing `#Preview`.

Download the `.vsix` from the [Releases](https://github.com/k-kohey/axe/releases) page:

- **VS Code**: `code --install-extension axe-extension-<version>.vsix`
- **Cursor**: `Cmd+Shift+P` > "Install from VSIX..."

See [vscode-extension/README.md](vscode-extension/README.md) for configuration and development details.

## Configuration (`.axerc`)

Place a `.axerc` file in your project root. Flags specified on the command line take precedence.

```
PROJECT=MyApp.xcodeproj
SCHEME=MyApp
CONFIGURATION=Debug
DEVICE=<simulator-udid>
NETWORK_RULES=rules.json
STORED_VALUES=signed-in.json
APP_NAME=MyApp
```

`APP_NAME` is the app that `axe view` inspects. `BUILD_INFO` replaces the project and the scheme, unless you pass `--scheme` or `--configuration` (see [Other Build Systems](#other-build-systems-buildinfo)). `NETWORK_RULES` (see [Network Rules](#network-rules)) and `STORED_VALUES` (see [UserDefaults and Keychain](#userdefaults-and-keychain)) are optional and relative to the directory you run axe in.

## Network Rules

A preview often needs data from a server. `--network-rules` answers those requests from a file, without a change to the app's code:

```json
{
  "rules": [
    { "url": "https://api.example.com/users/*", "stub": { "json": { "id": 1, "name": "Hoge" } } },
    { "url": "https://api.example.com/flaky", "fail": "timedOut" },
    { "url": "https://api.example.com/*", "proxy": { "url": "http://127.0.0.1:8080" } }
  ]
}
```

```bash
axe preview MyView.swift --network-rules rules.json
```

Set `NETWORK_RULES=rules.json` in `.axerc` to use the file without the flag.

The first rule that matches a request wins. A request that matches no rule goes to the network as usual. The flag works with every way to render a preview: oneshot, `watch`, `serve` and `report`.

- `watch`, `serve` and the VS Code extension follow the file. When you save it, or a file it names in `bodyFile` or `caFile`, axe relaunches the app with the new rules. It does not build again. If the new content has a mistake, axe prints it and the preview keeps the rules it has.
- The relaunch resets the app's state, such as scroll position and `@State` values.
- The rules cover `URLSession`. They do not cover background sessions, `WKWebView`, `Network.framework` or WebSockets.

See the [nethook README](cmd/internal/nethook/README.md) for every field, HTTPS proxies and the full list of limits.

## UserDefaults and Keychain

Many screens look different after login. `--stored-values` gives the app a login session, or anything else that it reads from UserDefaults or the keychain, from a file:

```json
{
  "defaults": [
    { "key": "hasSeenIntro", "value": true },
    { "key": "user", "type": "data", "valueFile": "user.json" }
  ],
  "keychain": [
    { "service": "com.example.app", "account": "token", "valueFile": "~/.config/example/token.txt" }
  ]
}
```

```bash
axe preview HomeView.swift --stored-values signed-in.json > home.png
```

Set `STORED_VALUES=signed-in.json` in `.axerc` to use the file without the flag. It works with every way to render a preview: oneshot, `watch`, `serve` and `report`. The app has the values before its own code runs, so it also finds them in `App.init` and in singletons.

> [!WARNING]
> Do not commit a file that contains a real token or password. Name a file outside the repository in `valueFile` instead, as above.

| Field | In | Description |
|---|---|---|
| `key` | `defaults` | Required |
| `suite` | `defaults` | Suite or app group. Without it, the app's own defaults |
| `account` | `keychain` | Required |
| `service` | `keychain` | Without it, an item without a service |
| `accessGroup` | `keychain` | Without it, the app's default access group |
| `value` | both | The value in JSON. `null` deletes what is stored |
| `valueFile` | both | File with the value, instead of `value`. `~/` is the home directory, and a relative path starts at the directory of the JSON file. One line break at the end is dropped, except for `data` |
| `type` | both | `defaults`: `string`, `int`, `float`, `bool`, `date` (ISO 8601), `data`, `array` or `dict`. Without it, `value` has its JSON type and `valueFile` is a string. `keychain`: `string` (default) or `data`. `data` in `value` is Base64 |

- **The values stay.** They are in the app's real storage on the simulator, so the next preview of the app on this simulator has them too, also without the file and with `--fresh`. axe only touches the entries that the file lists. To preview the logged-out state, use a second file with `"value": null` for the same entries.
- `watch` and `serve` store the values once, when the preview starts. Later restarts of the app keep what you or the app have changed since.
- If the app cannot store a value, the preview fails and axe names the entry, for example `keychain[0]`. It does not print the value.
- To find out what your app stores, log in once in a running preview and use the `list` commands below.

### Change a running preview

While `axe preview watch`, `serve` or the VS Code extension shows a preview, other commands can change what the app has stored:

```bash
axe preview watch SettingsView.swift       # in one terminal

axe preview defaults set isDarkMode true   # in another one: the preview changes at once
axe preview defaults set userName Hoge --suite group.com.example.app
axe preview defaults get isDarkMode
axe preview defaults list
axe preview defaults delete isDarkMode

axe preview keychain set token --service com.example.app < token.txt
axe preview keychain get token --service com.example.app
axe preview keychain list
axe preview keychain delete token --service com.example.app   # log out
```

These values stay on the simulator too. Use `delete` to get rid of them.

- `defaults set` takes the type from the value: `true` and `false`, numbers, and arrays and objects in JSON syntax. Everything else is a string. `@AppStorage` ignores a value of another type than its own, so pass `--type string` for a string that looks like a number. `--type` takes the types from the table above.
- `@AppStorage` and other observers show a new value at once. A view that reads a value only once needs `--relaunch`, which restarts the app.
- `keychain set` and `delete` always restart the app, because iOS does not tell an app that a keychain item has changed. `--relaunch=false` leaves that out. A restart resets the app's state, such as scroll position and `@State` values.
- `set` takes the value as an argument or from standard input. An argument stays in the shell history and shows up in the list of processes, so pass a real secret as `< token.txt`.
- If a value makes the preview crash, set another one or delete it. The commands start a crashed app again. If the app already crashes in `App.init`, start the preview again with `--stored-values` and `"value": null` for the key.
- With several previews running, pass `--device <UDID>`. Without it the command lists them.

### Limits

- The keychain part covers generic passwords, not internet passwords, certificates or keys. Cookies are not covered either.
- The app has to be built with code signing, as Xcode does it for simulators by default.
- In a preview, the app's bundle identifier starts with `axe.`. An app that uses it as the keychain service has another service here; `keychain list` shows it.
- A new keychain item has the default accessibility (`kSecAttrAccessibleWhenUnlocked`). An app that asks for another one in its query does not find it.

The part that works inside the app does not depend on axe. See the [storehook README](cmd/internal/storehook/README.md) to use it in another tool.

## Other Build Systems (BuildInfo)

Projects built by something other than `xcodebuild` (e.g. Bazel) can describe the build to axe with a BuildInfo JSON file
instead. axe then never runs `xcodebuild`; it compiles preview thunks with the given compiler inputs and launches the
given app. For changes that need a rebuild, build the app yourself. Then start axe again, or use the rebuild button of
the page or the extension. Build the app before you start axe, too: axe cannot tell whether it has the current code.

Point axe at the file with `--build-info <file>` or `BUILD_INFO=<file>` in `.axerc`. `PROJECT`, `WORKSPACE` and `SCHEME` are not needed in this mode.

```json
{
  "schemaVersion": 1,
  "module": "FeatureUI",
  "configuration": "Debug",
  "provider": "bazel",
  "swiftcArguments": ["-module-name", "FeatureUI", "-target", "arm64-apple-ios17.0-simulator", "-swift-version", "6"],
  "sourceFiles": ["/abs/path/FeatureUI/View.swift"],
  "moduleSearchPaths": ["/abs/path/out/FeatureUI"],
  "frameworkSearchPaths": [],
  "indexStorePath": "/abs/path/out/index",
  "transitiveDependencies": [],
  "appBundlePath": "/abs/path/out/MyApp.app",
  "appBundleId": "com.example.MyApp"
}
```

`schemaVersion` (`1`), `appBundlePath` and `appBundleId` (the simulator app that links the module) are required, and `swiftcArguments` must include an iOS simulator `-target`; `module` owns the previewed `sourceFiles`, and the rest is optional. axe reads `-target`, `-swift-version`, `-D`, `-enable-bare-slash-regex` and `-Xcc -fmodule-map-file=` from `swiftcArguments`, and takes `-I` / `-F` paths from `moduleSearchPaths` / `frameworkSearchPaths`. Relative paths (including those in the index store) are resolved against the project root (the directory of `--project`/`--workspace`, or the current directory); absolute paths are used as is. The producer must build the app with `-Xfrontend -enable-implicit-dynamic -Xfrontend -enable-private-imports` on the module, which axe otherwise adds through `xcodebuild`. Read-only build outputs are fine: axe stages a writable copy of the app.

## Known Issues

### Hot Reload (`preview watch`)

- **Stored properties cannot be hot-reloaded**: `let`, `@State`, `@Published` etc. change memory layout and automatically trigger a full rebuild. Computed properties, methods and subscripts are hot-reloaded, and so are functions and computed variables at the top level of a file.
- **Initializers and property observers (`willSet`, `didSet`) are not hot-reloaded**: Editing them triggers a full rebuild. The same applies to operators, to `@inlinable` members, and to members of local packages that contain `#if` in their body or have an `async` closure as their type, because the package can be built with other compiler flags than the app.
- **Some types take hot reload away from the members that use them**: Editing these members triggers a full rebuild, too: those with an opaque type inside of another type (`Group<some View>`), static, generic and top-level ones with an opaque type other than `some View` (`some Shape`), and members of a nested type that use a type of the enclosing one without its prefix (`Tab` instead of `TabBar.Tab`).
- **The compiler cannot replace every member**: It does not tell some overloads apart, for example if they differ only in the constraints of their generic parameters or in the class of a parameter. axe lists such members when it finds them, and rebuilds the app when you edit them.
- **Values that are computed only once stay the same**: After an edit of `makeTheme()`, a `static let theme = makeTheme()` keeps the value that it has until the app is launched again.
- **Without the Index Store, only direct (1-level) dependencies are watched**: Transitive dependency detection relies on the Index Store that `xcodebuild` generates. If the Index Store is unavailable (e.g. before the first build or after deleting DerivedData), axe falls back to 1-level resolution — changes to indirect dependencies will not trigger hot-reload until the next build regenerates the Index Store.
- **Some dependencies are not watched**: axe finds the files that a preview depends on by what the code uses: types, members of extensions, including those of `extension View` or `extension Color`, and functions, variables and type aliases at the top level of a file. It misses conformances that you add to types from outside of the project: `ForEach(["a"])` needs the `id` of your `extension String: Identifiable`, but does not name it. An edit of such code is only shown after the next full rebuild. Restart axe without `--reuse-build`, or use the rebuild button of the page or the extension, to see it at once.
- **Folders that have no Swift file when axe starts are not watched**: If you add the first one to such a folder, or to a new folder in it, restart axe to have its changes shown. Other folders that you create while axe is running are watched. If such a folder has more than 1,000 files and none of them is a Swift file, only the folders that it already contains are.
- **Code that an edit uses for the first time is not watched yet**: axe looks for the dependencies of a preview when it builds the app. If you hot-reload an edit that uses code from another file for the first time, edits of that file are only shown after the next full rebuild. Requests to `axe preview serve` with `wait` do notice them, and rebuild the app.

### Source Parsing

- **Syntax that is newer than axe can hide code**: axe reads your files with its own parser, which knows the syntax of Swift up to version 6.4. If it does not understand a line in code that compiles, axe prints a warning with that line. It can then miss some of the code: it does not find a `#Preview`, or edits rebuild the app instead of being hot-reloaded. Look for an update of axe in this case.
- **Indirect conformance to `View` is not detected**: axe recognizes `struct Foo: View` and `extension Foo: View`, in any file of the project, but not `struct Foo: MyProtocol` where `MyProtocol: View`. Previews work anyway. Only the error for a file that has lost its last `#Preview` can then wrongly say that the file has no `View`.

### Preview Macro

- **`#Preview(traits:)` traits are ignored**: The preview itself is shown, but `.landscapeLeft`, `.sizeThatFitsLayout` etc. have no effect. `.modifier(...)` is not applied either; axe prints a warning, because the content may depend on it.
- **`PreviewProvider`, widget previews and `#Preview(arguments:)` are not supported**.

### Platform

- **Apple Silicon only**: The preview compiler targets `arm64` exclusively.

## Contributing

Contributions are welcome! Bug reports, feature requests, and pull requests are all appreciated.

```bash
mise install   # Set up dependencies
mise run test  # Run tests
mise run check # Lint
mise run test:e2e # Test hot reload in a real simulator (needs Xcode)
```

Running `mise install` sets up the full development environment.
