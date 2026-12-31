package nethook

import (
	"bytes"
	"cmp"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// rule sends the requests that match url and method to action.
type rule struct {
	url    urlPattern
	method string // "" matches every method
	action action
}

// action is what a rule does with a request. The types below are the only
// implementations. Their JSON form is the "action" object that nethook.m reads.
type action interface {
	kind() string
}

// stub answers without any network access.
type stub struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    []byte            `json:"body"`
	DelayMs int               `json:"delayMs"`
}

// failure ends the request with an NSURLErrorDomain code.
type failure struct {
	Code int `json:"code"`
}

// proxy forwards the request through an HTTP proxy.
type proxy struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	// Anchors are DER certificates trusted for the forwarded request only, in
	// addition to the system roots.
	Anchors [][]byte `json:"anchors"`
}

// passthrough leaves the request alone. It exempts requests from a later rule.
type passthrough struct{}

func (stub) kind() string        { return "stub" }
func (failure) kind() string     { return "fail" }
func (proxy) kind() string       { return "proxy" }
func (passthrough) kind() string { return "passthrough" }

// urlPattern is a glob in which "*" matches any text, "/" included, and
// everything else is literal.
type urlPattern string

func (p urlPattern) regex() string {
	literals := strings.Split(string(p), "*")
	for i, literal := range literals {
		literals[i] = regexp.QuoteMeta(literal)
	}
	return `(?s)\A` + strings.Join(literals, ".*") + `\z`
}

// matchesQuery reports whether the pattern applies to the URL with its query.
// Without a "?" the pattern ignores the query.
func (p urlPattern) matchesQuery() bool {
	return strings.Contains(string(p), "?")
}

// failureCodes maps the names that "fail" accepts to NSURLErrorDomain codes.
var failureCodes = map[string]int{
	"timedOut":               -1001,
	"cannotConnectToHost":    -1004,
	"notConnectedToInternet": -1009,
}

// The file types mirror the JSON that users write. Pointers and raw messages
// tell "absent" from "empty".
type (
	rulesFile struct {
		Rules []json.RawMessage `json:"rules"`
	}
	ruleFile struct {
		URL         string     `json:"url"`
		Method      string     `json:"method"`
		Stub        *stubFile  `json:"stub"`
		Fail        *string    `json:"fail"`
		Proxy       *proxyFile `json:"proxy"`
		Passthrough *bool      `json:"passthrough"`
	}
	stubFile struct {
		Status   *int              `json:"status"`
		Headers  map[string]string `json:"headers"`
		JSON     json.RawMessage   `json:"json"`
		Body     *string           `json:"body"`
		BodyFile *string           `json:"bodyFile"`
		DelayMs  int               `json:"delayMs"`
	}
	proxyFile struct {
		URL    string `json:"url"`
		CAFile string `json:"caFile"`
	}
)

// Load reads and validates a rules file together with the files it refers to.
// An error names the rule and the field that caused it.
func Load(path string) (*Rules, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("network rules: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("network rules: %w", err)
	}
	rules, err := parseRules(data, filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("network rules %s: %w", path, err)
	}
	return &Rules{path: path, rules: rules}, nil
}

func parseRules(data []byte, baseDir string) ([]rule, error) {
	var file rulesFile
	if err := decodeStrict(data, &file); err != nil {
		if syntaxErr, ok := errors.AsType[*json.SyntaxError](err); ok {
			line := 1 + bytes.Count(data[:syntaxErr.Offset], []byte("\n"))
			return nil, fmt.Errorf("line %d: %w", line, err)
		}
		return nil, err
	}
	if file.Rules == nil {
		return nil, errors.New("rules: missing")
	}

	rules := make([]rule, 0, len(file.Rules))
	for i, raw := range file.Rules {
		r, err := parseRule(raw, baseDir)
		if err != nil {
			return nil, fmt.Errorf("rules[%d]: %w", i, err)
		}
		rules = append(rules, r)
	}
	return rules, nil
}

func parseRule(raw json.RawMessage, baseDir string) (rule, error) {
	var file ruleFile
	if err := decodeStrict(raw, &file); err != nil {
		return rule{}, err
	}

	// A pattern without a scheme matches nothing, and the request would then
	// reach the real server unnoticed.
	if !strings.HasPrefix(file.URL, "http://") && !strings.HasPrefix(file.URL, "https://") && !strings.HasPrefix(file.URL, "*") {
		return rule{}, fmt.Errorf("url: %q must start with http://, https:// or *", file.URL)
	}
	// The same goes for characters that no request URL has.
	if strings.ContainsFunc(file.URL, func(r rune) bool { return r <= ' ' || r >= 0x7f || r == '#' }) {
		return rule{}, fmt.Errorf("url: %q can never match: percent-encode spaces and non-ASCII characters, and leave out the fragment", file.URL)
	}

	action, err := file.action(baseDir)
	if err != nil {
		return rule{}, err
	}
	return rule{url: urlPattern(file.URL), method: file.Method, action: action}, nil
}

func (f ruleFile) action(baseDir string) (action, error) {
	var actions []action
	if f.Stub != nil {
		a, err := f.Stub.action(baseDir)
		if err != nil {
			return nil, fmt.Errorf("stub: %w", err)
		}
		actions = append(actions, a)
	}
	if f.Fail != nil {
		code, ok := failureCodes[*f.Fail]
		if !ok {
			names := strings.Join(slices.Sorted(maps.Keys(failureCodes)), ", ")
			return nil, fmt.Errorf("fail: unknown error %q, want one of %s", *f.Fail, names)
		}
		actions = append(actions, failure{Code: code})
	}
	if f.Proxy != nil {
		a, err := f.Proxy.action(baseDir)
		if err != nil {
			return nil, fmt.Errorf("proxy: %w", err)
		}
		actions = append(actions, a)
	}
	if f.Passthrough != nil {
		if !*f.Passthrough {
			return nil, errors.New("passthrough: must be true")
		}
		actions = append(actions, passthrough{})
	}

	if len(actions) != 1 {
		return nil, fmt.Errorf("want exactly one of stub, fail, proxy and passthrough, got %d", len(actions))
	}
	return actions[0], nil
}

func (f stubFile) action(baseDir string) (action, error) {
	a := stub{Status: 200, Headers: map[string]string{}, Body: []byte{}, DelayMs: f.DelayMs}
	if f.Status != nil {
		a.Status = *f.Status
	}
	if a.Status < 200 || a.Status > 599 {
		return nil, fmt.Errorf("status: %d is not between 200 and 599", a.Status)
	}
	if a.DelayMs < 0 {
		return nil, fmt.Errorf("delayMs: %d is negative", a.DelayMs)
	}

	bodies := 0
	contentType := ""
	if f.JSON != nil {
		bodies++
		a.Body, contentType = f.JSON, "application/json"
	}
	if f.Body != nil {
		bodies++
		a.Body, contentType = []byte(*f.Body), "text/plain; charset=utf-8"
	}
	if f.BodyFile != nil {
		bodies++
		data, err := readFile(*f.BodyFile, baseDir)
		if err != nil {
			return nil, fmt.Errorf("bodyFile: %w", err)
		}
		a.Body = data
		contentType = cmp.Or(mime.TypeByExtension(filepath.Ext(*f.BodyFile)), "application/octet-stream")
	}
	if bodies > 1 {
		return nil, errors.New("only one of json, body and bodyFile can be set")
	}

	maps.Copy(a.Headers, f.Headers)
	isContentType := func(name string) bool { return strings.EqualFold(name, "Content-Type") }
	if contentType != "" && !slices.ContainsFunc(slices.Collect(maps.Keys(f.Headers)), isContentType) {
		a.Headers["Content-Type"] = contentType
	}
	return a, nil
}

func (f proxyFile) action(baseDir string) (action, error) {
	u, err := url.Parse(f.URL)
	if err != nil {
		return nil, fmt.Errorf("url: %w", err)
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 || u.Hostname() == "" || strings.TrimSuffix(f.URL, "/") != "http://"+u.Host {
		return nil, fmt.Errorf("url: %q is not of the form http://host:port", f.URL)
	}

	a := proxy{Host: u.Hostname(), Port: int(port), Anchors: [][]byte{}}
	if f.CAFile != "" {
		a.Anchors, err = readCertificates(f.CAFile, baseDir)
		if err != nil {
			return nil, fmt.Errorf("caFile: %w", err)
		}
	}
	return a, nil
}

// readCertificates returns every certificate in a PEM file in DER form. Other
// blocks, such as a private key next to the certificate, are left out.
func readCertificates(path, baseDir string) ([][]byte, error) {
	data, err := readFile(path, baseDir)
	if err != nil {
		return nil, err
	}
	var certs [][]byte
	for block, rest := pem.Decode(data); block != nil; block, rest = pem.Decode(rest) {
		if block.Type != "CERTIFICATE" {
			continue
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		certs = append(certs, block.Bytes)
	}
	if len(certs) == 0 {
		return nil, fmt.Errorf("%s has no PEM certificate", path)
	}
	return certs, nil
}

// readFile reads a path from the rules file: "~/" is the home directory and a
// relative path starts at the directory of the rules file.
func readFile(path, baseDir string) ([]byte, error) {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		path = filepath.Join(home, rest)
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(baseDir, path)
	}
	return os.ReadFile(path)
}

// decodeStrict decodes exactly one JSON value and rejects unknown fields.
func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the closing brace")
	}
	return nil
}
