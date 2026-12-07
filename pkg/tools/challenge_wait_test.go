package tools

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/server"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// fakeChallengePage is a page for the challenge wait: each claim reports a
// new document when newDocuments says so, and each check returns the next of
// checks, repeating the last one.
type fakeChallengePage struct {
	mu           sync.Mutex
	checks       []blockCheck
	checked      int
	marks        int
	newDocuments bool
	closed       bool
}

func (p *fakeChallengePage) probe() challengeProbe {
	return challengeProbe{
		mark: func(context.Context) {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.marks++
		},
		claim: func(context.Context) bool {
			p.mu.Lock()
			defer p.mu.Unlock()
			return p.newDocuments
		},
		check: func(ctx context.Context) blockCheck {
			p.mu.Lock()
			defer p.mu.Unlock()
			if ctx.Err() != nil {
				return blockCheck{failed: true}
			}
			i := min(p.checked, len(p.checks)-1)
			p.checked++
			return p.checks[i]
		},
		closed: func() bool {
			p.mu.Lock()
			defer p.mu.Unlock()
			return p.closed
		},
	}
}

// Checks the fake page answers with.
var (
	managedCheck     = blockCheck{reason: `title "Just a moment..."`, challenge: &challenge{Vendor: vendorCloudflare, Kind: kindManaged}}
	unknownCheck     = blockCheck{reason: "response header cf-mitigated: challenge", challenge: &challenge{Vendor: vendorCloudflare, Kind: kindUnknown}}
	interactiveCheck = blockCheck{reason: `element iframe[src*="captcha"]`, challenge: &challenge{Vendor: vendorRecaptcha, Kind: kindInteractive}}
	blockedCheck     = blockCheck{reason: `title "Access Denied" with 20 characters of body text`, challenge: &challenge{Vendor: vendorUnknown, Kind: kindBlock}}
	failedCheck      = blockCheck{failed: true}
	cleanCheck       = blockCheck{}
	// loadingCheck is a clean check of a document still loading, whose
	// title may not be parsed yet.
	loadingCheck = blockCheck{loading: true}
)

func TestAwaitChallengeClear(t *testing.T) {
	interval := challengePollInterval
	challengePollInterval = 5 * time.Millisecond
	t.Cleanup(func() { challengePollInterval = interval })

	const budget = 300 * time.Millisecond

	t.Run("a check that fails after a commit does not clear the challenge", func(t *testing.T) {
		page := &fakeChallengePage{newDocuments: true, checks: []blockCheck{managedCheck, failedCheck, managedCheck}}
		res := awaitChallengeClear(context.Background(), page.probe(), managedCheck, budget)
		if !res.ran || res.cleared {
			t.Errorf("result = %+v, want a wait that ran and did not clear", res)
		}
		if res.last.reason != managedCheck.reason || res.last.failed {
			t.Errorf("last = %+v, want the last successful check, the managed challenge", res.last)
		}
		if res.waited < budget {
			t.Errorf("waited %v, want the whole budget %v", res.waited, budget)
		}
		if page.checked < 3 {
			t.Errorf("checked %d documents, want the wait to go on past the failed check", page.checked)
		}
	})

	t.Run("a clean check after a failed one clears it", func(t *testing.T) {
		page := &fakeChallengePage{newDocuments: true, checks: []blockCheck{managedCheck, failedCheck, cleanCheck}}
		res := awaitChallengeClear(context.Background(), page.probe(), managedCheck, budget)
		if !res.ran || !res.cleared || res.last != cleanCheck {
			t.Errorf("result = %+v, want a wait that cleared on the clean check", res)
		}
		if page.checked != 3 || res.waited >= budget {
			t.Errorf("checked %d documents in %v, want three before the budget ran out", page.checked, res.waited)
		}
	})

	t.Run("a clean check of a document still loading does not clear it", func(t *testing.T) {
		// After the mark, and after a claim whose document navigated again
		// before its check.
		for name, checks := range map[string][]blockCheck{
			"after the mark":  {loadingCheck, managedCheck},
			"after a claim":   {managedCheck, loadingCheck, managedCheck},
			"loading forever": {loadingCheck},
		} {
			page := &fakeChallengePage{newDocuments: true, checks: checks}
			res := awaitChallengeClear(context.Background(), page.probe(), managedCheck, budget)
			if !res.ran || res.cleared || res.last.reason != managedCheck.reason || res.last.loading {
				t.Errorf("%s: result = %+v, want a wait that did not clear and kept the managed challenge", name, res)
			}
		}

		page := &fakeChallengePage{newDocuments: true, checks: []blockCheck{loadingCheck, cleanCheck}}
		res := awaitChallengeClear(context.Background(), page.probe(), managedCheck, budget)
		if !res.cleared || page.checked != 2 {
			t.Errorf("result = %+v after %d checks, want cleared by the check of the loaded document", res, page.checked)
		}
	})

	t.Run("a second challenge page then the real page clears it", func(t *testing.T) {
		page := &fakeChallengePage{newDocuments: true, checks: []blockCheck{managedCheck, unknownCheck, cleanCheck}}
		if res := awaitChallengeClear(context.Background(), page.probe(), managedCheck, budget); !res.cleared {
			t.Errorf("result = %+v, want cleared", res)
		}
	})

	t.Run("a challenge that becomes interactive or a block ends the wait", func(t *testing.T) {
		for _, next := range []blockCheck{interactiveCheck, blockedCheck} {
			page := &fakeChallengePage{newDocuments: true, checks: []blockCheck{managedCheck, next}}
			res := awaitChallengeClear(context.Background(), page.probe(), managedCheck, budget)
			if !res.ran || res.cleared || res.last.challenge.Kind != next.challenge.Kind || res.waited >= budget {
				t.Errorf("after %s: result = %+v, want a wait ended early on it, not cleared", next.challenge.Kind, res)
			}
		}
	})

	t.Run("no new document waits out the budget", func(t *testing.T) {
		page := &fakeChallengePage{checks: []blockCheck{unknownCheck}}
		res := awaitChallengeClear(context.Background(), page.probe(), unknownCheck, budget)
		if !res.ran || res.cleared || res.waited < budget || res.last.reason != unknownCheck.reason {
			t.Errorf("result = %+v, want the budget spent and the challenge kept", res)
		}
		if page.marks != 1 || page.checked != 1 {
			t.Errorf("marks, checks = %d, %d; want the document marked and checked once", page.marks, page.checked)
		}
	})

	t.Run("a closed page ends the wait", func(t *testing.T) {
		page := &fakeChallengePage{closed: true, checks: []blockCheck{managedCheck}}
		res := awaitChallengeClear(context.Background(), page.probe(), managedCheck, budget)
		if !res.ran || res.cleared || res.waited >= budget {
			t.Errorf("result = %+v, want a wait that ended when the page closed", res)
		}
	})

	t.Run("the caller's context bounds the wait", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		page := &fakeChallengePage{checks: []blockCheck{managedCheck}}
		if res := awaitChallengeClear(ctx, page.probe(), managedCheck, time.Minute); !res.ran || res.waited >= budget {
			t.Errorf("result = %+v, want a wait that ended with the context", res)
		}
	})

	t.Run("no wait runs", func(t *testing.T) {
		for name, tc := range map[string]struct {
			initial blockCheck
			budget  time.Duration
		}{
			"interactive":  {interactiveCheck, budget},
			"block":        {blockedCheck, budget},
			"clean":        {cleanCheck, budget},
			"failed check": {failedCheck, budget},
			"no budget":    {managedCheck, 0},
		} {
			page := &fakeChallengePage{newDocuments: true, checks: []blockCheck{cleanCheck}}
			res := awaitChallengeClear(context.Background(), page.probe(), tc.initial, tc.budget)
			if res.ran || res.cleared || res.waitedMs() != nil || page.checked != 0 {
				t.Errorf("%s: result = %+v after %d checks, want no wait", name, res, page.checked)
			}
		}
	})

	t.Run("the result's check", func(t *testing.T) {
		ran := challengeWaitResult{ran: true, last: managedCheck}
		if got := ran.block(func() blockCheck { return cleanCheck }); got != cleanCheck {
			t.Errorf("block after a wait with a successful check = %+v, want that check", got)
		}
		if got := ran.block(func() blockCheck { return failedCheck }); got.reason != managedCheck.reason {
			t.Errorf("block after a wait with a failed check = %+v, want the wait's last successful check", got)
		}
		if got := ran.block(func() blockCheck { return loadingCheck }); got.reason != managedCheck.reason || got.loading {
			t.Errorf("block after a wait with a check of a loading document = %+v, want the wait's last conclusive check", got)
		}
		if got := (challengeWaitResult{}).block(func() blockCheck { return loadingCheck }); got != loadingCheck {
			t.Errorf("block with no wait and a loading document = %+v, want the check as it is", got)
		}
		if got := (challengeWaitResult{}).block(func() blockCheck { return failedCheck }); got != failedCheck {
			t.Errorf("block with no wait = %+v, want the check as it is", got)
		}
		cleared := challengeWaitResult{ran: true, cleared: true, last: cleanCheck}
		if !cleared.clearedWith(cleanCheck) {
			t.Error("clearedWith a clean reported check = false, want true")
		}
		if cleared.clearedWith(managedCheck) {
			t.Error("clearedWith a reported challenge = true, want false: challengeCleared must not sit beside a challenge")
		}
		if ran.clearedWith(cleanCheck) {
			t.Error("clearedWith after a wait that did not clear = true, want false")
		}
		if ms := (challengeWaitResult{ran: true}).waitedMs(); ms == nil || *ms != 1 {
			t.Errorf("waitedMs of a wait under a millisecond = %v, want 1", ms)
		}
	})
}

func TestChallengeWaitParam(t *testing.T) {
	configured := &ResponseConfig{ChallengeWait: 2 * time.Second}
	for _, tc := range []struct {
		name string
		args map[string]any
		cfg  *ResponseConfig
		want time.Duration
	}{
		{"absent takes the configured wait", map[string]any{}, configured, 2 * time.Second},
		{"null takes the configured wait", map[string]any{"challengeWaitMs": nil}, configured, 2 * time.Second},
		{"absent with no config takes the default", map[string]any{}, nil, DefaultChallengeWait},
		{"0 turns it off", map[string]any{"challengeWaitMs": float64(0)}, configured, 0},
		{"a value overrides", map[string]any{"challengeWaitMs": float64(1500)}, configured, 1500 * time.Millisecond},
		{"the largest value", map[string]any{"challengeWaitMs": float64(MaxTimeoutMs)}, configured, MaxTimeoutMs * time.Millisecond},
	} {
		got, err := challengeWaitArg(tc.args, tc.cfg)
		if err != nil || got != tc.want {
			t.Errorf("%s: challengeWaitArg = %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}

	bad := map[string]any{"-1": float64(-1), "too large": float64(MaxTimeoutMs + 1), "fraction": 1.5, "string": "1000", "bool": true}
	for name, value := range bad {
		if _, err := challengeWaitArg(map[string]any{"challengeWaitMs": value}, configured); err == nil {
			t.Errorf("%s: challengeWaitArg accepted %v", name, value)
		}
	}

	// Each tool that takes it refuses challengeWaitMs -1 with [-32602] naming
	// it, before the session is looked up.
	mgr := &mockSessionManager{
		getSessionFunc: func(string) (*session.BrowserSession, bool) {
			t.Error("session was looked up before validation")
			return nil, false
		},
	}
	tc, rc := DefaultTimeoutConfig(), DefaultResponseConfig()
	for name, handler := range map[string]server.ToolHandlerFunc{
		"navigate":                  NavigateHandler(mgr, tc, rc, nil),
		"go_back":                   GoBackHandler(mgr, tc, rc),
		"go_forward":                GoForwardHandler(mgr, tc, rc),
		"reload":                    ReloadHandler(mgr, tc, rc),
		"navigate_and_extract_text": NavigateAndExtractTextHandler(mgr, tc, rc, nil, nil),
	} {
		args := map[string]any{"sessionId": "sess-test", "url": "https://example.com/", "challengeWaitMs": float64(-1)}
		assertInvalidParams(t, callTool(t, handler, name, args), "challengeWaitMs")
	}
}
