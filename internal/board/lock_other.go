//go:build !(darwin || linux || freebsd || netbsd || openbsd || dragonfly)

package board

import "fmt"

func lockFile(_ string) (func(), error) {
	return func() {}, nil
}

func tryLockFile(path string) (func(), error) {
	return nil, fmt.Errorf("managed checkout locking is unavailable on this platform")
}
