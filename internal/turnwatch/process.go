package turnwatch

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// IsolateCommand puts the CLI and its tools in their own Unix session and process group
// so parent terminal signals (SIGHUP/SIGINT) do not terminate detached workers, while
// KillCommand still terminates the entire worker group on explicit cancellation or stall.
func IsolateCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return KillCommand(cmd) }
}

// KillCommand terminates the CLI and tools still in its process group.
func KillCommand(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return os.ErrProcessDone
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}
