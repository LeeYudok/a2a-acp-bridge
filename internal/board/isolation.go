package board

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrInsecureStorage reports that board or lease storage allows group or other access.
var ErrInsecureStorage = errors.New("storage directory or file allows group or other access")

// CheckPrivatePermissions verifies that the board directory and existing state files
// restrict access to the daemon owner (no group or other permission bits).
func (b *Board) CheckPrivatePermissions() error {
	dir := filepath.Dir(b.path)
	if err := checkOwnerOnly(dir, true); err != nil {
		return err
	}
	for _, p := range []string{b.path, b.coordPath(), b.rolesPath(), b.auditPath()} {
		if err := checkOwnerOnly(p, false); err != nil {
			return err
		}
	}
	return nil
}

func checkOwnerOnly(path string, expectDir bool) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat storage path: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s: symlink not allowed: %w", filepath.Base(path), ErrInsecureStorage)
	}
	if expectDir && !info.IsDir() {
		return fmt.Errorf("%s: not a directory: %w", filepath.Base(path), ErrInsecureStorage)
	}
	if !expectDir && !info.Mode().IsRegular() {
		return fmt.Errorf("%s: not a regular file: %w", filepath.Base(path), ErrInsecureStorage)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s mode %04o: %w", filepath.Base(path), info.Mode().Perm(), ErrInsecureStorage)
	}
	return nil
}
