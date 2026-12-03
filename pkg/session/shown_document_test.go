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
		d.responded("https://a.test/page", 403)
		d.navigated(newDocumentEvent("https://a.test/page", true))
		if got := status(t, d); got != 403 {
			t.Errorf("status = %v, want 403", got)
		}
	})

	t.Run("redirect chain keeps the final response", func(t *testing.T) {
		d := &shownDocument{}
		d.responded("https://a.test/old", 302)
		d.responded("https://a.test/new", 200)
		d.navigated(newDocumentEvent("https://a.test/new", true))
		if got := status(t, d); got != 200 {
			t.Errorf("status = %v, want 200", got)
		}
	})

	t.Run("fragment in the committed URL still matches", func(t *testing.T) {
		d := &shownDocument{}
		d.responded("https://a.test/page", 200)
		d.navigated(newDocumentEvent("https://a.test/page#part", true))
		if got := status(t, d); got != 200 {
			t.Errorf("status = %v, want 200", got)
		}
	})

	t.Run("later script navigation replaces the record", func(t *testing.T) {
		d := &shownDocument{}
		d.responded("https://a.test/start", 200)
		d.navigated(newDocumentEvent("https://a.test/start", true))
		d.responded("https://a.test/sorry/", 429)
		d.navigated(newDocumentEvent("https://a.test/sorry/", true))
		if got := status(t, d); got != 429 {
			t.Errorf("status = %v, want 429", got)
		}
	})

	t.Run("document without a response clears the record", func(t *testing.T) {
		d := &shownDocument{}
		d.responded("https://a.test/page", 200)
		d.navigated(newDocumentEvent("https://a.test/page", true))
		d.navigated(newDocumentEvent("data:text/html,hi", false))
		if got := status(t, d); got != "none" {
			t.Errorf("status = %v, want none", got)
		}
	})

	t.Run("stale response for another URL does not apply", func(t *testing.T) {
		d := &shownDocument{}
		d.responded("https://a.test/page", 200)
		d.navigated(newDocumentEvent("https://a.test/page", true))
		// A download's response commits nothing and stays pending.
		d.responded("https://a.test/file.zip", 200)
		d.navigated(newDocumentEvent("about:blank", false))
		if got := status(t, d); got != "none" {
			t.Errorf("status = %v, want none", got)
		}
	})

	t.Run("same-document navigation leaves the record", func(t *testing.T) {
		d := &shownDocument{}
		d.responded("https://a.test/page", 404)
		d.navigated(newDocumentEvent("https://a.test/page", true))
		d.navigated(map[string]any{"url": "https://a.test/page#b", "name": ""})
		d.navigated(map[string]any{"url": "https://a.test/pushed", "name": "", "newDocument": nil})
		if got := status(t, d); got != 404 {
			t.Errorf("status = %v, want 404", got)
		}
	})

	t.Run("failed navigation leaves the record", func(t *testing.T) {
		d := &shownDocument{}
		d.responded("https://a.test/page", 200)
		d.navigated(newDocumentEvent("https://a.test/page", true))
		d.responded("https://a.test/download", 200)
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
}

func TestShownDocumentStatusWithoutRecord(t *testing.T) {
	sess := &BrowserSession{Pages: map[string]playwright.Page{}}
	if code, known, tracked := sess.ShownDocumentStatus(&mockPage{}); known || tracked {
		t.Errorf("ShownDocumentStatus = %d, %t, %t; want an untracked page with no status", code, known, tracked)
	}
}
