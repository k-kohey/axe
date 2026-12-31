// Package nethook stubs, fails or proxies the URLSession traffic of a simulator
// app without changing the app's code.
//
// Load reads a rules file. Prepare turns the rules into a dylib and the
// environment that the app needs at launch. The dylib applies the rules inside
// the app process, so no server runs on the host.
//
// The package knows nothing about the program that launches the app. It imports
// the standard library and simdylib only, which a depguard rule enforces. See
// README.md for the rules format and the limits.
package nethook

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/k-kohey/axe/internal/simdylib"
)

//go:embed hook_source/nethook.m
var hookSource string

// Rules is a validated rules file. It never changes after Load, so goroutines
// can share one value.
type Rules struct {
	path  string // absolute
	rules []rule
}

// Injection is what a launcher adds to the app process to apply the rules.
type Injection struct {
	Library string            // absolute path to add to DYLD_INSERT_LIBRARIES
	Env     map[string]string // variables to set in the app process
}

// Prepare builds the dylib and writes the plan that it reads into dir, which
// must be an absolute path. Apps that run at the same time need a directory
// each: they then share no file, and a second Prepare cannot replace the plan
// of an app that is starting.
func (r *Rules) Prepare(ctx context.Context, dir, deploymentTarget string, tc simdylib.Toolchain) (Injection, error) {
	library, err := simdylib.Build(ctx, simdylib.Source{
		Name:       "nethook",
		Code:       hookSource,
		Frameworks: []string{"Foundation", "Security"},
	}, dir, deploymentTarget, tc)
	if err != nil {
		return Injection{}, err
	}

	plan := filepath.Join(dir, "nethook-plan.json")
	if err := r.writePlan(plan); err != nil {
		return Injection{}, fmt.Errorf("writing nethook plan: %w", err)
	}
	return Injection{Library: library, Env: map[string]string{"NETHOOK_PLAN": plan}}, nil
}

// planRule is the form of a rule that hook_source/nethook.m reads.
type planRule struct {
	URL        string `json:"url"`
	MatchQuery bool   `json:"matchQuery"`
	Method     string `json:"method,omitempty"`
	Kind       string `json:"kind"`
	Action     action `json:"action"`
}

// writePlan replaces the file in one step, so an app never reads half a plan.
func (r *Rules) writePlan(path string) error {
	plan := make([]planRule, 0, len(r.rules))
	for _, rule := range r.rules {
		plan = append(plan, planRule{
			URL:        rule.url.regex(),
			MatchQuery: rule.url.matchesQuery(),
			Method:     rule.method,
			Kind:       rule.action.kind(),
			Action:     rule.action,
		})
	}
	data, err := json.Marshal(plan)
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), "nethook-plan-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // already renamed on success
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
