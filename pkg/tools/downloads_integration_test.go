//go:build integration

package tools

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// blobDownloadScript starts a download of an 8 MiB blob, with no network
// request, as a page could.
const blobDownloadScript = `(() => {
	const a = document.createElement("a");
	a.href = URL.createObjectURL(new Blob([new Uint8Array(8 << 20)]));
	a.download = "f.bin";
	document.body.appendChild(a);
	a.click();
	return "clicked";
})()`

// artifactFiles returns every file under the driver's playwright-artifacts-*
// directories in the system temporary directory.
func artifactFiles(t *testing.T) map[string]bool {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(os.TempDir(), "playwright-artifacts-*"))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]bool{}
	for _, dir := range dirs {
		_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				files[path] = true
			}
			return nil
		})
	}
	return files
}

// newArtifacts returns the artifact files present now that were not in before.
func newArtifacts(t *testing.T, before map[string]bool) []string {
	t.Helper()
	var added []string
	for path := range artifactFiles(t) {
		if !before[path] {
			added = append(added, path)
		}
	}
	return added
}

// TestDownloadsRefusedIntegration checks that on every engine a page's blob
// downloads write nothing to the server's disk, and that navigate to an
// attachment still reports the download error and writes nothing.
func TestDownloadsRefusedIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!DOCTYPE html><html><body>Page</body></html>"))
	})
	mux.HandleFunc("/attachment", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="data.bin"`)
		_, _ = w.Write(make([]byte, 1<<20))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	create := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigate := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	evaluate := EvaluateHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())

	for _, engine := range []string{"chromium", "firefox", "webkit"} {
		t.Run(engine, func(t *testing.T) {
			id := createSessionWith(t, create, map[string]any{"browserType": engine})
			defer mgr.CloseSession(context.Background(), id)
			sess, ok := mgr.GetSession(context.Background(), id)
			if !ok {
				t.Fatal("session not found")
			}
			downloads := make(chan playwright.Download, 4)
			sess.ActivePage().OnDownload(func(d playwright.Download) { downloads <- d })

			if r := callIntegrationTool(t, navigate, "navigate", map[string]any{"sessionId": id, "url": ts.URL + "/"}); r.IsError {
				t.Fatalf("navigate: %s", extractTextContent(r.Content))
			}

			t.Run("blob downloads write nothing", func(t *testing.T) {
				before := artifactFiles(t)
				for i := 0; i < 2; i++ {
					r := callIntegrationTool(t, evaluate, "evaluate", map[string]any{"sessionId": id, "expression": blobDownloadScript})
					if r.IsError {
						t.Fatalf("evaluate: %s", extractTextContent(r.Content))
					}
					select {
					case d := <-downloads:
						if path, err := d.Path(); err == nil {
							t.Errorf("download %d Path() = %q, want an error", i+1, path)
						}
					case <-time.After(15 * time.Second):
						t.Fatalf("download %d: no download event", i+1)
					}
				}
				if added := newArtifacts(t, before); len(added) != 0 {
					t.Errorf("blob downloads wrote files: %v", added)
				}
			})

			t.Run("navigate to an attachment", func(t *testing.T) {
				before := artifactFiles(t)
				r := callIntegrationTool(t, navigate, "navigate", map[string]any{"sessionId": id, "url": ts.URL + "/attachment"})
				text := extractTextContent(r.Content)
				if !r.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "URL starts a download; use fetch to read it") {
					t.Errorf("navigate to an attachment = %q (error %v), want the [-32004] download error", text, r.IsError)
				}
				// The refused download may still be announced; let it settle
				// before looking for files.
				select {
				case <-downloads:
				case <-time.After(2 * time.Second):
				}
				if added := newArtifacts(t, before); len(added) != 0 {
					t.Errorf("navigate to an attachment wrote files: %v", added)
				}
			})
		})
	}
}
