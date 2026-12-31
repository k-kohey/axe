---
name: preview
description: Capture a SwiftUI preview screenshot using axe CLI. Use when the user wants to see the current appearance of a SwiftUI View, check layout, or verify changes visually.
argument-hint: <file.swift> [--preview <title|index>] [--expr <swift expression>] [--reuse-build] [--wait <duration>]
allowed-tools: Bash(axe *), Bash(cat *), Read
---

# SwiftUI Preview Capture

Capture a screenshot of a SwiftUI View's `#Preview` block using `axe preview report` (preferred) or `axe preview`.

## Steps

### Default: Use `axe preview report`

`axe preview report` is preferred because it waits for rendering to complete (`--wait`, default 10s) and retries on failure. Use this unless you need to select a specific preview from multiple `#Preview` blocks.

1. Resolve `$ARGUMENTS` to a `.swift` file path. `$ARGUMENTS` may contain only a View name (e.g. `ContentView`), so use Glob to find the actual path (e.g. `TodoApp/ContentView.swift`).

2. Run `axe preview report` to capture the preview as a PNG image:

```bash
axe preview report <path/to/File.swift> --output <output.png>
```

2. Display the captured image using the Read tool.
   - If the file contains multiple `#Preview` blocks, `--output` must be a directory. In that case, each screenshot is saved as `<basename>--preview-<index>.png`. Display all captured images.

3. Describe what you see in the preview to the user.

### Fallback: Use `axe preview` (oneshot)

Use `axe preview` in these cases:

- You need one specific preview from a file that contains multiple `#Preview` blocks. Select it with `--preview <title|index>`.
- The file has no `#Preview`, or you need other arguments than its `#Preview` uses. Pass a Swift expression with `--expr` instead of editing the file.

Note: oneshot mode captures as soon as the screen stops changing, and after 3 seconds at the latest. A view that needs longer, for example because it loads data, may be captured too early. Use `axe preview report` with `--wait` for it.

```bash
axe preview <path/to/File.swift> > <output.png>
axe preview <path/to/File.swift> --expr 'HogeView(title: "a", isOn: .constant(true))' > <output.png>
axe preview <path/to/File.swift> --expr '@Previewable @State var isOn = true; HogeView(title: "a", isOn: $isOn)' > <output.png>
```

## Options

- `--wait <duration>` — Rendering delay before screenshot capture (default 10s, `report` only). Reduce for simple views, increase for complex ones.
- `--reuse-build` — Skip xcodebuild and reuse artifacts from a previous build. Useful when capturing multiple previews in succession. Do not use it after the source has changed: apart from the `#Preview` block itself, it shows the code of the previous build.
- `--preview <title|index>` — Select a specific preview by title or index (oneshot only).
- `--expr <swift expression>` — Show a SwiftUI `View`, `UIView` or `UIViewController` without a `#Preview` (oneshot only, not together with `--preview`). The expression can use the imports and the private types of the source file. Use `.constant(...)` for a binding, or `@Previewable @State` if the view has to change the value. The app may target an iOS version older than 17. Provide every environment object that the view reads, or the preview crashes as the app would.
- `--network-rules <file.json>` — Stub, fail or proxy the app's `URLSession` requests. Use it when the View shows a spinner or an error because it loads data from a server. See "Network Rules" in the axe README for the format.
- `--stored-values <file.json>` — Store UserDefaults and keychain items before the app's code runs. Use it when the View needs a login session or other stored state. See "Stored Values" below.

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
  - `axe` or `idb_companion` not installed
- The screenshot reflects the current state of the source code on disk. If the user has unsaved edits, remind them to save first.
- Clean up generated screenshots after they are no longer needed.

## Prerequisites

Run this if the command fails because `axe` is not found::

```bash
curl -fsSL https://raw.githubusercontent.com/k-kohey/axe/main/install.sh | sh
```
