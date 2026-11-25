package skills

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// newSkillStage creates a sibling directory, so activation is a same-volume
// rename. A failed download can therefore never leave a half-written skill in
// the user's load path.
func newSkillStage(skillsDir string) (string, error) {
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		return "", err
	}
	return os.MkdirTemp(skillsDir, ".install-*")
}

// validateSkillDestination refuses to follow a pre-existing link or replace a
// non-directory. This also keeps preservation walks inside the old skill tree.
func validateSkillDestination(destRoot string) error {
	info, err := os.Lstat(destRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("skill destination is not a real directory: %s", destRoot)
	}
	return nil
}

// preserveUntrackedSkillFiles carries files the new archive does not replace
// into the staged tree. Reinstalls historically preserve user-added companion
// files; atomic replacement must retain that behaviour while still removing
// stale tracked files and making the switch all-or-nothing.
func preserveUntrackedSkillFiles(oldRoot, stage string, old *Provenance, downloaded map[string]string) error {
	if _, err := os.Lstat(oldRoot); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return filepath.WalkDir(oldRoot, func(fp string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(oldRoot, fp)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if rel == provenanceFile {
			return nil
		}
		if _, replaced := downloaded[rel]; replaced {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		// A file recorded by the previous provenance belongs to the old
		// package, not the user. Its absence from the new download means the
		// upstream removed it; carrying it forward would resurrect stale
		// content and invalidate the new manifest.
		if old != nil {
			if _, tracked := old.Files[rel]; tracked {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("refusing to preserve non-regular skill file: %s", rel)
		}
		target, err := safeJoin(stage, rel)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return copyRegularFile(fp, target)
	})
}

func copyRegularFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

// activateSkillDir replaces an installed skill with a fully prepared tree.
// The previous directory is retained until the rename succeeds and restored if
// activation fails, so the last working installation is never lost.
func activateSkillDir(stage, destRoot string) ([]string, error) {
	if err := validateSkillDestination(destRoot); err != nil {
		return nil, err
	}
	backup := ""
	if _, err := os.Lstat(destRoot); err == nil {
		tmp, err := os.MkdirTemp(filepath.Dir(destRoot), ".backup-*")
		if err != nil {
			return nil, err
		}
		backup = tmp
		if err := os.Remove(backup); err != nil {
			return nil, err
		}
		if err := os.Rename(destRoot, backup); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	if err := os.Rename(stage, destRoot); err != nil {
		if backup != "" {
			if restoreErr := os.Rename(backup, destRoot); restoreErr != nil {
				return nil, fmt.Errorf("activate skill: %v; restore previous installation: %w", err, restoreErr)
			}
		}
		return nil, err
	}
	if backup == "" {
		return nil, nil
	}
	if err := os.RemoveAll(backup); err != nil {
		return []string{fmt.Sprintf("新技能已启用，但旧版本备份清理失败（%s）：%v", filepath.Base(backup), err)}, nil
	}
	return nil, nil
}
