---
name: preview
description: Capture screenshots of SwiftUI previews using axe CLI, of one View, of several files, or of all previews that a change affects, also as a Markdown or HTML report. Use when the user wants to see the current appearance of a SwiftUI View, check layout, get a UI review, match a View to a design image, verify changes visually, or show them in a pull request.
argument-hint: '[<file.swift>...] [--preview <title|index>] [--expr <swift expression>] [--reuse-build] [--wait <duration>]'
allowed-tools: Bash(axe *), Bash(cat *), Read
---

# SwiftUI Preview Capture

Capture a screenshot of a SwiftUI View's `#Preview` block using `axe preview`, or `axe preview report` for several previews at once.

To check a View after each of several edits, to tap or type in it, or to let the user watch, use the skill `live-preview` instead.

## Steps

1. Resolve `$ARGUMENTS` to a `.swift` file path. `$ARGUMENTS` may contain only a View name (e.g. `ContentView`), so use Glob to find the actual path (e.g. `TodoApp/ContentView.swift`).

2. Run `axe preview` to capture the first `#Preview` of the file:

```bash
axe preview <path/to/File.swift> > <output.png>
```

   - If the file contains multiple `#Preview` blocks, select one with `--preview <title|index>`.
   - If the file has no `#Preview`, or you need other arguments than its `#Preview` uses, pass a Swift expression with `--expr` instead of adding a `#Preview` just for the capture. Use realistic sample values, or the texts and values of the design image if there is one:

```bash
axe preview <path/to/File.swift> --expr 'HogeView(title: "a", isOn: .constant(true))' > <output.png>
axe preview <path/to/File.swift> --expr '@Previewable @State var isOn = true; HogeView(title: "a", isOn: $isOn)' > <output.png>
```

3. Display the captured image using the Read tool, and describe what you see in the preview to the user.

### When to use `axe preview report`

`axe preview` keeps the simulator running for the next capture. It captures as soon as the screen stops changing, after 3 seconds at the latest. `axe preview report` waits a fixed time (`--wait`, default 10s) before each capture. Use it in these cases:

- The View needs longer than 3 seconds, for example because it loads data.
- You need all `#Preview` blocks of one or more files. Each file has to contain one, or the command fails. `--output` must be a directory then, and each screenshot is saved as `<basename>--preview-<index>.png`.

```bash
axe preview report <path/to/File.swift> --fresh=false --output <output.png>
axe preview report <path/to/File.swift> --fresh=false --output <directory>/
```

- You want the previews that a change affects. Instead of files, `--affected-by` takes a Git revision: `HEAD` for the uncommitted changes, or for example `origin/main` for a branch. If nothing is written, the change affects no preview of the app. Untracked files, and previews in local packages, widgets and other targets are left out, so name those files instead.
- You want a report to share. `--format md` writes `axe_swiftui_preview_report.md` with the screenshots in `axe_swiftui_preview_report_assets/`, and `--format html` a page to browse them.

```bash
axe preview report --affected-by HEAD --format md --output <directory>/
```

`-j <n>` captures on several simulators at the same time.

## Options

- `--wait <duration>` — Rendering delay before screenshot capture (default 10s, `report` only). Reduce for simple views, increase for complex ones.
- `--reuse-build` — Skip xcodebuild and reuse artifacts from a previous build. Useful when capturing multiple previews in succession. Do not use it after the source has changed: apart from the `#Preview` block itself, it shows the code of the previous build.
- `--preview <title|index>` — Select a specific preview by title or index (oneshot only).
- `--expr <swift expression>` — Show a SwiftUI `View`, `UIView` or `UIViewController` without a `#Preview` (oneshot only, not together with `--preview`). The expression can use the imports and the private types of the source file. Use `.constant(...)` for a binding, or `@Previewable @State` if the view has to change the value. The app may target an iOS version older than 17. Provide every environment object that the view reads, or the preview crashes as the app would.
- `--network-rules <file.json>` — Stub, fail or proxy the app's `URLSession` requests. See "Network Rules" below.
- `--stored-values <file.json>` — Store UserDefaults and keychain items before the app's code runs. Use it when the View needs a login session or other stored state. See "Stored Values" below.

## Network Rules

The state of a server can also be changed from outside, without touching the app's code. That can help if the View shows a spinner or an error because it loads data, or to see an empty list, a slow answer or a failure. The rules are in a JSON file:

```json
{
  "rules": [
    { "url": "https://api.example.com/users/*", "stub": { "json": { "id": 1, "name": "Hoge" } } },
    { "url": "https://api.example.com/items", "stub": { "status": 500, "delayMs": 300 } },
    { "url": "https://api.example.com/flaky", "fail": "timedOut" },
    { "url": "https://api.example.com/*", "proxy": { "url": "http://127.0.0.1:8080" } }
  ]
}
```

The first rule that matches wins, and other requests go to the network as usual. `stub` also takes `headers`, and `body` or `bodyFile` instead of `json`. `fail` can be `notConnectedToInternet`, `timedOut` or `cannotConnectToHost`. Only `URLSession` is covered, not background sessions, `WKWebView`, `Network.framework` or WebSockets.

## Stored Values

When the View depends on UserDefaults (`@AppStorage`) or on the keychain, for example because it shows a login screen instead of its content:

1. Find the keys, services and accounts in the app's code.
2. Write a file outside the repository:

   ```json
   {
     "defaults": [{ "key": "hasSeenIntro", "value": true }],
     "keychain": [{ "service": "com.example.app", "account": "token", "value": "dummy" }]
   }
   ```

   Use made-up values. If the app needs a real token, ask the user for a file that contains it and name that file in `"valueFile"` instead of `"value"`. Do not read or print it.
3. Capture the preview with `--stored-values <file.json>`. `axe preview`, `axe preview report` and `axe preview watch` support it. Combine it with `--network-rules` when the app checks the token with a server.
4. The values stay on the simulator. Afterwards, capture once with a file that has `"value": null` for the same entries. Later previews would show the values otherwise.

To change values while `axe preview watch` shows the View, run `axe preview defaults set <key> <value>` or `axe preview keychain set <account> <value> --service <service>`. See `--help` of both for types, suites, access groups and the `list`, `get` and `delete` commands.

## Notes

- If the command fails, read its error output and report the error to the user. Common causes:
  - The file does not contain a `#Preview` block (use `--expr`)
  - The `--expr` expression does not compile: the compiler error names `--expr:<line>`
  - Missing `.axerc` or `--scheme` not specified
  - `axe` or Xcode not installed
- The screenshot reflects the current state of the source code on disk. If the user has unsaved edits, remind them to save first.
- Clean up generated screenshots after they are no longer needed.

## Prerequisites

Run this if the command fails because `axe` is not found::

```bash
curl -fsSL https://raw.githubusercontent.com/k-kohey/axe/main/install.sh | sh
```
