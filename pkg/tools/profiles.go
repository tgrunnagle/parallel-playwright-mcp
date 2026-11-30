package tools

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"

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
