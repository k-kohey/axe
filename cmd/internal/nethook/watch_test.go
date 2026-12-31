package nethook_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/k-kohey/axe/internal/nethook"
)

// observed is one call of the function given to Watch.
type observed struct {
	plan string // the plan of the new rules
	err  string
}

// watchCase edits files while Watch runs. settle waits until Watch has seen the
// current content and returns the calls since the last settle.
func watchCase(t *testing.T, rulesFile string, files map[string]string, test func(t *testing.T, write func(name, content string), settle func() []observed)) {
	t.Helper()
	path := writeRules(t, rulesFile, files)
	planDir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		rules, err := nethook.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		var calls []observed
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			rules.Watch(ctx, func(rules *nethook.Rules, err error) {
				if err != nil {
					calls = append(calls, observed{err: err.Error()})
					return
				}
				calls = append(calls, observed{plan: planOf(t, rules, planDir)})
			})
		}()

		write := func(name, content string) {
			if err := os.WriteFile(filepath.Join(filepath.Dir(path), name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		test(t, write, func() []observed {
			time.Sleep(2 * time.Second)
			synctest.Wait()
			seen := calls
			calls = nil
			return seen
		})
		cancel()
		<-done
	})
}

func planOf(t *testing.T, rules *nethook.Rules, dir string) string {
	t.Helper()
	injection, err := rules.Prepare(context.Background(), dir, deploymentTarget, stubToolchain{})
	if err != nil {
		t.Error(err)
		return ""
	}
	plan, err := os.ReadFile(injection.Env["NETHOOK_PLAN"])
	if err != nil {
		t.Error(err)
	}
	return string(plan)
}

func wantPlans(t *testing.T, got []observed, parts ...string) {
	t.Helper()
	if len(got) != len(parts) {
		t.Fatalf("got %d calls %+v, want %d", len(got), got, len(parts))
	}
	for i, part := range parts {
		if got[i].err != "" || !strings.Contains(got[i].plan, part) {
			t.Errorf("call %d = %+v, want a plan with %q", i, got[i], part)
		}
	}
}

func TestWatchReportsNewRules(t *testing.T) {
	watchCase(t, `{"rules": [{"url": "https://a.invalid/one", "fail": "timedOut"}]}`, nil,
		func(t *testing.T, write func(string, string), settle func() []observed) {
			wantPlans(t, settle())

			write("rules.json", `{"rules": [{"url": "https://a.invalid/two", "fail": "timedOut"}]}`)
			wantPlans(t, settle(), "invalid/two")

			// The same rules, saved again and written differently.
			write("rules.json", `{"rules": [ {"fail": "timedOut", "url": "https://a.invalid/two"} ]}`)
			wantPlans(t, settle())
		})
}

func TestWatchFollowsReferencedFiles(t *testing.T) {
	watchCase(t, `{"rules": [{"url": "*", "stub": {"bodyFile": "body.json"}}]}`, map[string]string{"body.json": "one"},
		func(t *testing.T, write func(string, string), settle func() []observed) {
			write("body.json", "two")
			wantPlans(t, settle(), "dHdv") // base64 of "two"

			// A file that a mistake refers to can be created after the rules were saved.
			write("rules.json", `{"rules": [{"url": "*", "stub": {"bodyFile": "later.json"}}]}`)
			if got := settle(); len(got) != 1 || !strings.Contains(got[0].err, "later.json") {
				t.Fatalf("got %+v, want one error about later.json", got)
			}
			write("later.json", "three")
			wantPlans(t, settle(), "dGhyZWU=")
		})
}

func TestWatchReportsAMistakeOnceAndKeepsTheRules(t *testing.T) {
	const valid = `{"rules": [{"url": "https://a.invalid/one", "fail": "timedOut"}]}`
	const broken = `{"rules": [{"url": "https://a.invalid/one", "fail": "hoge"}]}`
	watchCase(t, valid, nil, func(t *testing.T, write func(string, string), settle func() []observed) {
		write("rules.json", broken)
		if got := settle(); len(got) != 1 || !strings.Contains(got[0].err, "hoge") {
			t.Fatalf("got %+v, want one error about hoge", got)
		}
		if got := settle(); len(got) != 0 {
			t.Errorf("the same mistake was reported again: %+v", got)
		}

		write("rules.json", valid)
		if got := settle(); len(got) != 0 {
			t.Errorf("undoing the mistake changed the rules: %+v", got)
		}

		write("rules.json", broken)
		if got := settle(); len(got) != 1 {
			t.Errorf("got %+v, want the mistake again after it was fixed in between", got)
		}
	})
}

func TestWatchIgnoresAHalfWrittenFile(t *testing.T) {
	watchCase(t, `{"rules": []}`, nil, func(t *testing.T, write func(string, string), settle func() []observed) {
		_ = settle()
		write("rules.json", `{"rules": [{"url": "https://a.inv`)
		time.Sleep(300 * time.Millisecond) // one look at the unfinished file
		synctest.Wait()
		write("rules.json", `{"rules": [{"url": "https://a.invalid/two", "fail": "timedOut"}]}`)
		wantPlans(t, settle(), "invalid/two")
	})
}

func TestLatest(t *testing.T) {
	t.Parallel()

	path := writeRules(t, `{"rules": [{"url": "https://a.invalid/one", "fail": "timedOut"}]}`, nil)
	rules, err := nethook.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()

	if err := os.WriteFile(path, []byte(`{"rules": [{"url": "https://a.invalid/two", "fail": "timedOut"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if plan := planOf(t, rules.Latest(), dir); !strings.Contains(plan, "invalid/two") {
		t.Errorf("plan = %s, want the new rule", plan)
	}

	if err := os.WriteFile(path, []byte(`{`), 0o600); err != nil {
		t.Fatal(err)
	}
	if plan := planOf(t, rules.Latest(), dir); !strings.Contains(plan, "invalid/one") {
		t.Errorf("plan = %s, want the rules from before the mistake", plan)
	}
}
