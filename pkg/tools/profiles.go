package tools

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mxschmitt/playwright-go"
)

// profileNamePattern is the set of valid profile names. It admits no path
// separator or dot, so a name cannot leave the profile directory.
var profileNamePattern = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

// ProfileConfig locates saved sign-ins (profiles): Playwright storage state
// files named <Dir>/<profile>.json. Profiles are server-wide; any connection
// can load or overwrite any profile by name.
type ProfileConfig struct {
	// Dir is the directory profiles are kept in. Empty disables profiles.
	Dir string
}

// enabled reports whether profiles are configured.
func (c *ProfileConfig) enabled() bool {
	return c != nil && c.Dir != ""
}

// profilePath validates the profile argument and returns the file it names.
// With profiles disabled, or for a name outside profileNamePattern, it returns
// a -32602 error instead.
func (c *ProfileConfig) profilePath(name string) (string, *mcp.CallToolResult) {
	if !c.enabled() {
		return "", paramErrorResult("profile", "profiles are not configured; the server operator must set session.profileDir (MCP_PROFILE_DIR)")
	}
	if !profileNamePattern.MatchString(name) {
		return "", paramErrorResult("profile", fmt.Sprintf("invalid profile name %q: use 1 to 64 characters from a-z, 0-9, _ and -", name))
	}
	return filepath.Join(c.Dir, name+".json"), nil
}

// checkProfileDir refuses a profile directory other local users could tamper
// with: a symlink, or one writable by group or others, where a user could swap
// the temporary file for a symlink and receive the cookies, or plant a forged
// profile. A directory that does not exist yet passes; saveProfile creates it
// with mode 0700. Windows permission bits do not express this, so only the
// symlink and directory checks apply there.
func checkProfileDir(dir string) error {
	info, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("checking session.profileDir: %w", err)
	case info.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("session.profileDir %s is a symlink; set it to the real directory", dir)
	case !info.IsDir():
		return fmt.Errorf("session.profileDir %s is not a directory", dir)
	case runtime.GOOS != "windows" && info.Mode().Perm()&0o022 != 0:
		return fmt.Errorf("session.profileDir %s is writable by other users (mode %04o); make it writable only by the server's user, for example mode 0700", dir, info.Mode().Perm())
	}
	return nil
}

// loadPath resolves the profile argument of session_create to the storage
// state file to load: "" when the profile has not been saved yet, so the
// first sign-in can create it. An invalid name or disabled profiles is a
// -32602 error; an unsafe directory or unreadable file is an internal error.
func (c *ProfileConfig) loadPath(name string) (string, *mcp.CallToolResult) {
	path, bad := c.profilePath(name)
	if bad != nil {
		return "", bad
	}
	if err := checkProfileDir(c.Dir); err != nil {
		slog.Error("refusing profile directory", "profile", name, "error", err)
		return "", internalErrorResult("Failed to load profile %s: %v", name, err)
	}
	existing, err := existingProfile(path)
	if err != nil {
		slog.Error("failed to read profile", "profile", name, "error", err)
		return "", internalErrorResult("Failed to read profile %s: %v", name, err)
	}
	return existing, nil
}

// existingProfile returns path when the profile file exists, or "" when it
// does not, so the first sign-in can create it.
func existingProfile(path string) (string, error) {
	_, err := os.Stat(path)
	switch {
	case err == nil:
		return path, nil
	case errors.Is(err, fs.ErrNotExist):
		return "", nil
	default:
		return "", err
	}
}

// saveProfile writes the browser context's storage state, IndexedDB included,
// to path with mode 0600. It writes a temporary file in the same directory and
// renames it over path, so a reader never sees a partial profile.
func saveProfile(browserContext playwright.BrowserContext, path string) (err error) {
	dir := filepath.Dir(path)
	if err := checkProfileDir(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating profile directory: %w", err)
	}
	// CreateTemp makes the file with mode 0600 before any state is written.
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return fmt.Errorf("creating temporary profile file: %w", err)
	}
	tmpPath := tmp.Name()
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("closing temporary profile file: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmpPath)
		}
	}()

	// Playwright writes its raw storage state to Path, which keeps the
	// IndexedDB data that the Go StorageState struct has no field for.
	if _, err := browserContext.StorageState(playwright.BrowserContextStorageStateOptions{
		IndexedDB: playwright.Bool(true),
		Path:      playwright.String(tmpPath),
	}); err != nil {
		return fmt.Errorf("reading storage state: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return fmt.Errorf("setting profile file mode: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("replacing profile file: %w", err)
	}
	return nil
}
