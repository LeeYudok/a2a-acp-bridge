package datadir

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMigrateMovesLegacyDir(t *testing.T) {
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
	if _, err := os.Lstat(legacy); !os.IsNotExist(err) {
		t.Fatalf("옛 경로가 남아 있음: %v", err)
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

func TestMigrateWhenAnotherProcessAlreadyMoved(t *testing.T) {
	share := t.TempDir()
	dir, legacy := filepath.Join(share, name), filepath.Join(share, legacyName)
	_ = os.MkdirAll(dir, 0o700)
	_ = os.MkdirAll(legacy, 0o700) // 옛 프로세스가 다시 만든 폴더는 건드리지 않는다
	if got, err := migrate(share); err != nil || got != dir {
		t.Fatalf("migrate = %q, %v", got, err)
	}
}
