//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package board

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func lockFile(path string) (func(), error) {
	return lockFileMode(path, syscall.LOCK_EX)
}

func tryLockFile(path string) (func(), error) {
	return lockFileMode(path, syscall.LOCK_EX|syscall.LOCK_NB)
}

func lockFileMode(path string, mode int) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("파일 락 디렉터리 생성 실패: %w", err)
	}
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("파일 락 열기 실패: %w", err)
	}
	for {
		err = syscall.Flock(int(f.Fd()), mode)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("파일 락 획득 실패: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
