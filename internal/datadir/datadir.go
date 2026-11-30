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
		if _, statErr := os.Lstat(dir); statErr == nil {
			return dir, nil // 다른 프로세스가 먼저 옮겼다
		}
		return "", fmt.Errorf("데이터 폴더 이동 실패(%s → %s): %w", legacy, dir, err)
	}
	return dir, linkLegacy(dir, legacy)
}

// linkLegacy 는 옛 경로에 새 폴더 심링크를 만든다. 그사이 옛 프로세스가 옛 경로에 빈 폴더를
// 다시 만들었으면 지우고 한 번 더 시도한다. 다른 내용이 있으면 보드가 갈라지므로 오류로 알린다.
func linkLegacy(dir, legacy string) error {
	for i := 0; i < 2; i++ {
		err := os.Symlink(dir, legacy)
		if err == nil || !errors.Is(err, os.ErrExist) {
			if err != nil {
				return fmt.Errorf("옛 데이터 폴더 심링크 생성 실패: %w", err)
			}
			return nil
		}
		if target, rerr := os.Readlink(legacy); rerr == nil && target == dir {
			return nil
		}
		if rerr := os.Remove(legacy); rerr != nil { // 빈 폴더만 지워진다
			return fmt.Errorf("옛 데이터 폴더 %s 가 다시 생겨 옮긴 폴더와 갈라짐: %w", legacy, rerr)
		}
	}
	return fmt.Errorf("옛 데이터 폴더 %s 에 심링크를 만들지 못함", legacy)
}

// File 은 데이터 폴더 안 파일 경로를 돌려준다
func File(base string) (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, base), nil
}
