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
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth"
	mcperrors "github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
)

// profileNamePattern is the set of valid profile names. It admits no path
// separator or dot, so a name cannot leave the profile directory.
var profileNamePattern = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

// profilesNotConfigured is the reason a profile tool gives when
// session.profileDir is empty.
const profilesNotConfigured = "profiles are not configured; the server operator must set session.profileDir (MCP_PROFILE_DIR)"

// ProfileConfig locates saved sign-ins (profiles): Playwright storage state
// files named <Dir>/<profile>.json. Without PerPrincipal, profiles are
// server-wide; any connection can load, overwrite, or delete any profile by
// name. With PerPrincipal, each principal's profiles are kept in its own
// directory, <Dir>/<hex sha256(iss NUL sub)>/<profile>.json, and no principal
// can reach another's, or the flat profiles saved with auth off.
//
// The directory a caller's profiles resolve in is its profile directory. A
// profile file is a regular file there named <name>.json with a valid profile
// name; the temporary files a save writes are not profile files.
type ProfileConfig struct {
	// Dir is the directory profiles are kept in. Empty disables profiles.
	Dir string
	// PerPrincipal keeps each principal's profiles apart. It is set when auth
	// is enabled.
	PerPrincipal bool
	// MaxBytes caps the size of a profile file, on save and on load. Zero
	// means no limit.
	MaxBytes int64
	// MaxCount caps the profile files one profile directory holds. Replacing
	// a profile is always allowed. Zero means no limit.
	MaxCount int

	// mu serializes the count and rename of a save with deletes, so
	// concurrent saves under new names cannot pass MaxCount together.
	mu sync.Mutex
}

// enabled reports whether profiles are configured.
func (c *ProfileConfig) enabled() bool {
	return c != nil && c.Dir != ""
}

// profilePath validates the profile argument and returns the file it names
// for ctx's caller. With profiles disabled, or for a name outside
// profileNamePattern, it returns a -32602 error instead; with PerPrincipal and
// no usable principal in ctx, an internal error.
func (c *ProfileConfig) profilePath(ctx context.Context, name string) (string, *mcp.CallToolResult) {
	if !c.enabled() {
		return "", paramErrorResult("profile", profilesNotConfigured)
	}
	if !profileNamePattern.MatchString(name) {
		return "", paramErrorResult("profile", fmt.Sprintf("invalid profile name %q: use 1 to 64 characters from a-z, 0-9, _ and -", name))
	}
	dir, err := c.callerDir(ctx)
	if err != nil {
		slog.Error("refusing profile", "profile", name, "error", err)
		return "", internalErrorResult("Failed to resolve profile %s: %v", name, err)
	}
	return filepath.Join(dir, name+".json"), nil
}

// callerDir returns ctx's caller's profile directory: Dir, or with
// PerPrincipal the principal's own directory under it. It fails closed when
// PerPrincipal is set and ctx carries no principal, or one whose issuer or
// subject holds a NUL byte, which would let two principals share a directory.
func (c *ProfileConfig) callerDir(ctx context.Context) (string, error) {
	if !c.PerPrincipal {
		return c.Dir, nil
	}
	p, ok := auth.PrincipalFromContext(ctx)
	if !ok {
		return "", errors.New("no authenticated principal in the request")
	}
	if strings.ContainsRune(p.Issuer, 0) || strings.ContainsRune(p.Subject, 0) {
		return "", errors.New("the principal's issuer or subject contains a NUL byte")
	}
	sum := sha256.Sum256([]byte(p.Issuer + "\x00" + p.Subject))
	return filepath.Join(c.Dir, hex.EncodeToString(sum[:])), nil
}

// checkDirs applies checkProfileDir to Dir and, with PerPrincipal, to dir, the
// principal's directory under it.
func (c *ProfileConfig) checkDirs(dir string) error {
	if err := checkProfileDir(c.Dir); err != nil {
		return err
	}
	if filepath.Clean(dir) != filepath.Clean(c.Dir) {
		return checkProfileDir(dir)
	}
	return nil
}

// checkProfileDir refuses a profile directory other local users could tamper
// with: a symlink, or one writable by group or others, where a user could swap
// the temporary file for a symlink and receive the cookies, or plant a forged
// profile. A directory that does not exist yet passes; a save creates it with
// mode 0700. Windows permission bits do not express this, so only the symlink
// and directory checks apply there.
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

// profileStorageUnavailable is the reason a profile tool gives for a storage
// fault. The cause, which may name a server path, goes to the log only.
const profileStorageUnavailable = "profile storage is unavailable; the server's log has the cause"

// profileErrorResult is a profile tool's [-32603] error, with text as given:
// the generic internal-error suggestion would repeat the pointer to the log.
func profileErrorResult(format string, args ...any) *mcp.CallToolResult {
	return mcp.NewToolResultError(fmt.Sprintf("[%d] ", mcperrors.CodeInternalError) + fmt.Sprintf(format, args...))
}

// profileStorageResult is the [-32603] error for a storage fault in a profile
// tool. The caller logs the cause.
func profileStorageResult(op, name string) *mcp.CallToolResult {
	return profileErrorResult("Failed to %s profile %s: %s", op, name, profileStorageUnavailable)
}

// profileLimitError reports a save or load refused by a profile limit.
type profileLimitError struct {
	// limit is the config key of the limit, for the log.
	limit string
	// text is the result text after "Profile limit reached: ".
	text string
}

func (e *profileLimitError) Error() string { return e.text }

// result renders the limit error as a [-32603] tool error, the way
// sessionLimitResult renders a session limit.
func (e *profileLimitError) result() *mcp.CallToolResult {
	return profileErrorResult("Profile limit reached: %s", e.text)
}

// deleteProfileClause names session_delete_profile in a limit error when it is
// served.
func deleteProfileClause() string {
	return mcperrors.ToolClause("session_delete_profile", " Delete a profile with session_delete_profile.")
}

// saveSizeError is the limit error for a session state over MaxBytes.
func (c *ProfileConfig) saveSizeError(size int64) *profileLimitError {
	return &profileLimitError{limit: "session.maxProfileBytes", text: fmt.Sprintf(
		"this session's sign-in state is %d bytes, over session.maxProfileBytes (%d).", size, c.MaxBytes)}
}

// loadSizeError is the limit error for a profile file over MaxBytes.
func (c *ProfileConfig) loadSizeError(name string, size int64) *profileLimitError {
	return &profileLimitError{limit: "session.maxProfileBytes", text: fmt.Sprintf(
		"profile %s is %d bytes, over session.maxProfileBytes (%d).", name, size, c.MaxBytes) + deleteProfileClause()}
}

// countError is the limit error for a save under a new name in a profile
// directory that holds MaxCount profile files.
func (c *ProfileConfig) countError() *profileLimitError {
	holder := "the server holds its"
	if c.PerPrincipal {
		holder = "you hold your"
	}
	return &profileLimitError{limit: "session.maxProfilesPerPrincipal", text: fmt.Sprintf(
		"%s limit of session.maxProfilesPerPrincipal (%d) saved profiles. Save under an existing name.", holder, c.MaxCount) + deleteProfileClause()}
}

// lstatProfile returns the final entry at path without following it: nil when
// there is none, and an error when it is anything but a regular file, such as
// a symlink or a directory, so a profile is never read or written through a
// link.
func lstatProfile(path string) (fs.FileInfo, error) {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("checking profile file: %w", err)
	case !info.Mode().IsRegular():
		return nil, fmt.Errorf("profile file %s is not a regular file (mode %s)", path, info.Mode())
	}
	return info, nil
}

// loadPath resolves the profile argument of session_create to the storage
// state file to load: "" when the profile has not been saved yet, so the
// first sign-in can create it. An invalid name or disabled profiles is a
// -32602 error; a profile over MaxBytes is a limit error; an unsafe directory
// or a profile entry that cannot be checked or is not a regular file is a
// storage error.
func (c *ProfileConfig) loadPath(ctx context.Context, name string) (string, *mcp.CallToolResult) {
	path, bad := c.profilePath(ctx, name)
	if bad != nil {
		return "", bad
	}
	if err := c.checkDirs(filepath.Dir(path)); err != nil {
		slog.Error("refusing profile directory", "tool", "session_create", "profile", name, "error", err)
		return "", profileStorageResult("load", name)
	}
	info, err := lstatProfile(path)
	if err != nil {
		slog.Error("failed to check profile", "tool", "session_create", "profile", name, "error", err)
		return "", profileStorageResult("load", name)
	}
	if info == nil {
		return "", nil
	}
	if c.MaxBytes > 0 && info.Size() > c.MaxBytes {
		slog.Debug("profile over the size limit", "tool", "session_create", "profile", name, "limit", "session.maxProfileBytes", "maxProfileBytes", c.MaxBytes, "bytes", info.Size())
		return "", c.loadSizeError(name, info.Size()).result()
	}
	return path, nil
}

// save writes the browser context's storage state, IndexedDB included, to
// path, a file profilePath returned, with mode 0600, after checking Dir and
// the principal's directory. Directories that do not exist yet are created
// with mode 0700. It writes a temporary file in the same directory and renames
// it over path, so a reader never sees a partial profile. A state over
// MaxBytes, or a new name in a directory holding MaxCount profile files,
// returns a *profileLimitError and leaves the directory as it was.
func (c *ProfileConfig) save(browserContext playwright.BrowserContext, path string) (err error) {
	dir := filepath.Dir(path)
	if err := c.checkDirs(dir); err != nil {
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
	// IndexedDB data that the Go StorageState struct has no field for. It
	// runs outside c.mu: it can take seconds.
	if _, err := browserContext.StorageState(playwright.BrowserContextStorageStateOptions{
		IndexedDB: playwright.Bool(true),
		Path:      playwright.String(tmpPath),
	}); err != nil {
		return fmt.Errorf("reading storage state: %w", err)
	}
	info, err := os.Lstat(tmpPath)
	if err != nil {
		return fmt.Errorf("checking temporary profile file: %w", err)
	}
	if c.MaxBytes > 0 && info.Size() > c.MaxBytes {
		return c.saveSizeError(info.Size())
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return fmt.Errorf("setting profile file mode: %w", err)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	existing, err := lstatProfile(path)
	if err != nil {
		return err
	}
	if existing == nil && c.MaxCount > 0 {
		profiles, err := listProfileFiles(dir)
		if err != nil {
			return err
		}
		if len(profiles) >= c.MaxCount {
			return c.countError()
		}
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("replacing profile file: %w", err)
	}
	return nil
}

// errNoProfile reports a delete of a name with no profile saved.
var errNoProfile = errors.New("no profile saved under this name")

// remove deletes the profile entry at path, a file profilePath returned,
// without following it: a regular file or a symlink is removed, anything else
// is an error. It returns errNoProfile when there is no entry.
func (c *ProfileConfig) remove(path string) error {
	if err := c.checkDirs(filepath.Dir(path)); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return errNoProfile
	case err != nil:
		return fmt.Errorf("checking profile file: %w", err)
	case !info.Mode().IsRegular() && info.Mode()&fs.ModeSymlink == 0:
		return fmt.Errorf("profile file %s is not a regular file (mode %s)", path, info.Mode())
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("removing profile file: %w", err)
	}
	return nil
}

// profileEntry is one profile file in a profile directory.
type profileEntry struct {
	Name    string `json:"name"`
	Bytes   int64  `json:"bytes"`
	SavedAt string `json:"savedAt"`
}

// listProfileFiles returns the profile files in dir, sorted by name: regular
// files named <name>.json with a valid profile name. A directory that does not
// exist holds none.
func listProfileFiles(dir string) ([]profileEntry, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading profile directory: %w", err)
	}
	var profiles []profileEntry
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !profileNamePattern.MatchString(name) || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			// Deleted since the directory was read.
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading profile file: %w", err)
		}
		profiles = append(profiles, profileEntry{
			Name:    name,
			Bytes:   info.Size(),
			SavedAt: info.ModTime().UTC().Format(time.RFC3339),
		})
	}
	sort.Slice(profiles, func(i, j int) bool { return profiles[i].Name < profiles[j].Name })
	return profiles, nil
}
