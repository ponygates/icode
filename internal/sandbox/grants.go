package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// The kind of ACE a grant records. Older records carry no kind and are
// treated as write grants, which is all this package wrote back then.
const (
	// GrantKindWrite marks a full, inheritable ACE on a working directory.
	GrantKindWrite = "write"
	// GrantKindRead marks a read+execute ACE on a toolchain install
	// directory that only has to serve as an image source.
	GrantKindRead = "read"
)

// nulDeviceName is the DOS device the Windows backend grants so confined Go
// toolchains can open os.DevNull while computing build IDs. It is recorded
// verbatim: a device has no filesystem path to normalise, and normalising
// "NUL" would point the record at a file that does not exist.
const nulDeviceName = "NUL"

// Grant records that an access-control entry for the sandbox identity was
// written into a directory on disk.
//
// Confinement is not free: to let a confined process use a project directory
// as its working directory, the backend has to add an inheritable ACE to that
// directory's DACL. That is a lasting change to the user's filesystem, made
// outside their view. Keeping the list lets settings show exactly what was
// changed and offer a one-click undo, which is the difference between a
// boundary the user consented to and one they can only discover with icacls.
type Grant struct {
	Path string `json:"path"`
	// Kind distinguishes a full write grant from a read+execute grant on a
	// toolchain directory. It is omitted for the write kind to keep older
	// JSON readers and records byte-compatible.
	Kind      string    `json:"kind,omitempty"`
	GrantedAt time.Time `json:"granted_at"`
}

// grantFilePath is a variable so tests can point the store at a temp file.
var grantFilePath = defaultGrantFilePath()

func defaultGrantFilePath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".icode", "sandbox_grants.json")
}

var grantMu sync.Mutex

// grantStore mirrors the JSON file on disk.
type grantStore struct {
	Grants []Grant `json:"grants"`
}

// samePath compares two absolute paths the way the platform does. Windows
// paths are case-insensitive, so a grant recorded as C:\Work and revoked as
// c:\work must be the same entry, otherwise revocation silently no-ops.
func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// normalizeGrantPath canonicalises a path before it is stored. An empty result
// means the path could not be resolved and must not be recorded.
func normalizeGrantPath(dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	return filepath.Clean(abs)
}

func readGrants() (grantStore, error) {
	var st grantStore
	path := grantFilePath
	if path == "" {
		return st, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st, nil
		}
		return st, err
	}
	if len(b) == 0 {
		return st, nil
	}
	if err := json.Unmarshal(b, &st); err != nil {
		// A corrupt file must not block confinement. It also must not be
		// silently destroyed: it is the only evidence of which directories
		// carry an ACE, and the ACEs themselves are still in the DACLs. Keep
		// the original beside the record under a timestamped name so it can
		// be inspected or recovered by hand, then start a fresh table — the
		// next grant for the same path rewrites the entry anyway.
		quarantine := fmt.Sprintf("%s.corrupt-%d", path, time.Now().Unix())
		if rerr := os.Rename(path, quarantine); rerr != nil {
			log.Printf("sandbox: grant record %s is corrupt (%v) and could not be quarantined: %v", path, err, rerr)
		} else {
			log.Printf("sandbox: grant record %s was corrupt (%v); the original was kept as %s and a fresh record was started", path, err, quarantine)
		}
		return grantStore{}, nil
	}
	return st, nil
}

func writeGrants(st grantStore) error {
	path := grantFilePath
	if path == "" {
		return errors.New("sandbox: cannot locate a home directory for the grant record")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("sandbox: create grant record directory: %w", err)
	}
	sort.Slice(st.Grants, func(i, j int) bool { return st.Grants[i].Path < st.Grants[j].Path })
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	// Write-then-rename: a crash mid-write would otherwise leave a truncated
	// file, and this record is the only evidence of what was changed.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return fmt.Errorf("sandbox: write grant record: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("sandbox: replace grant record: %w", err)
	}
	return nil
}

// recordGrant notes that path now carries an ACE of the given kind. announce
// adds the path to the once-only queue shown next to a command's output; read
// grants land on toolchain install directories on first use and would be pure
// noise there.
func recordGrant(path, kind string, announce bool) error {
	if path == "" {
		return nil
	}
	grantMu.Lock()
	defer grantMu.Unlock()
	st, err := readGrants()
	if err != nil {
		return err
	}
	for i := range st.Grants {
		if samePath(st.Grants[i].Path, path) && grantKindOf(st.Grants[i].Kind) == kind {
			return nil
		}
	}
	st.Grants = append(st.Grants, Grant{Path: path, Kind: kind, GrantedAt: time.Now().UTC()})
	if err := writeGrants(st); err != nil {
		return err
	}
	if announce {
		newGrantMu.Lock()
		newGrants = append(newGrants, path)
		newGrantMu.Unlock()
	}
	return nil
}

// grantKindOf normalises a stored kind: records written before the field
// existed are write grants, because read grants were not written then.
func grantKindOf(kind string) string {
	if kind == GrantKindRead {
		return GrantKindRead
	}
	return GrantKindWrite
}

// RecordGrant notes that dir now carries a full, inheritable ACE for the
// sandbox identity. Re-recording an existing path refreshes nothing but is
// not an error, so callers never have to check first.
func RecordGrant(dir string) error {
	path := normalizeGrantPath(dir)
	if path == "" {
		return nil
	}
	return recordGrant(path, GrantKindWrite, true)
}

// RecordReadGrant notes that dir now carries a read+execute ACE — the least
// access that makes an installed toolchain loadable inside the container. It
// is recorded like any other ACE so the settings list stays complete, but not
// announced: read access on a tool directory is not something the user can
// act on mid-command.
func RecordReadGrant(dir string) error {
	path := normalizeGrantPath(dir)
	if path == "" {
		return nil
	}
	return recordGrant(path, GrantKindRead, false)
}

// RecordDeviceGrant notes an ACE on a DOS device, such as the NUL fixup the
// Windows backend needs for confined build toolchains. The name is stored
// verbatim: a device has no filesystem path, and normalising it would record
// a path under the working directory instead of the device.
func RecordDeviceGrant(name string) error {
	if strings.TrimSpace(name) == "" {
		return nil
	}
	return recordGrant(name, GrantKindWrite, false)
}

// newGrants holds directories granted since the caller last asked. A confined
// command changes the user's disk as a side effect of being run, and the user
// is looking at that command's output at that exact moment — which makes it the
// one place where a note is both useful and impossible to miss. Settings shows
// the full list; this is what makes the first change visible without opening
// settings at all.
var (
	newGrantMu sync.Mutex
	newGrants  []string
)

// TakeNewGrants returns the directories granted since the previous call and
// clears the list, so each grant is announced exactly once. A command that
// reuses an existing grant reports nothing.
func TakeNewGrants() []string {
	newGrantMu.Lock()
	defer newGrantMu.Unlock()
	if len(newGrants) == 0 {
		return nil
	}
	out := newGrants
	newGrants = nil
	return out
}

// GrantNotice renders the line shown to the user when a command caused a grant.
// It names the undo path: a permission the user cannot find is one they cannot
// reasonably be said to have agreed to.
func GrantNotice(granted []string) string {
	if len(granted) == 0 {
		return ""
	}
	return "沙箱已为以下目录添加访问权限（在隔离中运行命令所需，可在「设置 → 沙箱」撤销）：" +
		strings.Join(granted, "、")
}

// ForgetGrant drops dir from the record without touching its DACL. Callers
// pair it with a real revocation; on its own it would hide a live grant.
func ForgetGrant(dir string) error {
	// Device entries are recorded verbatim; normalising "NUL" would produce
	// a path under the working directory that never matches the record.
	if isDeviceGrant(dir) {
		return forgetGrantEntry(dir)
	}
	path := normalizeGrantPath(dir)
	if path == "" {
		return nil
	}
	return forgetGrantEntry(path)
}

// isDeviceGrant reports whether path is a recorded DOS device rather than a
// filesystem location.
func isDeviceGrant(path string) bool {
	return path == nulDeviceName
}

// forgetGrantEntry drops one recorded path or device name without touching
// its DACL.
func forgetGrantEntry(path string) error {
	grantMu.Lock()
	defer grantMu.Unlock()
	st, err := readGrants()
	if err != nil {
		return err
	}
	kept := st.Grants[:0]
	for _, g := range st.Grants {
		if !samePath(g.Path, path) {
			kept = append(kept, g)
		}
	}
	if len(kept) == len(st.Grants) {
		return nil
	}
	st.Grants = kept
	return writeGrants(st)
}

// ListGrants returns the recorded grants, newest first. A missing record is an
// empty list, not an error: most users will never have granted anything.
func ListGrants() ([]Grant, error) {
	grantMu.Lock()
	defer grantMu.Unlock()
	st, err := readGrants()
	if err != nil {
		return nil, err
	}
	out := make([]Grant, len(st.Grants))
	copy(out, st.Grants)
	sort.Slice(out, func(i, j int) bool { return out[i].GrantedAt.After(out[j].GrantedAt) })
	return out, nil
}

// recordFailure remembers why the grant record could not be written, so the
// settings page can say that a directory was granted but is not listed. The
// ACE is already in the DACL at that point; failing the command would punish
// the user for a bookkeeping error, so the failure is surfaced instead.
var recordFailure struct {
	mu  sync.Mutex
	msg string
}

func noteRecordFailure(dir string, err error) {
	recordFailure.mu.Lock()
	recordFailure.msg = fmt.Sprintf("granted sandbox access to %s but could not record it: %v", dir, err)
	recordFailure.mu.Unlock()
}

func recordFailureNotice() string {
	recordFailure.mu.Lock()
	defer recordFailure.mu.Unlock()
	return recordFailure.msg
}

// pathForgetter is implemented by backends that cache grants in memory. The
// cache exists to avoid re-reading a DACL on every command; it must be
// invalidated when the grant is revoked from outside that path.
type pathForgetter interface {
	forgetPath(string)
}

func forgetActivePath(path string) {
	if f, ok := Active().(pathForgetter); ok {
		f.forgetPath(path)
	}
}

// RevokeWorkspace is the path-only form of Revoke, for callers that do not
// care whether anything was actually removed.
func RevokeWorkspace(dir string) error {
	_, err := Revoke(dir)
	return err
}

// Revoke works out whether dir currently carries an ACE for the sandbox
// identity, removes it, and only then forgets the record. The order matters:
// dropping the record first would leave an unreported grant behind if the
// DACL update failed.
//
// Reports granted=false when there was nothing to remove, so the UI can say
// "already clean" instead of implying it changed something.
func Revoke(dir string) (granted bool, err error) {
	// A recorded device entry (the NUL fixup) has no path to normalise and
	// no directory to stat: revoke the ACE through the platform hook and
	// drop the record verbatim.
	if isDeviceGrant(dir) {
		had, err := revokePlatform(dir)
		if err != nil {
			return false, err
		}
		if err := forgetGrantEntry(dir); err != nil {
			return had, err
		}
		return had, nil
	}
	path := normalizeGrantPath(dir)
	if path == "" {
		return false, fmt.Errorf("sandbox: %q is not a usable path", dir)
	}
	// A directory that no longer exists took its ACE with it. Reporting an
	// error here would leave a permanent, unremovable row in settings — the
	// user deletes a project, and the record can never be cleaned up.
	if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
		forgetActivePath(path)
		if ferr := ForgetGrant(path); ferr != nil {
			return false, ferr
		}
		return false, nil
	}
	had, err := revokePlatform(path)
	if err != nil {
		return false, err
	}
	// The in-process cache must forget the path too. Without this the runner
	// still believes it granted access, skips the DACL check on the next
	// command, and the command fails with a bare access-denied error.
	forgetActivePath(path)
	if err := ForgetGrant(path); err != nil {
		return had, err
	}
	return had, nil
}
