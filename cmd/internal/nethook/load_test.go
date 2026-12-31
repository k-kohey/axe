package nethook_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-kohey/axe/internal/nethook"
)

// writeRules writes a rules file and the files it refers to into one directory.
func writeRules(t *testing.T, rules string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "rules.json")
	if err := os.WriteFile(path, []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadAcceptsTheDocumentedFormat(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ca := newCertificateAuthority(t)
	if err := os.WriteFile(filepath.Join(home, "ca.pem"), ca.pem, 0o600); err != nil {
		t.Fatal(err)
	}

	path := writeRules(t, `{ "rules": [
		{ "url": "https://api.example.com/users/*", "method": "GET",
		  "stub": { "status": 200, "headers": {"X-A": "b"}, "json": {"id": 1}, "delayMs": 300 } },
		{ "url": "https://cdn.example.com/*", "stub": { "bodyFile": "fixtures/avatar.png" } },
		{ "url": "https://api.example.com/flaky", "fail": "timedOut" },
		{ "url": "https://api.example.com/down", "fail": "cannotConnectToHost" },
		{ "url": "https://api.example.com/*", "proxy": { "url": "http://127.0.0.1:8080", "caFile": "~/ca.pem" } },
		{ "url": "http://api.example.com/*", "proxy": { "url": "http://localhost:8080/" } },
		{ "url": "https://ok.example.com/*", "passthrough": true },
		{ "url": "*", "fail": "notConnectedToInternet" }
	] }`, map[string]string{"fixtures/avatar.png": "png"})

	if _, err := nethook.Load(path); err != nil {
		t.Fatalf("Load: %v", err)
	}
}

func TestLoadNamesTheRuleAndFieldThatIsWrong(t *testing.T) {
	t.Parallel()

	// inSecondRule puts the fields of one rule after a valid rule.
	inSecondRule := func(fields string) string {
		return `{"rules": [{"url": "*", "passthrough": true}, {` + fields + `}]}`
	}
	tests := []struct {
		name  string
		rules string
		want  []string
	}{
		{"empty file", ``, []string{"EOF"}},
		{"trailing comma", "{\n\"rules\": [\n{\"url\": \"*\", \"fail\": \"timedOut\",}\n]}", []string{"line 3"}},
		{"two documents", `{"rules": []} {}`, []string{"unexpected data"}},
		{"unknown top-level field", `{"rule": []}`, []string{`"rule"`}},
		{"no rules", `{}`, []string{"rules: missing"}},

		{"unknown field", inSecondRule(`"url": "*", "stubb": {}`), []string{"rules[1]", `"stubb"`}},
		{"unknown nested field", inSecondRule(`"url": "*", "stub": {"code": 1}`), []string{"rules[1]", `"code"`}},
		{"wrong type", inSecondRule(`"url": "*", "stub": {"status": "ok"}`), []string{"rules[1]", "stub.status"}},
		{"url missing", inSecondRule(`"fail": "timedOut"`), []string{"rules[1]", "url"}},
		{"url without scheme", inSecondRule(`"url": "api.example.com/*", "fail": "timedOut"`), []string{"rules[1]", "url", "api.example.com"}},
		{"url with a space", inSecondRule(`"url": "https://api.example.com/a b", "fail": "timedOut"`), []string{"rules[1]", "url", "a b"}},
		{"url with non-ASCII text", inSecondRule(`"url": "https://api.example.com/猫", "fail": "timedOut"`), []string{"rules[1]", "url", "猫"}},
		{"url with a fragment", inSecondRule(`"url": "https://api.example.com/a#b", "fail": "timedOut"`), []string{"rules[1]", "url", "a#b"}},
		{"any method", inSecondRule(`"url": "*", "method": "*", "fail": "timedOut"`), []string{"rules[1]", "method", "leave it out"}},
		{"two methods", inSecondRule(`"url": "*", "method": "GET,POST", "fail": "timedOut"`), []string{"rules[1]", "method", "GET,POST"}},

		{"no action", inSecondRule(`"url": "*"`), []string{"rules[1]", "exactly one of", "got 0"}},
		{"two actions", inSecondRule(`"url": "*", "stub": {}, "fail": "timedOut"`), []string{"rules[1]", "exactly one of", "got 2"}},
		{"passthrough false", inSecondRule(`"url": "*", "passthrough": false`), []string{"rules[1]", "passthrough"}},
		{"unknown failure", inSecondRule(`"url": "*", "fail": "offline"`), []string{"rules[1]", "fail", "offline", "notConnectedToInternet"}},

		{"status too low", inSecondRule(`"url": "*", "stub": {"status": 99}`), []string{"rules[1]", "stub", "status", "99"}},
		{"status too high", inSecondRule(`"url": "*", "stub": {"status": 600}`), []string{"rules[1]", "stub", "status", "600"}},
		{"negative delay", inSecondRule(`"url": "*", "stub": {"delayMs": -1}`), []string{"rules[1]", "stub", "delayMs"}},
		{"two bodies", inSecondRule(`"url": "*", "stub": {"json": null, "body": ""}`), []string{"rules[1]", "stub", "only one of json, body and bodyFile"}},
		{"missing body file", inSecondRule(`"url": "*", "stub": {"bodyFile": "nope.json"}`), []string{"rules[1]", "stub", "bodyFile", "nope.json"}},

		{"https proxy", inSecondRule(`"url": "*", "proxy": {"url": "https://127.0.0.1:8080"}`), []string{"rules[1]", "proxy", "url", "http://host:port"}},
		{"proxy without port", inSecondRule(`"url": "*", "proxy": {"url": "http://127.0.0.1"}`), []string{"rules[1]", "proxy", "url", "http://host:port"}},
		{"proxy with a bad port", inSecondRule(`"url": "*", "proxy": {"url": "http://127.0.0.1:65536"}`), []string{"rules[1]", "proxy", "url", "http://host:port"}},
		{"proxy without host", inSecondRule(`"url": "*", "proxy": {"url": "http://:8080"}`), []string{"rules[1]", "proxy", "url", "http://host:port"}},
		{"proxy with a path", inSecondRule(`"url": "*", "proxy": {"url": "http://127.0.0.1:8080/x"}`), []string{"rules[1]", "proxy", "url", "http://host:port"}},
		{"proxy with a password", inSecondRule(`"url": "*", "proxy": {"url": "http://u:p@127.0.0.1:8080"}`), []string{"rules[1]", "proxy", "url", "http://host:port"}},
		{"missing CA file", inSecondRule(`"url": "*", "proxy": {"url": "http://127.0.0.1:8080", "caFile": "nope.pem"}`), []string{"rules[1]", "proxy", "caFile", "nope.pem"}},
		{"CA file without certificate", inSecondRule(`"url": "*", "proxy": {"url": "http://127.0.0.1:8080", "caFile": "rules.json"}`), []string{"rules[1]", "proxy", "caFile", "no PEM certificate"}},
		{"broken certificate", inSecondRule(`"url": "*", "proxy": {"url": "http://127.0.0.1:8080", "caFile": "broken.pem"}`), []string{"rules[1]", "proxy", "caFile", "broken.pem"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			path := writeRules(t, tt.rules, map[string]string{
				"broken.pem": "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n",
			})
			_, err := nethook.Load(path)
			if err == nil {
				t.Fatal("Load accepted the file")
			}
			for _, want := range append(tt.want, path) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}

func TestLoadReportsAMissingRulesFile(t *testing.T) {
	t.Parallel()

	_, err := nethook.Load(filepath.Join(t.TempDir(), "nope.json"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("error = %v, want a not-exist error", err)
	}
}
