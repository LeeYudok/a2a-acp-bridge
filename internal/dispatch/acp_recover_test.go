package dispatch

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// seedOrphanIn 은 cwd 를 지정해 다른 프로세스가 사라진 working 작업을 보드에 만든다
func seedOrphanIn(t *testing.T, d *Dispatcher, resume, session string, pid int, cwd string) string {
	t.Helper()
	msg, err := d.Board.StartDelegation("claude", "claude", "원래 요청을 끝내라", session, nil)
	if err != nil {
		t.Fatalf("작업 생성 실패: %v", err)
	}
	spec := board.TaskJob{
		Agent: "claude", Prompt: "원래 요청을 끝내라", Cwd: cwd, Resume: resume, Phase: board.JobRunning,
		Attempts: 1, MaxAttempts: 3, Runner: "old-runner", RunnerPID: pid,
		PermissionMode: "plan", SkipEvidence: true,
	}
	if _, err := d.Board.UpdateTaskJob(msg.TaskID, &spec, nil); err != nil {
		t.Fatalf("작업 명세 저장 실패: %v", err)
	}
	return msg.TaskID
}

// gitRepoWithChange 는 커밋 하나와 커밋하지 않은 변경이 있는 작업 폴더를 만든다
func gitRepoWithChange(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	run("init", "-q")
	run("commit", "-q", "--allow-empty", "-m", "init")
	if err := os.WriteFile(filepath.Join(dir, "work.go"), []byte("package work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// 첫 턴 전에 죽어 세션 ID 가 없어도 작업 폴더에 변경이 남아 있으면, 이어받기용 요약을 남기고
// 같은 checkout 에서 새 세션 ID 로 다시 시작한다(#99).
func TestRecoverJobsRestartsFreshWithNoteWhenNoSessionButCheckoutDirty(t *testing.T) {
	writeFakeClaude(t, `sid=""
prev=""
for a in "$@"; do
  if [ "$prev" = "--session-id" ]; then sid="$a"; break; fi
  prev="$a"
done
if [ -z "$sid" ]; then exit 2; fi
printf '{"type":"result","is_error":false,"result":"이어서 완료","session_id":"%s"}' "$sid"
`+"\n")
	d := newTestDispatcher(t, nil)
	cwd := gitRepoWithChange(t)
	id := seedOrphanIn(t, d, board.ResumeSession, "", deadPID(t), cwd)
	rep, err := d.RecoverJobs()
	if err != nil || len(rep.Resumed) != 1 || rep.Resumed[0] != id {
		t.Fatalf("RecoverJobs = %+v, %v", rep, err)
	}
	d.Wait()
	task := mustTask(t, d, id)
	if task.State != "completed" {
		t.Fatalf("상태 = %s (%+v), 원하는 값 completed", task.State, task.Job)
	}
	if task.SessionRef == "" {
		t.Fatal("새 세션 ID 가 기록되지 않음")
	}
	note, err := os.ReadFile(filepath.Join(cwd, resumeNoteName(id)))
	if err != nil {
		t.Fatalf("이어받기용 요약을 읽지 못함: %v", err)
	}
	if !strings.Contains(string(note), "원래 요청") {
		t.Fatalf("요약 내용 = %q", note)
	}
}

// 세션 ID 도 없고 작업 폴더에 남은 변경도 없으면 사람 확인으로 넘긴다
func TestRecoverJobsWithoutSessionOrWorkStaysInterrupted(t *testing.T) {
	d := newTestDispatcher(t, nil)
	id := seedOrphanIn(t, d, board.ResumeSession, "", deadPID(t), t.TempDir())
	rep, err := d.RecoverJobs()
	if err != nil || len(rep.Interrupted) != 1 || rep.Interrupted[0] != id {
		t.Fatalf("RecoverJobs = %+v, %v", rep, err)
	}
	d.Wait()
	task := mustTask(t, d, id)
	if task.State != "input-required" || task.Job.Phase != board.JobInterrupted ||
		!strings.Contains(task.Job.LastError, "런타임 세션 ID 가 기록되지 않아") {
		t.Fatalf("결과 = %s/%s/%q", task.State, task.Job.Phase, task.Job.LastError)
	}
	if _, err := os.Stat(filepath.Join(task.Job.Cwd, resumeNoteName(id))); !os.IsNotExist(err) {
		t.Fatalf("남은 변경이 없는데 요약을 남김: %v", err)
	}
}
