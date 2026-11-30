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
