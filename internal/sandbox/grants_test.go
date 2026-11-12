package sandbox

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// useTempGrantStore points the record at a throwaway file so tests never touch
// the real ~/.icode/sandbox_grants.json.
func useTempGrantStore(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sandbox_grants.json")
	old := grantFilePath
	grantFilePath = path
	// The announcement queue is package state; a test that leaves an entry
	// behind would make the next one pass or fail for the wrong reason.
	TakeNewGrants()
	t.Cleanup(func() {
		grantFilePath = old
		TakeNewGrants()
	})
	return path
}

func TestGrantRecordRoundTrip(t *testing.T) {
	useTempGrantStore(t)
	a := t.TempDir()
	b := t.TempDir()

	if err := RecordGrant(a); err != nil {
		t.Fatalf("record a: %v", err)
	}
	if err := RecordGrant(b); err != nil {
		t.Fatalf("record b: %v", err)
	}

	grants, err := ListGrants()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(grants) != 2 {
		t.Fatalf("got %d grants, want 2: %+v", len(grants), grants)
	}
	seen := map[string]bool{}
	for _, g := range grants {
		seen[g.Path] = true
		if g.GrantedAt.IsZero() {
			t.Fatalf("grant %q has no timestamp", g.Path)
		}
	}
	if !seen[a] || !seen[b] {
		t.Fatalf("recorded paths are missing from %+v", grants)
	}
}

// TestGrantRecordIsIdempotent matters because ensureAccess runs on every
// command: a record that grew on each call would turn the settings list into an
// unusable log.
func TestGrantRecordIsIdempotent(t *testing.T) {
	useTempGrantStore(t)
	dir := t.TempDir()

	for i := 0; i < 3; i++ {
		if err := RecordGrant(dir); err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
	}
	grants, _ := ListGrants()
	if len(grants) != 1 {
		t.Fatalf("got %d grants, want 1", len(grants))
	}
}

func TestForgetGrantRemovesOnlyThatPath(t *testing.T) {
	useTempGrantStore(t)
	keep := t.TempDir()
	drop := t.TempDir()

	_ = RecordGrant(keep)
	_ = RecordGrant(drop)

	if err := ForgetGrant(drop); err != nil {
		t.Fatalf("forget: %v", err)
	}
	grants, _ := ListGrants()
	if len(grants) != 1 || grants[0].Path != keep {
		t.Fatalf("remaining grants = %+v, want only %q", grants, keep)
	}
}

// TestGrantPathMatchFollowsPlatform is the difference between a working undo
// button and one that silently no-ops because the user typed the path in a
// different case.
func TestGrantPathMatchFollowsPlatform(t *testing.T) {
	useTempGrantStore(t)
	dir := t.TempDir()

	if err := RecordGrant(dir); err != nil {
		t.Fatalf("record: %v", err)
	}
	other := dir
	if runtime.GOOS == "windows" {
		other = swapCase(dir)
	} else {
		other = dir + string(filepath.Separator) + "."
	}

	if err := ForgetGrant(other); err != nil {
		t.Fatalf("forget: %v", err)
	}
	grants, _ := ListGrants()
	if runtime.GOOS == "windows" {
		if len(grants) != 0 {
			t.Fatalf("case-different path did not match the recorded grant: %+v", grants)
		}
		return
	}
	if len(grants) != 1 {
		t.Fatalf("a different path removed the grant on %s: %+v", runtime.GOOS, grants)
	}
}

func swapCase(s string) string {
	b := []rune(s)
	for i, r := range b {
		if r >= 'a' && r <= 'z' {
			b[i] = r - 32
			continue
		}
		if r >= 'A' && r <= 'Z' {
			b[i] = r + 32
		}
	}
	return string(b)
}

// TestCorruptGrantFileDoesNotBlockConfinement: the record is bookkeeping. If it
// cannot be parsed, commands must still run — losing the list is bad, refusing
// to work is worse.
func TestCorruptGrantFileDoesNotBlockConfinement(t *testing.T) {
	path := useTempGrantStore(t)
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	grants, err := ListGrants()
	if err != nil {
		t.Fatalf("list over a corrupt file must not fail: %v", err)
	}
	if len(grants) != 0 {
		t.Fatalf("expected an empty list, got %+v", grants)
	}
}

// The record is the only evidence of which directories carry an ACE.
// Destroying it on a parse error would erase the user's undo trail, so the
// corrupt original is quarantined beside the fresh table instead of being
// overwritten.
func TestCorruptGrantFileIsQuarantined(t *testing.T) {
	path := useTempGrantStore(t)
	corrupt := []byte("{not json at all")
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}

	grants, err := ListGrants()
	if err != nil {
		t.Fatalf("list over a corrupt file must not fail: %v", err)
	}
	if len(grants) != 0 {
		t.Fatalf("expected an empty list, got %+v", grants)
	}
	quarantined, err := filepath.Glob(path + ".corrupt-*")
	if err != nil || len(quarantined) != 1 {
		t.Fatalf("the corrupt original was not preserved: %v (%v)", quarantined, err)
	}
	kept, err := os.ReadFile(quarantined[0])
	if err != nil || !bytes.Equal(kept, corrupt) {
		t.Fatalf("the quarantined copy does not preserve the original bytes: %q (%v)", kept, err)
	}
	// The next grant writes a fresh, well-formed record in the original's
	// place instead of failing forever.
	dir := t.TempDir()
	if err := RecordGrant(dir); err != nil {
		t.Fatalf("record after quarantine: %v", err)
	}
	grants, err = ListGrants()
	if err != nil || len(grants) != 1 || grants[0].Path != dir {
		t.Fatalf("a fresh record was not started: %+v (%v)", grants, err)
	}
}

// A read+execute grant is recorded like any other ACE — the settings list is
// the complete account of what this package changed on disk — but it is not
// announced, because read access on a tool directory is not something the
// user can act on mid-command.
func TestReadGrantIsRecordedWithItsKind(t *testing.T) {
	useTempGrantStore(t)
	dir := t.TempDir()

	if err := RecordReadGrant(dir); err != nil {
		t.Fatalf("record read grant: %v", err)
	}
	if got := TakeNewGrants(); len(got) != 0 {
		t.Fatalf("a read grant was announced: %v", got)
	}
	grants, err := ListGrants()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(grants) != 1 {
		t.Fatalf("got %d grants, want 1: %+v", len(grants), grants)
	}
	if grants[0].Kind != GrantKindRead {
		t.Fatalf("kind = %q, want %q", grants[0].Kind, GrantKindRead)
	}

	// A later full grant for the same path is a separate, wider entry and
	// must stay distinguishable in the list.
	if err := RecordGrant(dir); err != nil {
		t.Fatalf("record write grant: %v", err)
	}
	if got := TakeNewGrants(); len(got) != 1 || got[0] != dir {
		t.Fatalf("the write grant was not announced: %v", got)
	}
	grants, _ = ListGrants()
	if len(grants) != 2 {
		t.Fatalf("got %d grants, want distinct read and write entries: %+v", len(grants), grants)
	}

	// Revocation removes every ACE for the identity on that path, so the
	// bookkeeping drops both entries together.
	if err := ForgetGrant(dir); err != nil {
		t.Fatalf("forget: %v", err)
	}
	grants, _ = ListGrants()
	if len(grants) != 0 {
		t.Fatalf("forget left entries behind: %+v", grants)
	}
}

// "NUL" is a DOS device, not a path: normalising it would record a file under
// the working directory instead of the device, and the row could then never
// be matched or cleared again.
func TestDeviceGrantIsRecordedVerbatim(t *testing.T) {
	useTempGrantStore(t)

	if err := RecordDeviceGrant(nulDeviceName); err != nil {
		t.Fatalf("record device grant: %v", err)
	}
	if got := TakeNewGrants(); len(got) != 0 {
		t.Fatalf("a device grant was announced: %v", got)
	}
	grants, err := ListGrants()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(grants) != 1 || grants[0].Path != nulDeviceName {
		t.Fatalf("device grant was not stored verbatim: %+v", grants)
	}
	// Forgetting must take the device branch too, or the normalised lookup
	// misses the row and it survives every cleanup attempt.
	if err := ForgetGrant(nulDeviceName); err != nil {
		t.Fatalf("forget device grant: %v", err)
	}
	grants, _ = ListGrants()
	if len(grants) != 0 {
		t.Fatalf("device grant survived the forget: %+v", grants)
	}
}

func TestMissingGrantFileIsAnEmptyList(t *testing.T) {
	useTempGrantStore(t)

	grants, err := ListGrants()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(grants) != 0 {
		t.Fatalf("expected no grants, got %+v", grants)
	}
}

func TestRevokeRejectsAnEmptyPath(t *testing.T) {
	useTempGrantStore(t)
	if _, err := Revoke("   "); err == nil {
		t.Fatalf("revoke accepted an empty path")
	}
}

// TestRevokeCleansUpADeletedDirectory: the ACE disappeared with the directory,
// so the record must be removable too. Failing here would leave a row in
// settings that no action can ever clear.
func TestRevokeCleansUpADeletedDirectory(t *testing.T) {
	useTempGrantStore(t)
	dir := t.TempDir()
	if err := RecordGrant(dir); err != nil {
		t.Fatalf("record: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("remove dir: %v", err)
	}

	revoked, err := Revoke(dir)
	if err != nil {
		t.Fatalf("revoke on a deleted directory must not fail: %v", err)
	}
	if revoked {
		t.Fatalf("revoke claimed it changed a DACL that no longer exists")
	}
	grants, _ := ListGrants()
	if len(grants) != 0 {
		t.Fatalf("the record for a deleted directory survived: %+v", grants)
	}
}

// A grant is announced exactly once. Repeating it on every command that reuses
// the same workspace would train the user to ignore the line, which is the same
// as not showing it.
func TestEachGrantIsAnnouncedOnce(t *testing.T) {
	useTempGrantStore(t)
	dir := t.TempDir()

	if err := RecordGrant(dir); err != nil {
		t.Fatalf("record: %v", err)
	}
	first := TakeNewGrants()
	if len(first) != 1 || first[0] != dir {
		t.Fatalf("first announcement = %v, want [%s]", first, dir)
	}

	if err := RecordGrant(dir); err != nil {
		t.Fatalf("re-record: %v", err)
	}
	if again := TakeNewGrants(); len(again) != 0 {
		t.Fatalf("re-record was announced again: %v", again)
	}
}

// The record is the evidence. If it could not be written, the caller is told
// through a notice instead, and announcing a grant that is not on file would
// leave the user unable to find or revoke it.
func TestGrantThatCannotBeRecordedIsNotAnnounced(t *testing.T) {
	path := useTempGrantStore(t)
	// Point the store at a directory: every write to it fails.
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatalf("prepare: %v", err)
	}

	if err := RecordGrant(t.TempDir()); err == nil {
		t.Fatal("record reported success although it could not write the file")
	}
	if got := TakeNewGrants(); len(got) != 0 {
		t.Fatalf("unrecorded grant was announced: %v", got)
	}
}
