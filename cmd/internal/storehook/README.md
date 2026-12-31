# storehook

storehook reads and writes the UserDefaults and the keychain items of a running iOS simulator app without changing the app's code. It can also store values before the app's code runs, for example a login session.

A Go package builds a dylib. The launcher injects the dylib into the app with `DYLD_INSERT_LIBRARIES`. The dylib listens on a Unix socket, and the Go package sends it what to read or write.

The work happens inside the app process for two reasons:

- iOS notifies `@AppStorage`, key-value observers and `UserDefaults.didChangeNotification` at once when the app itself writes a value. A running app did not notice values written with `simctl spawn <device> defaults write` when we tried it on iOS 27.
- Only the app has the entitlements for its keychain items.

## Use it without axe

```go
injection, err := storehook.Prepare(ctx, dir, "/tmp/hoge/app.sock", "17.0", nil, toolchain)
```

- `dir` is an absolute path for the built dylib. Concurrent calls need a directory each.
- `/tmp/hoge/app.sock` is the socket. The app creates it, its directory has to exist, and the path has at most 103 bytes. Give each running app its own.
- `"17.0"` is the deployment target of the app.
- `nil` stands for no values at launch, see below.
- `toolchain` implements `simdylib.Toolchain`, which wraps three commands: `xcrun --show-sdk-path`, `xcrun clang` and `codesign`.

Pass the result to the app at launch. `simctl` forwards variables with the prefix `SIMCTL_CHILD_`:

```bash
SIMCTL_CHILD_DYLD_INSERT_LIBRARIES="<injection.Library>" \
SIMCTL_CHILD_STOREHOOK_SOCKET="<injection.Env[STOREHOOK_SOCKET]>" \
xcrun simctl launch booted com.example.App
```

`DYLD_INSERT_LIBRARIES` takes several libraries, separated by `:`. storehook and nethook do not need each other and work together. Without `STOREHOOK_SOCKET` the dylib does nothing.

Then talk to the app from any process of the same user:

```go
app := storehook.App{Socket: "/tmp/hoge/app.sock"}

err = app.SetDefault(ctx, "", "isDarkMode", true)
err = app.SetDefault(ctx, "group.com.example.hoge", "userName", "Hoge") // a suite
all, err := app.Defaults(ctx, "")

token := storehook.Password{Service: "com.example.App", Account: "token"}
err = app.SetPassword(ctx, token, []byte("abc123"))
content, err := app.Password(ctx, token)
```

- `ErrNotRunning` means that no app listens on the socket. The app listens before its `main` runs, so a launcher can retry until it does.
- `ErrNotFound` means that there is no such key or item.
- A request ends when its context ends. The app cannot answer while its main thread hangs.
- `ParseValue` and `FormatValue` convert values from and to text for a command line.

## Values at launch

```go
values, err := storehook.LoadValues("signed-in.json")
injection, err := storehook.Prepare(ctx, dir, socket, "17.0", values, toolchain)
// launch the app with injection.Library and all of injection.Env
err = storehook.App{Socket: socket}.CheckValues(ctx)
injection, err = injection.WithoutValues()
```

- `LoadValues` reads the file that the [axe README](../../../README.md#userdefaults-and-keychain) describes. Its errors name the entry and the field, but not the value.
- The dylib stores the values in its constructor, before the app's `main` and before its static initializers run. Every launch with the injection stores them again.
- `CheckValues` returns what the app could not store. The app runs anyway, without these values.
- `Prepare` writes the values to a file in `dir`. `WithoutValues` deletes it, and returns the injection for launches that keep what is stored.

The format can grow without breaking files: a `class` field for other keychain classes, or a `cookies` list next to `defaults` and `keychain`.

## Messages

The messages between the package and the dylib are private: use both from the same version.

## UserDefaults

- Values are strings, integers, floating-point numbers, booleans, dates, data, arrays and dictionaries. `@AppStorage` ignores a value of another type than its own.
- `Defaults` returns what is stored in the suite. `Default` returns what the app gets for a key, which can also be a value that the app only registers.
- The app's own defaults have no suite name. iOS does not open the bundle identifier as a suite.
- A view that copies a value once, for example into `@State`, does not change until it reads the value again.

## Keychain

- Only generic passwords are supported (`kSecClassGenericPassword`).
- An item is named by its service, its account and its access group. An empty service or account stands for an item without one.
- A new item goes to the default access group of the app, unless `AccessGroup` names another one. If several groups have the item and `AccessGroup` is empty, the request fails and names the groups.
- A new item has the default accessibility, and its account as `kSecAttrGeneric`, because libraries such as SwiftKeychainWrapper look for that. An existing item keeps its attributes and only gets new content.
- iOS does not tell an app that an item has changed. Restart the app to show the change.
- The app needs code signing. Xcode signs simulator builds by default. An app that was built with `CODE_SIGNING_ALLOWED=NO` gets error -34018 for every keychain request, also for its own.

## Security

- The socket has mode 0600, so other users cannot connect. Every process of the same user can read and write everything that the package can.
- The dylib logs no keys and no values. The errors of the package do not contain values either.
- The file that `Prepare` writes has mode 0600. Only its path is in the environment of the app.
- Inject the dylib only into development builds in a simulator.

## Move it to its own repository

Move these three directories and change the import paths of the last two:

- `internal/storehook`
- `internal/simdylib`
- `internal/configfile`

They import the standard library, each other and `howett.net/plist`. The `depguard` rules in `.golangci.yml` keep it that way.

The tests run on macOS without a simulator. They build the dylib and a small app with Thread Sanitizer. A stand-in replaces the keychain, because a macOS process without entitlements has no access to the real one.
