package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/mxschmitt/playwright-go"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// storageStateContext is a playwright.BrowserContext whose StorageState writes
// content to the requested path, then returns err.
type storageStateContext struct {
	playwright.BrowserContext
	content string
	err     error
}

func (c *storageStateContext) StorageState(opts ...playwright.BrowserContextStorageStateOptions) (*playwright.StorageState, error) {
	if len(opts) > 0 && opts[0].Path != nil {
		if err := os.WriteFile(*opts[0].Path, []byte(c.content), 0o644); err != nil {
			return nil, err
		}
	}
	return &playwright.StorageState{}, c.err
}

// tempFiles lists the temporary profile files left in dir.
func tempFiles(t *testing.T, dir string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, ".*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

func TestSaveProfile(t *testing.T) {
	t.Run("storage state error leaves the old profile and no temp file", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "edgar.json")
		if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := saveProfile(&storageStateContext{content: "partial", err: errors.New("target closed")}, path)
		if err == nil || !strings.Contains(err.Error(), "reading storage state: target closed") {
			t.Fatalf("err = %v, want a wrapped storage state error", err)
		}
		if got, _ := os.ReadFile(path); string(got) != "old" {
			t.Errorf("profile = %q, want the old profile untouched", got)
		}
		if left := tempFiles(t, dir); len(left) != 0 {
			t.Errorf("temporary files left behind: %v", left)
		}
	})

	t.Run("success replaces the profile with mode 0600", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "profiles")
		path := filepath.Join(dir, "edgar.json")
		if err := saveProfile(&storageStateContext{content: `{"cookies":[]}`}, path); err != nil {
			t.Fatalf("saveProfile: %v", err)
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != `{"cookies":[]}` {
			t.Errorf("profile = %q, %v", got, err)
		}
		if runtime.GOOS != "windows" {
			if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
				t.Errorf("profile mode = %04o, want 0600", info.Mode().Perm())
			}
			if info, _ := os.Stat(dir); info.Mode().Perm() != 0o700 {
				t.Errorf("created directory mode = %04o, want 0700", info.Mode().Perm())
			}
		}
		if left := tempFiles(t, dir); len(left) != 0 {
			t.Errorf("temporary files left behind: %v", left)
		}
	})

	t.Run("profile directory is a file", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		err := saveProfile(&storageStateContext{}, filepath.Join(file, "edgar.json"))
		if err == nil || !strings.Contains(err.Error(), "not a directory") {
			t.Errorf("err = %v, want a not-a-directory error", err)
		}
	})

	t.Run("unsafe directory is refused before writing", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("permission bits are not checked on Windows")
		}
		dir := t.TempDir()
		if err := os.Chmod(dir, 0o777); err != nil {
			t.Fatal(err)
		}
		err := saveProfile(&storageStateContext{content: "{}"}, filepath.Join(dir, "edgar.json"))
		if err == nil || !strings.Contains(err.Error(), "session.profileDir") {
			t.Fatalf("err = %v, want an error naming session.profileDir", err)
		}
		entries, _ := os.ReadDir(dir)
		if len(entries) != 0 {
			t.Errorf("files written to an unsafe directory: %v", entries)
		}
	})
}

func TestCheckProfileDir(t *testing.T) {
	base := t.TempDir()
	safe := filepath.Join(base, "safe")
	if err := os.Mkdir(safe, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(safe, link); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	tests := []struct {
		name    string
		dir     string
		mode    os.FileMode
		wantErr string
	}{
		{name: "missing directory passes", dir: filepath.Join(base, "missing")},
		{name: "private directory passes", dir: safe},
		{name: "symlink refused", dir: link, wantErr: "is a symlink"},
		{name: "file refused", dir: file, wantErr: "is not a directory"},
	}
	if runtime.GOOS != "windows" {
		tests = append(tests,
			struct {
				name    string
				dir     string
				mode    os.FileMode
				wantErr string
			}{name: "group-writable refused", dir: filepath.Join(base, "group"), mode: 0o770, wantErr: "writable by other users"},
			struct {
				name    string
				dir     string
				mode    os.FileMode
				wantErr string
			}{name: "world-writable refused", dir: filepath.Join(base, "world"), mode: 0o707, wantErr: "writable by other users"},
			struct {
				name    string
				dir     string
				mode    os.FileMode
				wantErr string
			}{name: "group-readable passes", dir: filepath.Join(base, "readable"), mode: 0o750},
		)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.mode != 0 {
				if err := os.Mkdir(tt.dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(tt.dir, tt.mode); err != nil {
					t.Fatal(err)
				}
			}
			err := checkProfileDir(tt.dir)
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("checkProfileDir = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) || !strings.Contains(err.Error(), "session.profileDir") {
				t.Errorf("checkProfileDir = %v, want an error naming session.profileDir containing %q", err, tt.wantErr)
			}
		})
	}
}

// TestSessionCreateProfileLoadErrors checks that session_create reports an
// unsafe profile directory or an unreadable profile instead of starting a
// session without it.
func TestSessionCreateProfileLoadErrors(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permission bits are not checked on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}

	t.Run("unsafe directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0o777); err != nil {
			t.Fatal(err)
		}
		created := false
		mgr := &mockSessionManager{createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
			created = true
			return &session.BrowserSession{ID: "sess-1"}, nil
		}}
		result := callTool(t, SessionCreateHandler(mgr, DefaultTimeoutConfig(), &ProfileConfig{Dir: dir}, true), "session_create", map[string]any{"profile": "edgar"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.Contains(text, "session.profileDir") {
			t.Errorf("result = %q (error %v), want an error naming session.profileDir", text, result.IsError)
		}
		if created {
			t.Error("a session was created despite the unsafe directory")
		}
	})

	t.Run("profile cannot be checked", func(t *testing.T) {
		// A directory without search permission makes stat fail with
		// permission denied rather than not-exist.
		dir := t.TempDir()
		if err := os.Chmod(dir, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		created := false
		mgr := &mockSessionManager{createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
			created = true
			return &session.BrowserSession{ID: "sess-1"}, nil
		}}
		result := callTool(t, SessionCreateHandler(mgr, DefaultTimeoutConfig(), &ProfileConfig{Dir: dir}, true), "session_create", map[string]any{"profile": "edgar"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.Contains(text, "Failed to read profile edgar") {
			t.Errorf("result = %q (error %v), want a failed-to-read error", text, result.IsError)
		}
		if created {
			t.Error("a session was created without the unreadable profile")
		}
	})
}

// callToolAs calls handler with a context carrying p.
func callToolAs(t *testing.T, p auth.Principal, handler server.ToolHandlerFunc, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := handler(auth.WithPrincipal(context.Background(), p), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: name, Arguments: args},
	})
	if err != nil {
		t.Fatalf("%s returned error: %v", name, err)
	}
	return result
}

// TestProfileDirPerPrincipal checks that with PerPrincipal each principal's
// profiles live in its own directory, and that checkProfileDir's rules apply
// to that directory on load and on save.
func TestProfileDirPerPrincipal(t *testing.T) {
	alice := auth.Principal{Issuer: "https://idp-a.example", Subject: "alice"}
	bob := auth.Principal{Issuer: "https://idp-a.example", Subject: "bob"}
	aliceOther := auth.Principal{Issuer: "https://idp-b.example", Subject: "alice"}
	principalDir := func(base string, p auth.Principal) string {
		sum := sha256.Sum256([]byte(p.Issuer + "\x00" + p.Subject))
		return filepath.Join(base, hex.EncodeToString(sum[:]))
	}
	ctxAs := func(p auth.Principal) context.Context { return auth.WithPrincipal(context.Background(), p) }

	t.Run("each principal resolves to its own directory", func(t *testing.T) {
		base := t.TempDir()
		cfg := &ProfileConfig{Dir: base, PerPrincipal: true}
		seen := map[string]bool{}
		for _, p := range []auth.Principal{alice, bob, aliceOther} {
			path, bad := cfg.profilePath(ctxAs(p), "shop")
			if bad != nil {
				t.Fatalf("profilePath(%v): %v", p, extractTextContent(bad.Content))
			}
			if want := filepath.Join(principalDir(base, p), "shop.json"); path != want {
				t.Errorf("profilePath(%v) = %s, want %s", p, path, want)
			}
			seen[path] = true
		}
		if len(seen) != 3 {
			t.Errorf("three principals share profile paths: %v", seen)
		}
	})

	t.Run("flat profiles are not visible", func(t *testing.T) {
		base := t.TempDir()
		if err := os.WriteFile(filepath.Join(base, "shop.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := &ProfileConfig{Dir: base, PerPrincipal: true}
		if path, bad := cfg.loadPath(ctxAs(alice), "shop"); bad != nil || path != "" {
			t.Errorf("loadPath = %q, %v; want a clean session", path, bad)
		}
	})

	t.Run("no principal fails closed", func(t *testing.T) {
		cfg := &ProfileConfig{Dir: t.TempDir(), PerPrincipal: true}
		if _, bad := cfg.profilePath(context.Background(), "shop"); bad == nil {
			t.Error("profilePath with no principal succeeded")
		}
	})

	t.Run("save creates the principal directory with mode 0700", func(t *testing.T) {
		base := filepath.Join(t.TempDir(), "profiles")
		cfg := &ProfileConfig{Dir: base, PerPrincipal: true}
		mgr := &mockSessionManager{getSessionFunc: func(string) (*session.BrowserSession, bool) {
			return &session.BrowserSession{ID: "sess-1", Context: &storageStateContext{content: `{"cookies":[]}`}}, true
		}}
		result := callToolAs(t, alice, SessionSaveProfileHandler(mgr, DefaultTimeoutConfig(), cfg), "session_save_profile",
			map[string]any{"sessionId": "sess-1", "profile": "shop"})
		if result.IsError {
			t.Fatalf("session_save_profile: %s", extractTextContent(result.Content))
		}
		dir := principalDir(base, alice)
		if _, err := os.Stat(filepath.Join(dir, "shop.json")); err != nil {
			t.Errorf("profile not written in alice's directory: %v", err)
		}
		if runtime.GOOS != "windows" {
			for _, d := range []string{base, dir} {
				if info, err := os.Stat(d); err != nil || info.Mode().Perm() != 0o700 {
					t.Errorf("%s: mode = %v, %v; want 0700", d, info.Mode().Perm(), err)
				}
			}
		}
		if _, err := os.Stat(filepath.Join(base, "shop.json")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a flat profile was written: %v", err)
		}
	})

	// A tampered principal directory fails both tools with the error
	// checkProfileDir gives for session.profileDir.
	tampered := []struct {
		name    string
		tamper  func(t *testing.T, dir string)
		wantErr string
	}{
		{"symlink", func(t *testing.T, dir string) {
			target := t.TempDir()
			if err := os.Symlink(target, dir); err != nil {
				t.Skipf("cannot create symlink: %v", err)
			}
		}, "is a symlink"},
	}
	if runtime.GOOS != "windows" {
		tampered = append(tampered, struct {
			name    string
			tamper  func(t *testing.T, dir string)
			wantErr string
		}{"group-writable", func(t *testing.T, dir string) {
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, 0o770); err != nil {
				t.Fatal(err)
			}
		}, "writable by other users"})
	}
	for _, tt := range tampered {
		t.Run(tt.name+" principal directory is refused", func(t *testing.T) {
			base := t.TempDir()
			dir := principalDir(base, alice)
			tt.tamper(t, dir)
			cfg := &ProfileConfig{Dir: base, PerPrincipal: true}
			want := checkProfileDir(dir)
			if want == nil || !strings.Contains(want.Error(), tt.wantErr) {
				t.Fatalf("checkProfileDir = %v, want %q", want, tt.wantErr)
			}

			created := false
			mgr := &mockSessionManager{
				createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
					created = true
					return &session.BrowserSession{ID: "sess-1"}, nil
				},
				getSessionFunc: func(string) (*session.BrowserSession, bool) {
					return &session.BrowserSession{ID: "sess-1", Context: &storageStateContext{content: "{}"}}, true
				},
			}
			result := callToolAs(t, alice, SessionCreateHandler(mgr, DefaultTimeoutConfig(), cfg, true), "session_create", map[string]any{"profile": "shop"})
			if text := extractTextContent(result.Content); !result.IsError || !strings.Contains(text, want.Error()) {
				t.Errorf("session_create = %q, want an error containing %q", text, want)
			}
			if created {
				t.Error("session_create created a session despite the tampered directory")
			}

			result = callToolAs(t, alice, SessionSaveProfileHandler(mgr, DefaultTimeoutConfig(), cfg), "session_save_profile",
				map[string]any{"sessionId": "sess-1", "profile": "shop"})
			if text := extractTextContent(result.Content); !result.IsError || !strings.Contains(text, want.Error()) {
				t.Errorf("session_save_profile = %q, want an error containing %q", text, want)
			}
		})
	}
}
