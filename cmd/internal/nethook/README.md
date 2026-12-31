# nethook

nethook stubs, fails or proxies the `URLSession` requests of an iOS simulator app without changing the app's code.

A Go package reads a rules file and builds a dylib. The launcher injects the dylib into the app with `DYLD_INSERT_LIBRARIES`. The dylib applies the rules inside the app process, so stubs need no server on the host.

## Rules file

```json
{
  "rules": [
    {
      "url": "https://api.example.com/users/*",
      "method": "GET",
      "stub": { "status": 200, "headers": { "X-A": "b" }, "json": { "id": 1 }, "delayMs": 300 }
    },
    { "url": "https://cdn.example.com/*", "stub": { "bodyFile": "fixtures/avatar.png" } },
    { "url": "https://api.example.com/flaky", "fail": "timedOut" },
    {
      "url": "https://api.example.com/*",
      "proxy": { "url": "http://127.0.0.1:8080", "caFile": "~/.mitmproxy/mitmproxy-ca-cert.pem" }
    },
    { "url": "https://ok.example.com/*", "passthrough": true },
    { "url": "*", "fail": "notConnectedToInternet" }
  ]
}
```

The first rule that matches a request decides what happens to it. A request that matches no rule goes to the network untouched. End the list with a rule for `*`, as above, to keep every other request off the network.

Mistakes in the file are errors when it is loaded, before anything is built. This includes unknown fields and missing files.

### Matching

| Field | Meaning |
|---|---|
| `url` | Pattern for the whole URL. `*` matches any text, including `/`. Every other character is literal. |
| `method` | HTTP method in any case. Without it the rule matches every method. |

- A pattern without `?` is compared with the URL without its query. A pattern with `?` is compared with the URL including its query.
- The fragment (`#...`) is ignored.
- The comparison is case-sensitive and uses the percent-encoded URL as the app requested it. `https://example.com/*` does not match `https://example.com`, because that URL has no slash.
- A pattern starts with `http://`, `https://` or `*`. It has no spaces, non-ASCII characters or fragment, because no request URL has them.

### Actions

Each rule has exactly one action.

| Action | Effect |
|---|---|
| `stub` | Answers with a fixed response. |
| `fail` | Fails at once with a `URLError`: `notConnectedToInternet`, `timedOut` or `cannotConnectToHost`. |
| `proxy` | Sends the request through an HTTP proxy. If the proxy is down, the request fails. It is never sent directly. |
| `passthrough` | Set to `true`, leaves the request alone. Use it to exempt URLs from a later rule. |

Fields of `stub`, all optional:

| Field | Meaning |
|---|---|
| `status` | 200 to 599. The default is 200. |
| `headers` | Response headers. |
| `json`, `body`, `bodyFile` | The response body as JSON, as text or from a file. At most one of them. |
| `delayMs` | Time to wait before the response. The timeout of the app's request still applies. |

The body decides the `Content-Type` unless `headers` sets one: `application/json` for `json`, `text/plain; charset=utf-8` for `body`, and the type of the file extension for `bodyFile`.

Fields of `proxy`:

| Field | Meaning |
|---|---|
| `url` | The proxy as `http://host:port`. It also carries HTTPS requests. |
| `caFile` | PEM file with the certificate authority of a proxy that decrypts HTTPS. It is trusted for the forwarded request only and is not added to a keychain. App Transport Security would reject it, so it is off for that request. |

A relative path starts at the directory of the rules file. A leading `~/` is the home directory.

## Limits

nethook does not see these requests, so they reach the real network:

- Background `URLSession` sessions, which run in another process
- `WKWebView`
- `Network.framework` and sockets
- WebSockets
- URLs that are not `http` or `https`

Other limits:

- The rules of a running app never change. To apply a change, prepare the new rules and restart the app (see `Watch` below).
- The rules have no state. A URL gets the same answer every time.
- A stub with a 3xx status is delivered as it is. The app does not follow it.
- App Transport Security applies to a proxied request without `caFile`, as it does to the app's own requests. A stub answers `http://` URLs that the real app may not be allowed to load.
- `caFile` depends on a private property of CFNetwork. If an OS version removes it, the log says so and HTTPS through the proxy fails.
- A proxied request uses the shared cookie storage, not the storage of the app's session.
- Authentication challenges of a proxied request do not reach the app's session delegate.
- A proxied upload does not report progress. If the app streams the body and the server asks for it again, the request ends with -1021.
- An app that refuses a redirect of a proxied request gets the redirect response after one second. An app that takes about one second to decide and then follows the redirect can get that response too.
- Each proxied request opens its own connection, and there is no limit per host.
- `Set-Cookie` in a stub reaches the app as a header but is not stored.

The app's log has one line for each request that a rule answers or forwards. The line leaves out credentials and the query, because they can hold secrets:

```
[nethook] GET https://api.example.com/users/1 -> stub 200
```

## Use it without axe

```go
rules, err := nethook.Load("rules.json")
// ...
injection, err := rules.Prepare(ctx, dir, "17.0", toolchain)
```

- `dir` is an absolute path. Give each running app its own directory. The apps then share no file.
- `"17.0"` is the deployment target of the app.
- `toolchain` implements `simdylib.Toolchain`, which wraps three commands: `xcrun --show-sdk-path`, `xcrun clang` and `codesign`.
- One `*Rules` value can be used by many goroutines.
- `rules.Watch` follows the file until its context ends, so run it in a goroutine. It calls your function with new rules when the file, or a file that it refers to, gets new content. Call `Prepare` with them and restart the app. When the new content has a mistake, your function gets an error instead, and the rules from before still hold.
- `rules.Latest` reads the file again and returns the rules it has now. If the file has a mistake, it returns `rules`.

Pass the result to the app at launch. `simctl` forwards variables with the prefix `SIMCTL_CHILD_`:

```bash
SIMCTL_CHILD_DYLD_INSERT_LIBRARIES="<injection.Library>" \
SIMCTL_CHILD_NETHOOK_PLAN="<injection.Env[NETHOOK_PLAN]>" \
xcrun simctl launch booted com.example.App
```

`NETHOOK_PLAN` names the plan, a JSON file with the rules in resolved form. `planRule` in `nethook.go` defines it. The plan holds the contents of the body files and certificates, so the app needs no other file. The format is private to the package: write the plan and build the dylib with the same version.

Without `NETHOOK_PLAN` the dylib does nothing. With a plan that it cannot read, it ends the app, because an app that was meant to run against stubs must not reach the real network.

## Move it to its own repository

Move these three directories and change the import paths of the last two:

- `internal/nethook`
- `internal/simdylib`
- `internal/configfile`

They import only the standard library and each other. The `depguard` rules in `.golangci.yml` keep it that way.

The tests run on macOS without a simulator. They build the dylib and a small `URLSession` client with Thread Sanitizer.
