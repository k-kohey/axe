---
name: live-preview
description: Show a live SwiftUI preview next to the chat and keep it up to date with every edit, using axe preview serve. Useful in tools with a browser panel, such as Claude, Codex and Visual Studio Code, where the user sees the result while talking with you about a View. Use when building, changing or fixing a SwiftUI View or screen together with the user, when they want to see or watch the result, when you edit a View several times and check each edit, or when a View has to be tapped, scrolled or typed into.
argument-hint: <file.swift>
allowed-tools: Bash(axe *), Bash(curl -sS "http://127.0.0.1:*/*), Bash(xcrun simctl --set * io * screenshot *), Read, Glob, Grep
---

# Live SwiftUI Preview

`axe preview serve` keeps a preview running on a simulator, shows it on a local web page and updates it after every edit. The first build takes as long as a build in Xcode, later edits mostly a few seconds.

This is useful in tools that can show a web page next to the chat, such as Claude, Codex and Visual Studio Code: the user sees each change as you make it, can try it out, and can tell you what to change next. It also works without a browser, to check your own edits.

For a single picture of a View, use `axe preview` instead (see the skill `preview`).

## Steps

### 1. Start the server

Resolve `$ARGUMENTS` to a `.swift` file path. `$ARGUMENTS` may contain only a View name (e.g. `ContentView`), so use Glob to find the actual path. The file needs a `#Preview`.

If you have already started a server for this project in this session, use it again: ask `curl -sS "<url>previews"` whether it still runs, and show the View in the preview that is there, as described in [Everything else](#everything-else). Each further server needs a simulator of its own.

Otherwise run this in the background, in the folder of the project:

```bash
axe preview serve
```

Its first line on stdout contains the address:

```json
{"hello":{"protocolVersion":2,"url":"http://127.0.0.1:49415/<random>/"}}
```

Keep the address as it is, with the slash at the end. The random part works like a password, so do not write it to files of the project or send it anywhere.

### 2. Show the View

```bash
curl -sS "<url>previews?wait=600" -d '{"file":"<path/to/File.swift>"}'
```

The answer comes when the View is on the screen, or when it is clear that it will not get there. This can take minutes, so give the command enough time or run it in the background.

If you have a browser, open `<url>` in it now, without waiting for the answer. The user can watch the progress there, and later every edit.

### 3. Edit and check

Save your edit, then ask for the preview with the `id` from the answer:

```bash
curl -sS "<url>previews/<id>?wait=120"
```

- `"current": true` — the simulator shows the code that is on disk. Only now take a screenshot.
- `"current": false` — `diagnostic` or `message` says what is wrong, for example the error of the compiler. Fix it and ask again. If both are empty, axe is still working, as `phase` tells. Ask again.

Take the screenshot with `deviceSet` and `deviceUdid` from the same answer. Quote both, because the path of the set contains a space:

```bash
xcrun simctl --set "<deviceSet>" io "<deviceUdid>" screenshot <output.png>
```

Read it with the Read tool. Do not use a screenshot of the web page for details, because it is scaled.

axe only follows Swift files. After a change of images, localized texts or other resources, and after adding a conformance to a type from outside of the project (`extension String: Identifiable`), have the app built again:

```bash
curl -sS "<url>previews/<id>/rebuild?wait=600" -X POST
```

### 4. Operate the app

Click and type on the page in the browser as the user would: clicks are taps, drags are swipes, and typed text goes into the text field that has the focus. If you have no browser, or need exact positions, send inputs. Positions go from 0 to 1, from the top left corner:

```bash
curl -sS "<url>previews/<id>/input" -d '{"inputs":[{"touchDown":{"x":0.5,"y":0.3}},{"touchUp":{"x":0.5,"y":0.3}}]}'
curl -sS "<url>previews/<id>/input" -d '{"inputs":[{"text":{"value":"Hello"}}]}'
```

An edit can reset the state of the app, such as an opened sheet or a typed text. Repeat the inputs then.

### 5. Stop

When your work on the View is done and the user does not want to go on trying it out, stop the background command that you have started. It keeps a simulator busy.

Stop only your own server. Other `axe preview serve` processes belong to other sessions or to the user, so never use `pkill axe` or the like.

If nobody stops it, axe ends by itself 10 minutes after the last client has gone, or after an hour without an edit, an input or another request, even if the page is still open. If `curl` cannot connect anymore, start again with step 1, and open the new address in the browser.

## Everything else

`curl -sS "<url>openapi.json"` describes all requests, for example to show another file in the same preview (`curl -sS "<url>previews/<id>?wait=120" -X PATCH -d '{"file":"…"}'`, much faster than another preview), to choose another device, or to go to the next `#Preview` of a file.

Other tools work with the simulator, too: `axe view --app <name> --simulator <deviceUdid>` prints the view hierarchy, and `axe preview defaults` and `axe preview keychain` change stored values.

## Notes

- What the app gets from outside can be changed without touching its code: `axe preview serve --network-rules <file.json>` stubs, fails or proxies its requests, and `--stored-values <file.json>` fills UserDefaults and the keychain, for example with a login session. When the file with the network rules is saved, the app restarts with the new ones, so several states can be shown one after the other. The skill `preview` describes both files.
- If the server ends at once, read its error output. Common causes: `.axerc` or `--scheme` is missing, or `axe` is not installed.

## Prerequisites

Run this if the command fails because `axe` is not found:

```bash
curl -fsSL https://raw.githubusercontent.com/k-kohey/axe/main/install.sh | sh
```
