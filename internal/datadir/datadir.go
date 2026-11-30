// Package datadir 는 dok3orchestrator 의 데이터 폴더 위치를 정하고 옛 폴더를 옮긴다.
package datadir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const (
	name       = "dok3orchestrator"
	legacyName = "dok3-orchestrator" // #63 이전 이름
)

// Dir 는 ~/.local/share/dok3orchestrator 를 돌려준다. 새 폴더가 없고 옛 폴더
// ~/.local/share/dok3-orchestrator 가 있으면 새 이름으로 옮기고, 옛 경로에 새 폴더를 가리키는
// 심링크를 남겨 아직 재시작하지 않은 옛 프로세스가 같은 데이터를 쓰게 한다.
func Dir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("홈 디렉터리 확인 실패: %w", err)
	}
	return migrate(filepath.Join(home, ".local", "share"))
}

func migrate(share string) (string, error) {
	dir := filepath.Join(share, name)
	legacy := filepath.Join(share, legacyName)
	if _, err := os.Lstat(dir); err == nil || !errors.Is(err, os.ErrNotExist) {
		return dir, err
	}
	info, err := os.Lstat(legacy)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return dir, nil
	}
	if err := os.Rename(legacy, dir); err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrExist) {
			return dir, nil // 다른 프로세스가 먼저 옮겼다
		}
		return "", fmt.Errorf("데이터 폴더 이동 실패(%s → %s): %w", legacy, dir, err)
	}
	if err := os.Symlink(dir, legacy); err != nil && !errors.Is(err, os.ErrExist) {
		return dir, fmt.Errorf("옛 데이터 폴더 심링크 생성 실패: %w", err)
	}
	return dir, nil
}

// File 은 데이터 폴더 안 파일 경로를 돌려준다
func File(base string) (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, base), nil
}
