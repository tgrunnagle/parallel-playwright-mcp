package session

import (
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// newDocumentEvent is a main-frame "navigated" event for a committed new
// document; withRequest says whether the document came from a request.
func newDocumentEvent(url string, withRequest bool) map[string]any {
	doc := map[string]any{}
	if withRequest {
		doc["request"] = struct{}{}
	}
	return map[string]any{"url": url, "name": "", "newDocument": doc}
}

func TestShownDocument(t *testing.T) {
	status := func(t *testing.T, d *shownDocument) any {
		t.Helper()
		if code, ok := d.current(); ok {
			return code
		}
		return "none"
	}

	t.Run("commit takes the matching response", func(t *testing.T) {
		d := &shownDocument{}
		d.responded("https://a.test/page", 403, false)
		d.navigated(newDocumentEvent("https://a.test/page", true))
		if got := status(t, d); got != 403 {
			t.Errorf("status = %v, want 403", got)
		}
	})

	t.Run("redirect chain keeps the final response", func(t *testing.T) {
		d := &shownDocument{}
		d.responded("https://a.test/old", 302, false)
		d.responded("https://a.test/new", 200, false)
		d.navigated(newDocumentEvent("https://a.test/new", true))
		if got := status(t, d); got != 200 {
			t.Errorf("status = %v, want 200", got)
		}
	})

	t.Run("fragment in the committed URL still matches", func(t *testing.T) {
		d := &shownDocument{}
		d.responded("https://a.test/page", 200, false)
		d.navigated(newDocumentEvent("https://a.test/page#part", true))
		if got := status(t, d); got != 200 {
			t.Errorf("status = %v, want 200", got)
		}
	})

	t.Run("later script navigation replaces the record", func(t *testing.T) {
		d := &shownDocument{}
		d.responded("https://a.test/start", 200, false)
		d.navigated(newDocumentEvent("https://a.test/start", true))
		d.responded("https://a.test/sorry/", 429, false)
		d.navigated(newDocumentEvent("https://a.test/sorry/", true))
		if got := status(t, d); got != 429 {
			t.Errorf("status = %v, want 429", got)
		}
	})

	t.Run("document without a response clears the record", func(t *testing.T) {
		d := &shownDocument{}
		d.responded("https://a.test/page", 200, false)
		d.navigated(newDocumentEvent("https://a.test/page", true))
		d.navigated(newDocumentEvent("data:text/html,hi", false))
		if got := status(t, d); got != "none" {
			t.Errorf("status = %v, want none", got)
		}
	})

	t.Run("stale response for another URL does not apply", func(t *testing.T) {
		d := &shownDocument{}
		d.responded("https://a.test/page", 200, false)
		d.navigated(newDocumentEvent("https://a.test/page", true))
		// A download's response commits nothing and stays pending.
		d.responded("https://a.test/file.zip", 200, false)
		d.navigated(newDocumentEvent("about:blank", false))
		if got := status(t, d); got != "none" {
			t.Errorf("status = %v, want none", got)
		}
	})

	t.Run("same-document navigation leaves the record", func(t *testing.T) {
		d := &shownDocument{}
		d.responded("https://a.test/page", 404, false)
		d.navigated(newDocumentEvent("https://a.test/page", true))
		d.navigated(map[string]any{"url": "https://a.test/page#b", "name": ""})
		d.navigated(map[string]any{"url": "https://a.test/pushed", "name": "", "newDocument": nil})
		if got := status(t, d); got != 404 {
			t.Errorf("status = %v, want 404", got)
		}
	})

	t.Run("failed navigation leaves the record", func(t *testing.T) {
		d := &shownDocument{}
		d.responded("https://a.test/page", 200, false)
		d.navigated(newDocumentEvent("https://a.test/page", true))
		d.responded("https://a.test/download", 200, false)
		ev := newDocumentEvent("https://a.test/download", true)
		ev["error"] = "net::ERR_ABORTED"
		d.navigated(ev)
		if got := status(t, d); got != 200 {
			t.Errorf("status = %v, want 200", got)
		}
	})

	t.Run("no response yet", func(t *testing.T) {
		if got := status(t, &shownDocument{}); got != "none" {
			t.Errorf("status = %v, want none", got)
		}
	})

	// challenged is a record whose shown document answered 403 with
	// cf-mitigated: challenge.
	challenged := func(t *testing.T) *shownDocument {
		t.Helper()
		d := &shownDocument{}
		d.responded("https://a.test/page", 403, true)
		d.navigated(newDocumentEvent("https://a.test/page", true))
		if !d.isChallenged() {
			t.Fatal("a committed response with cf-mitigated: challenge did not mark the record")
		}
		return d
	}

	t.Run("challenge header marks the record at its commit", func(t *testing.T) {
		d := &shownDocument{}
		d.responded("https://a.test/page", 403, true)
		if d.isChallenged() {
			t.Error("a pending response marked the record before its commit")
		}
		challenged(t)
	})

	t.Run("later commit without the header clears the mark", func(t *testing.T) {
		d := challenged(t)
		d.responded("https://a.test/page", 200, false)
		d.navigated(newDocumentEvent("https://a.test/page", true))
		if d.isChallenged() {
			t.Error("a commit without the header kept the mark")
		}
	})

	t.Run("data: commit clears the mark", func(t *testing.T) {
		d := challenged(t)
		d.navigated(newDocumentEvent("data:text/html,hi", false))
		if d.isChallenged() {
			t.Error("a data: commit kept the mark")
		}
	})

	t.Run("commit with no response clears the mark", func(t *testing.T) {
		d := challenged(t)
		d.navigated(newDocumentEvent("https://a.test/other", true))
		if d.isChallenged() {
			t.Error("a commit with no response kept the mark")
		}
	})

	t.Run("fragment change keeps the mark", func(t *testing.T) {
		d := challenged(t)
		d.navigated(map[string]any{"url": "https://a.test/page#b", "name": ""})
		if !d.isChallenged() {
			t.Error("a fragment change cleared the mark")
		}
	})
}

func TestChallengeHeader(t *testing.T) {
	for _, tc := range []struct {
		headers map[string]string
		want    bool
	}{
		{map[string]string{"cf-mitigated": "challenge"}, true},
		{map[string]string{"cf-mitigated": "Challenge"}, true},
		{map[string]string{"cf-mitigated": " CHALLENGE "}, true},
		{map[string]string{"cf-mitigated": "block"}, false},
		{map[string]string{"server": "cloudflare"}, false},
		{nil, false},
	} {
		if got := challengeHeader(tc.headers); got != tc.want {
			t.Errorf("challengeHeader(%v) = %t, want %t", tc.headers, got, tc.want)
		}
	}
}

func TestShownDocumentStatusWithoutRecord(t *testing.T) {
	sess := &BrowserSession{Pages: map[string]playwright.Page{}}
	if code, known, tracked := sess.ShownDocumentStatus(&mockPage{}); known || tracked {
		t.Errorf("ShownDocumentStatus = %d, %t, %t; want an untracked page with no status", code, known, tracked)
	}
	if sess.ShownDocumentChallenged(&mockPage{}) {
		t.Error("ShownDocumentChallenged = true for an untracked page")
	}
}
