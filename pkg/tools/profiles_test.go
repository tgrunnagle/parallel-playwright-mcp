package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	// written, when set, runs after the state file is written and before
	// StorageState returns.
	written func()
}

func (c *storageStateContext) StorageState(opts ...playwright.BrowserContextStorageStateOptions) (*playwright.StorageState, error) {
	if len(opts) > 0 && opts[0].Path != nil {
		if err := os.WriteFile(*opts[0].Path, []byte(c.content), 0o644); err != nil {
			return nil, err
		}
	}
	if c.written != nil {
		c.written()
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
		err := (&ProfileConfig{Dir: dir}).save(&storageStateContext{content: "partial", err: errors.New("target closed")}, path)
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
		if err := (&ProfileConfig{Dir: dir}).save(&storageStateContext{content: `{"cookies":[]}`}, path); err != nil {
			t.Fatalf("save: %v", err)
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
		err := (&ProfileConfig{Dir: file}).save(&storageStateContext{}, filepath.Join(file, "edgar.json"))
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
		err := (&ProfileConfig{Dir: dir}).save(&storageStateContext{content: "{}"}, filepath.Join(dir, "edgar.json"))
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

// storageText is the result text of a profile tool's storage fault.
func storageText(op, name string) string {
	return "[-32603] Failed to " + op + " profile " + name + ": profile storage is unavailable; the server's log has the cause"
}

// TestSessionCreateProfileLoadErrors checks that session_create reports an
// unsafe profile directory or an unreadable profile, without its path, instead
// of starting a session without it.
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
		result := callTool(t, SessionCreateHandler(mgr, DefaultTimeoutConfig(), &ProfileConfig{Dir: dir}, true, nil), "session_create", map[string]any{"profile": "edgar"})
		text := extractTextContent(result.Content)
		if !result.IsError || text != storageText("load", "edgar") || strings.Contains(text, dir) {
			t.Errorf("result = %q (error %v), want %q", text, result.IsError, storageText("load", "edgar"))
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
		result := callTool(t, SessionCreateHandler(mgr, DefaultTimeoutConfig(), &ProfileConfig{Dir: dir}, true, nil), "session_create", map[string]any{"profile": "edgar"})
		text := extractTextContent(result.Content)
		if !result.IsError || text != storageText("load", "edgar") || strings.Contains(text, dir) {
			t.Errorf("result = %q (error %v), want %q", text, result.IsError, storageText("load", "edgar"))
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

	t.Run("NUL fails closed", func(t *testing.T) {
		base := filepath.Join(t.TempDir(), "profiles")
		cfg := &ProfileConfig{Dir: base, PerPrincipal: true}
		for _, p := range []auth.Principal{
			{Issuer: "https://idp.example", Subject: "x\x00y"},
			{Issuer: "https://idp.example\x00x", Subject: "y"},
		} {
			if path, bad := cfg.profilePath(ctxAs(p), "shop"); bad == nil {
				t.Errorf("profilePath(%q) = %s, want an error", p, path)
			}
			mgr := &mockSessionManager{getSessionFunc: func(string) (*session.BrowserSession, bool) {
				return &session.BrowserSession{ID: "sess-1", Context: &storageStateContext{content: "{}"}}, true
			}}
			for tool, h := range map[string]server.ToolHandlerFunc{
				"session_save_profile":   SessionSaveProfileHandler(mgr, DefaultTimeoutConfig(), cfg),
				"session_delete_profile": SessionDeleteProfileHandler(DefaultTimeoutConfig(), cfg),
				"session_list_profiles":  SessionListProfilesHandler(DefaultTimeoutConfig(), cfg),
			} {
				if r := callToolAs(t, p, h, tool, map[string]any{"sessionId": "sess-1", "profile": "shop"}); !r.IsError {
					t.Errorf("%s as %q succeeded: %s", tool, p, extractTextContent(r.Content))
				}
			}
		}
		if _, err := os.Stat(base); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a directory was created for a principal with NUL: %v", err)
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

	// A tampered principal directory fails both tools with the storage
	// error; checkProfileDir's error, which names the path, is logged.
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
			result := callToolAs(t, alice, SessionCreateHandler(mgr, DefaultTimeoutConfig(), cfg, true, nil), "session_create", map[string]any{"profile": "shop"})
			if text := extractTextContent(result.Content); !result.IsError || text != storageText("load", "shop") {
				t.Errorf("session_create = %q, want %q", text, storageText("load", "shop"))
			}
			if created {
				t.Error("session_create created a session despite the tampered directory")
			}

			result = callToolAs(t, alice, SessionSaveProfileHandler(mgr, DefaultTimeoutConfig(), cfg), "session_save_profile",
				map[string]any{"sessionId": "sess-1", "profile": "shop"})
			if text := extractTextContent(result.Content); !result.IsError || text != storageText("save", "shop") {
				t.Errorf("session_save_profile = %q, want %q", text, storageText("save", "shop"))
			}
		})
	}
}

// saveAs calls session_save_profile for profile from a session whose storage
// state is content.
func saveAs(t *testing.T, cfg *ProfileConfig, profile, content string) *mcp.CallToolResult {
	t.Helper()
	mgr := &mockSessionManager{getSessionFunc: func(string) (*session.BrowserSession, bool) {
		return &session.BrowserSession{ID: "sess-1", Context: &storageStateContext{content: content}}, true
	}}
	return callTool(t, SessionSaveProfileHandler(mgr, DefaultTimeoutConfig(), cfg), "session_save_profile",
		map[string]any{"sessionId": "sess-1", "profile": profile})
}

// createFrom calls session_create with profile and reports whether
// CreateSession was called.
func createFrom(t *testing.T, cfg *ProfileConfig, profile string) (*mcp.CallToolResult, bool) {
	t.Helper()
	created := false
	mgr := &mockSessionManager{createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
		created = true
		return &session.BrowserSession{ID: "sess-1"}, nil
	}}
	result := callTool(t, SessionCreateHandler(mgr, DefaultTimeoutConfig(), cfg, true, nil), "session_create", map[string]any{"profile": profile})
	return result, created
}

// profileFileNames lists the profile files in dir by name.
func profileFileNames(t *testing.T, dir string) []string {
	t.Helper()
	list, err := listProfileFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range list {
		names = append(names, p.Name)
	}
	return names
}

// TestProfileLimits checks session.maxProfileBytes on save and load, and
// session.maxProfilesPerPrincipal on saves under new names.
func TestProfileLimits(t *testing.T) {
	t.Run("size on save", func(t *testing.T) {
		dir := t.TempDir()
		cfg := &ProfileConfig{Dir: dir, MaxBytes: 16}
		exact := strings.Repeat("a", 16)
		if r := saveAs(t, cfg, "shop", exact); r.IsError {
			t.Fatalf("saving %d bytes: %s", len(exact), extractTextContent(r.Content))
		}
		r := saveAs(t, cfg, "shop", exact+"b")
		want := "[-32603] Profile limit reached: this session's sign-in state is 17 bytes, over session.maxProfileBytes (16)."
		if text := extractTextContent(r.Content); !r.IsError || text != want {
			t.Errorf("saving 17 bytes = %q, want %q", text, want)
		}
		if got, _ := os.ReadFile(filepath.Join(dir, "shop.json")); string(got) != exact {
			t.Errorf("profile = %q, want the earlier profile unchanged", got)
		}
		if left := tempFiles(t, dir); len(left) != 0 {
			t.Errorf("temporary files left behind: %v", left)
		}
	})

	t.Run("size on load", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "shop.json"), []byte(strings.Repeat("a", 17)), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := &ProfileConfig{Dir: dir, MaxBytes: 16}
		r, created := createFrom(t, cfg, "shop")
		want := "[-32603] Profile limit reached: profile shop is 17 bytes, over session.maxProfileBytes (16). Delete a profile with session_delete_profile."
		if text := extractTextContent(r.Content); !r.IsError || text != want {
			t.Errorf("session_create = %q, want %q", text, want)
		}
		if created {
			t.Error("CreateSession was called for a profile over the limit")
		}

		if err := os.WriteFile(filepath.Join(dir, "ok.json"), []byte(strings.Repeat("a", 16)), 0o600); err != nil {
			t.Fatal(err)
		}
		if r, created := createFrom(t, cfg, "ok"); !created {
			t.Errorf("a profile of exactly session.maxProfileBytes was not loaded: %s", extractTextContent(r.Content))
		}
	})

	t.Run("count", func(t *testing.T) {
		dir := t.TempDir()
		cfg := &ProfileConfig{Dir: dir, MaxCount: 2}
		for _, name := range []string{"one", "two"} {
			if r := saveAs(t, cfg, name, "{}"); r.IsError {
				t.Fatalf("saving %s: %s", name, extractTextContent(r.Content))
			}
		}
		r := saveAs(t, cfg, "three", "{}")
		want := "[-32603] Profile limit reached: the server holds its limit of session.maxProfilesPerPrincipal (2) saved profiles. Save under an existing name. Delete a profile with session_delete_profile."
		if text := extractTextContent(r.Content); !r.IsError || text != want {
			t.Errorf("saving a third name = %q, want %q", text, want)
		}
		if r := saveAs(t, cfg, "one", `{"cookies":[]}`); r.IsError {
			t.Errorf("replacing one at the limit: %s", extractTextContent(r.Content))
		}
		if names := profileFileNames(t, dir); !slices.Equal(names, []string{"one", "two"}) {
			t.Errorf("profiles = %v, want [one two]", names)
		}
		if left := tempFiles(t, dir); len(left) != 0 {
			t.Errorf("temporary files left behind: %v", left)
		}

		// Temporary files are not profile files, so they do not count.
		if err := os.WriteFile(filepath.Join(dir, ".three.json-1.tmp"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if r := saveAs(t, cfg, "one", "{}"); r.IsError {
			t.Errorf("replacing one beside a temporary file: %s", extractTextContent(r.Content))
		}
	})

	t.Run("count with auth names the caller", func(t *testing.T) {
		cfg := &ProfileConfig{Dir: t.TempDir(), PerPrincipal: true, MaxCount: 1}
		alice := auth.Principal{Issuer: "https://idp.example", Subject: "alice"}
		mgr := &mockSessionManager{getSessionFunc: func(string) (*session.BrowserSession, bool) {
			return &session.BrowserSession{ID: "sess-1", Context: &storageStateContext{content: "{}"}}, true
		}}
		save := SessionSaveProfileHandler(mgr, DefaultTimeoutConfig(), cfg)
		if r := callToolAs(t, alice, save, "session_save_profile", map[string]any{"sessionId": "sess-1", "profile": "one"}); r.IsError {
			t.Fatalf("first save: %s", extractTextContent(r.Content))
		}
		r := callToolAs(t, alice, save, "session_save_profile", map[string]any{"sessionId": "sess-1", "profile": "two"})
		if text := extractTextContent(r.Content); !r.IsError || !strings.Contains(text, "you hold your limit of session.maxProfilesPerPrincipal (1) saved profiles.") {
			t.Errorf("second name = %q, want the per-principal count error", text)
		}
	})

	t.Run("a directory over the limit still loads and replaces", func(t *testing.T) {
		dir := t.TempDir()
		names := []string{"a", "b", "c", "d", "e"}
		for _, name := range names {
			if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cfg := &ProfileConfig{Dir: dir, MaxCount: 2}
		for _, name := range names {
			path, bad := cfg.loadPath(context.Background(), name)
			if bad != nil || path != filepath.Join(dir, name+".json") {
				t.Errorf("loadPath(%s) = %q, %v", name, path, bad)
			}
			if r := saveAs(t, cfg, name, `{"cookies":[]}`); r.IsError {
				t.Errorf("replacing %s: %s", name, extractTextContent(r.Content))
			}
		}
		if r := saveAs(t, cfg, "f", "{}"); !r.IsError {
			t.Error("a sixth name was saved over the limit")
		}
	})

	t.Run("concurrent saves", func(t *testing.T) {
		dir := t.TempDir()
		cfg := &ProfileConfig{Dir: dir, MaxCount: 3}
		// Every save waits, with its temporary file written, until all ten
		// have written theirs, so all ten reach the count together.
		const saves = 10
		var written sync.WaitGroup
		written.Add(saves)
		barrier := func() {
			written.Done()
			written.Wait()
		}
		mgr := &mockSessionManager{getSessionFunc: func(string) (*session.BrowserSession, bool) {
			return &session.BrowserSession{ID: "sess-1", Context: &storageStateContext{content: "{}", written: barrier}}, true
		}}
		save := SessionSaveProfileHandler(mgr, DefaultTimeoutConfig(), cfg)
		var wg sync.WaitGroup
		for i := range saves {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _ = save(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{
					Name:      "session_save_profile",
					Arguments: map[string]any{"sessionId": "sess-1", "profile": fmt.Sprintf("p%d", i)},
				}})
			}()
		}
		wg.Wait()
		if names := profileFileNames(t, dir); len(names) != 3 {
			t.Errorf("profiles after ten concurrent saves = %v, want three", names)
		}
		if left := tempFiles(t, dir); len(left) != 0 {
			t.Errorf("temporary files left behind: %v", left)
		}
	})
}

// TestProfileFinalFile checks that a profile entry that is not a regular file
// is never read, written, or followed.
func TestProfileFinalFile(t *testing.T) {
	t.Run("symlink", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks need privileges on Windows")
		}
		dir := t.TempDir()
		target := filepath.Join(t.TempDir(), "target.json")
		if err := os.WriteFile(target, []byte("target"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "shop.json")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		cfg := &ProfileConfig{Dir: dir}

		r, created := createFrom(t, cfg, "shop")
		if text := extractTextContent(r.Content); !r.IsError || text != storageText("load", "shop") {
			t.Errorf("session_create = %q, want %q", text, storageText("load", "shop"))
		}
		if created {
			t.Error("a session was created from a symlinked profile")
		}

		r = saveAs(t, cfg, "shop", "new")
		if text := extractTextContent(r.Content); !r.IsError || text != storageText("save", "shop") {
			t.Errorf("session_save_profile = %q, want %q", text, storageText("save", "shop"))
		}
		if dest, err := os.Readlink(link); err != nil || dest != target {
			t.Errorf("link = %q, %v; want it unchanged", dest, err)
		}
		if got, _ := os.ReadFile(target); string(got) != "target" {
			t.Errorf("link target = %q, want it unchanged", got)
		}
		if left := tempFiles(t, dir); len(left) != 0 {
			t.Errorf("temporary files left behind: %v", left)
		}

		// Delete removes the link itself, not its target.
		r = callTool(t, SessionDeleteProfileHandler(DefaultTimeoutConfig(), cfg), "session_delete_profile", map[string]any{"profile": "shop"})
		if text := extractTextContent(r.Content); r.IsError || text != "Deleted profile: shop" {
			t.Errorf("session_delete_profile = %q", text)
		}
		if _, err := os.Lstat(link); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("link still present: %v", err)
		}
		if got, _ := os.ReadFile(target); string(got) != "target" {
			t.Errorf("link target = %q after delete, want it unchanged", got)
		}
	})

	t.Run("directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "shop.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		cfg := &ProfileConfig{Dir: dir}

		r, created := createFrom(t, cfg, "shop")
		if text := extractTextContent(r.Content); !r.IsError || text != storageText("load", "shop") {
			t.Errorf("session_create = %q, want %q", text, storageText("load", "shop"))
		}
		if created {
			t.Error("a session was created from a directory")
		}
		r = saveAs(t, cfg, "shop", "{}")
		if text := extractTextContent(r.Content); !r.IsError || text != storageText("save", "shop") {
			t.Errorf("session_save_profile = %q, want %q", text, storageText("save", "shop"))
		}
		r = callTool(t, SessionDeleteProfileHandler(DefaultTimeoutConfig(), cfg), "session_delete_profile", map[string]any{"profile": "shop"})
		if text := extractTextContent(r.Content); !r.IsError || text != storageText("delete", "shop") {
			t.Errorf("session_delete_profile = %q, want %q", text, storageText("delete", "shop"))
		}
		if info, err := os.Lstat(filepath.Join(dir, "shop.json")); err != nil || !info.IsDir() {
			t.Errorf("the directory was changed: %v", err)
		}
		if left := tempFiles(t, dir); len(left) != 0 {
			t.Errorf("temporary files left behind: %v", left)
		}
	})
}

// TestProfileErrorsCarryNoPath checks that a storage fault in any profile tool
// keeps the profile directory and the principal's hash out of the result, and
// puts them in the log.
func TestProfileErrorsCarryNoPath(t *testing.T) {
	alice := auth.Principal{Issuer: "https://idp.example", Subject: "alice"}
	hashOf := func(p auth.Principal) string {
		sum := sha256.Sum256([]byte(p.Issuer + "\x00" + p.Subject))
		return hex.EncodeToString(sum[:])
	}

	faults := []struct {
		name string
		// fault breaks dir, alice's profile directory, and returns the path
		// the log should name.
		fault func(t *testing.T, dir string) string
	}{
		{"directory is a file", func(t *testing.T, dir string) string {
			if err := os.WriteFile(dir, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
	}
	if runtime.GOOS != "windows" {
		faults = append(faults,
			struct {
				name  string
				fault func(t *testing.T, dir string) string
			}{"unsafe directory", func(t *testing.T, dir string) string {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(dir, 0o777); err != nil {
					t.Fatal(err)
				}
				return dir
			}},
		)
		if os.Geteuid() != 0 {
			faults = append(faults, struct {
				name  string
				fault func(t *testing.T, dir string) string
			}{"unreadable directory", func(t *testing.T, dir string) string {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(dir, 0o200); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
				return dir
			}})
		}
	}

	for _, f := range faults {
		t.Run(f.name, func(t *testing.T) {
			base := t.TempDir()
			cfg := &ProfileConfig{Dir: base, PerPrincipal: true}
			hash := hashOf(alice)
			logged := f.fault(t, filepath.Join(base, hash))

			var logs strings.Builder
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelError})))
			defer slog.SetDefault(prev)

			mgr := &mockSessionManager{getSessionFunc: func(string) (*session.BrowserSession, bool) {
				return &session.BrowserSession{ID: "sess-1", Context: &storageStateContext{content: "{}"}}, true
			}}
			calls := []struct {
				tool    string
				handler server.ToolHandlerFunc
				want    string
			}{
				{"session_create", SessionCreateHandler(mgr, DefaultTimeoutConfig(), cfg, true, nil), storageText("load", "shop")},
				{"session_save_profile", SessionSaveProfileHandler(mgr, DefaultTimeoutConfig(), cfg), storageText("save", "shop")},
				{"session_delete_profile", SessionDeleteProfileHandler(DefaultTimeoutConfig(), cfg), storageText("delete", "shop")},
				{"session_list_profiles", SessionListProfilesHandler(DefaultTimeoutConfig(), cfg), "[-32603] Failed to list profiles: profile storage is unavailable; the server's log has the cause"},
			}
			for _, c := range calls {
				logs.Reset()
				r := callToolAs(t, alice, c.handler, c.tool, map[string]any{"sessionId": "sess-1", "profile": "shop"})
				text := extractTextContent(r.Content)
				if !r.IsError || text != c.want {
					t.Errorf("%s = %q, want %q", c.tool, text, c.want)
				}
				if strings.Contains(text, base) || strings.Contains(text, hash) {
					t.Errorf("%s result names the server path: %q", c.tool, text)
				}
				// The text handler quotes the error, doubling a Windows path's
				// backslashes.
				quoted := strconv.Quote(logged)
				if n := strings.Count(logs.String(), "level=ERROR"); n != 1 || !strings.Contains(logs.String(), quoted[1:len(quoted)-1]) {
					t.Errorf("%s logged %d errors %q, want one naming %s", c.tool, n, logs.String(), logged)
				}
			}
		})
	}
}
