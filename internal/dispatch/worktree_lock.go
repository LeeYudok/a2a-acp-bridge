package dispatch

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"time"
)

// worktreeRepoLocks 는 같은 Git 저장소에서 동시에 worktree 를 추가·삭제할 때
// git 이 .git/worktrees/<id>/commondir 를 읽지 못해 실패하는 경쟁을 막는다.
// git 은 저장소 단위로 worktree 메타데이터를 갱신하므로 프로세스 안에서는 저장소별로 직렬화한다.
var worktreeRepoLocks = struct {
	mu sync.Mutex
	m  map[string]*sync.Mutex
}{m: map[string]*sync.Mutex{}}

// lockWorktreeRepo 는 cwd 가 속한 저장소(공용 git 디렉터리)의 worktree 변경 락을 잡는다.
// 저장소를 확인하지 못하면 락 없이 진행한다(락 실패로 위임 자체를 막지 않는다).
func lockWorktreeRepo(ctx context.Context, cwd string) func() {
	noop := func() {}
	dir, err := gitWorktree(ctx, cwd, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || dir == "" {
		return noop
	}
	if resolved, rerr := filepath.EvalSymlinks(dir); rerr == nil {
		dir = resolved
	}
	worktreeRepoLocks.mu.Lock()
	lock, ok := worktreeRepoLocks.m[dir]
	if !ok {
		lock = &sync.Mutex{}
		worktreeRepoLocks.m[dir] = lock
	}
	worktreeRepoLocks.mu.Unlock()
	lock.Lock()
	return lock.Unlock
}

// worktreeRetryAttempts 는 worktree 생성이 경쟁으로 실패했을 때 다시 시도하는 횟수다.
const worktreeRetryAttempts = 3

// addTaskWorktree 는 저장소별 락을 잡고 worktree 를 추가하며, 경쟁성 실패는 짧게 쉬고 재시도한다.
func addTaskWorktree(ctx context.Context, source, path, commit string) error {
	var lastErr error
	for attempt := 1; attempt <= worktreeRetryAttempts; attempt++ {
		unlock := lockWorktreeRepo(ctx, source)
		_, err := gitWorktree(ctx, source, "worktree", "add", "--detach", "--", path, commit)
		unlock()
		if err == nil {
			return nil
		}
		lastErr = err
		if attempt == worktreeRetryAttempts {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", err, ctx.Err())
		case <-time.After(time.Duration(attempt) * 20 * time.Millisecond):
		}
	}
	return lastErr
}

// removeTaskWorktree 는 저장소별 락을 잡고 worktree 를 삭제한다.
func removeTaskWorktree(ctx context.Context, cwd, gitDir, path string, force bool) error {
	unlock := lockWorktreeRepo(ctx, cwd)
	defer unlock()
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	_, err := gitWorktree(ctx, gitDir, append(args, "--", path)...)
	return err
}
