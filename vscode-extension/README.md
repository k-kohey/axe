# SwiftUI Preview with axe — VS Code Extension

A VS Code / Cursor extension that runs `axe preview` when you open a Swift file containing `#Preview`. Supports multiple simultaneous previews with interactive simulator control.

![demo](https://raw.githubusercontent.com/k-kohey/axe/main/docs/demo.gif)

## Requirements

- Xcode and an iOS Simulator runtime in a [supported version](https://github.com/k-kohey/axe#supported-versions)
- [axe CLI](https://github.com/k-kohey/axe) installed and available in your PATH (or configured via `axe.executablePath`)
- [`idb_companion`](https://github.com/facebook/idb) — automatically installed by the axe installer, or `brew install facebook/fb/idb-companion`
- A `.axerc` file or extension settings configured with your project/workspace and scheme

## Installation

Download the `.vsix` from the [Releases](https://github.com/k-kohey/axe/releases) page, then:

- **VS Code**: `code --install-extension axe-extension-<version>.vsix`
- **Cursor**: `Cmd+Shift+P` > "Install from VSIX..." and select the file

## Features

- **Auto-start**: Opening a Swift file with `#Preview` starts the preview automatically. On first launch you are prompted to select a simulator; subsequent files reuse the last selection.
- **Multi-stream**: Preview multiple files simultaneously — when another preview is already running, choose "Add" to keep it or "Clear & Add" to go on to the new file. The latter keeps the simulator and the app, so it needs no build if the app already contains the file
- **Interactive simulator**: Clicks and drags on the preview are touches, and what you type goes into the text field that has the focus, also from an input method
- **Any size**: Drag an edge or a corner of the device to resize it, and double-click the edge to fit it into the panel again
- **Errors in the panel**: When the code does not build, or the preview crashes while axe brings it up, the panel shows why below the last preview that worked
- **Change Device**: Switch the simulator for a running preview without restarting
- **Next Preview**: Cycle through multiple `#Preview` blocks in the same file
- **Status bar**: Shows the currently previewed file name or error state
- **Output channel**: All CLI output is streamed to the "SwiftUI Preview with axe" output channel

## Settings

All settings are optional. When left empty, `axe` falls back to the corresponding `.axerc` values.

The simulator of the last preview keeps running for 10 minutes after you close it, so that the next one starts sooner. To shut it down at once, add `--fresh` to `axe.additionalArgs` (see [Simulator Management](https://github.com/k-kohey/axe#simulator-management)).

To stub or proxy the network requests of previews, set `NETWORK_RULES=<file>` in `.axerc` (see [Network Rules](https://github.com/k-kohey/axe#network-rules)).

To start previews with UserDefaults and keychain items, such as a login session, set `STORED_VALUES=<file>` in `.axerc`. To change them while a preview is shown, run `axe preview defaults` or `axe preview keychain` in a terminal (see [UserDefaults and Keychain](https://github.com/k-kohey/axe#userdefaults-and-keychain)).

| Setting | Description | Default |
|---------|-------------|---------|
| `axe.executablePath` | Path to the `axe` binary | `"axe"` |
| `axe.project` | Path to `.xcodeproj` (`--project` flag) | `""` |
| `axe.workspace` | Path to `.xcworkspace` (`--workspace` flag) | `""` |
| `axe.scheme` | Xcode scheme (`--scheme` flag) | `""` |
| `axe.configuration` | Build configuration (`--configuration` flag) | `""` |
| `axe.maxThunkFiles` | Max tracked files for incremental thunk (`--max-thunk-files`) | `32` |
| `axe.preThunkDepth` | Dependency depth for initial thunk (`--pre-thunk-depth`) | `0` |
| `axe.additionalArgs` | Extra CLI arguments | `[]` |

## Commands

| Command | Description |
|---------|-------------|
| `axe: Show Preview` | Select a simulator and start previewing the current file |
| `axe: Next Preview` | Cycle to the next `#Preview` block in the current file |
| `axe: Rebuild Preview` | Build the app again and restart the preview |

You can bind this command to a keyboard shortcut via `keybindings.json`:

```json
{
  "key": "ctrl+shift+n",
  "command": "axe.nextPreview"
}
```
