package datadir

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMigrateMovesLegacyDirAndLeavesLink(t *testing.T) {
	share := t.TempDir()
	legacy := filepath.Join(share, legacyName)
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "a2a_board.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := migrate(share)
	if err != nil {
		t.Fatalf("migrate 실패: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a2a_board.json")); err != nil {
		t.Fatalf("새 폴더에 보드가 없음: %v", err)
	}
	if target, err := os.Readlink(legacy); err != nil || target != dir {
		t.Fatalf("옛 경로 심링크 = %q, %v", target, err)
	}
	if again, err := migrate(share); err != nil || again != dir {
		t.Fatalf("두 번째 migrate = %q, %v", again, err)
	}
}

func TestMigrateWithoutLegacyKeepsNewPath(t *testing.T) {
	share := t.TempDir()
	dir, err := migrate(share)
	if err != nil || dir != filepath.Join(share, name) {
		t.Fatalf("migrate = %q, %v", dir, err)
	}
}

func TestLinkLegacyReplacesRecreatedEmptyDir(t *testing.T) {
	share := t.TempDir()
	dir, legacy := filepath.Join(share, name), filepath.Join(share, legacyName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(legacy, 0o700); err != nil { // 옛 프로세스가 다시 만든 빈 폴더
		t.Fatal(err)
	}
	if err := linkLegacy(dir, legacy); err != nil {
		t.Fatalf("linkLegacy 실패: %v", err)
	}
	if target, _ := os.Readlink(legacy); target != dir {
		t.Fatalf("심링크 대상 = %q", target)
	}
}

func TestLinkLegacyRefusesNonEmptyDir(t *testing.T) {
	share := t.TempDir()
	dir, legacy := filepath.Join(share, name), filepath.Join(share, legacyName)
	_ = os.MkdirAll(dir, 0o700)
	_ = os.MkdirAll(legacy, 0o700)
	_ = os.WriteFile(filepath.Join(legacy, "a2a_board.json"), []byte("{}"), 0o600)
	if err := linkLegacy(dir, legacy); err == nil {
		t.Fatal("내용이 있는 옛 폴더를 덮어씀")
	}
}

func TestMigrateWhenAnotherProcessAlreadyMoved(t *testing.T) {
	share := t.TempDir()
	dir, legacy := filepath.Join(share, name), filepath.Join(share, legacyName)
	_ = os.MkdirAll(dir, 0o700)
	_ = os.Symlink(dir, legacy)
	if got, err := migrate(share); err != nil || got != dir {
		t.Fatalf("migrate = %q, %v", got, err)
	}
}
