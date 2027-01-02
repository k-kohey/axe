# SwiftUI Preview with axe — VS Code Extension

A VS Code / Cursor extension that shows the previews of the Swift files that you open. A tab beside the editor contains the page of [`axe preview serve`](https://github.com/k-kohey/axe#axe-preview-serve), which the extension starts and ends for you.

![demo](https://raw.githubusercontent.com/k-kohey/axe/main/docs/demo.gif)

## Requirements

- Xcode and an iOS Simulator runtime in a [supported version](https://github.com/k-kohey/axe#supported-versions)
- [axe CLI](https://github.com/k-kohey/axe) installed and available in your PATH (or configured via `axe.executablePath`)
- A `.axerc` file or extension settings configured with your project/workspace and scheme

## Installation

Download the `.vsix` from the [Releases](https://github.com/k-kohey/axe/releases) page, then:

- **VS Code**: `code --install-extension axe-extension-<version>.vsix`
- **Cursor**: `Cmd+Shift+P` > "Install from VSIX..." and select the file

## Features

- **Follows you**: Open a Swift file with a `#Preview` and choose "Start Preview". From then on, the tab goes on to each file with a `#Preview` that you open. It keeps the simulator and the app, so it needs no build if the app already contains the file. Files outside of the folders of your workspace only start with a command
- **Stays visible**: Once you have been in the tab, its editor group is locked if it has only previews. The files that you open then go to another group, or to a new one on the right. Click the lock above the tab to unlock it
- **Several previews**: `axe: Show Preview in New Tab` opens another tab, for example to see two files side by side, or one file on two devices. The files that you open then go to the tab that you used last, unless a tab shows them already. Up to five can be open at a time
- **Interactive simulator**: Clicks and drags on the preview are touches, and what you type goes into the text field that has the focus, also from an input method
- **Any size**: Drag an edge or a corner of the device to resize it, and double-click the edge to fit it into the tab again
- **Errors in the tab**: When the code does not build, or the preview crashes while axe brings it up, the tab shows why below the last preview that worked
- **Any device**: Choose another device in the menu of the tab. The preview starts on the simulator that axe prefers: that of `DEVICE` in `.axerc`, or of `axe preview simulator default`, else the latest iPhone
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
| `axe: Show Preview` | Show the current file in the tab that you used last, and bring that tab to the front |
| `axe: Show Preview in New Tab` | Show the current file in another tab, with a simulator of its own |
| `axe: Next Preview` | Go on to the next `#Preview` block, in the tab that you used last |
| `axe: Rebuild Preview` | Build the app again and restart the preview, in the tab that you used last |

You can bind them to keyboard shortcuts via `keybindings.json`:

```json
{
  "key": "ctrl+shift+n",
  "command": "axe.nextPreview"
}
```
