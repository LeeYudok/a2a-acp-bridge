package board

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

func TestHelperBoardSubprocessWriter(t *testing.T) {
	if os.Getenv("GO_WANT_BOARD_WRITER") != "1" {
		return
	}
	store := os.Getenv("GO_BOARD_WRITER_STORE")
	workerID := os.Getenv("GO_BOARD_WRITER_ID")
	b := New(store)
	for i := range 20 {
		msg := fmt.Sprintf("proc-%s-msg-%02d", workerID, i)
		if _, err := b.SendMessage("agy", "codex", msg, "sync", ""); err != nil {
			fmt.Fprintf(os.Stderr, "subprocess SendMessage 실패: %v\n", err)
			os.Exit(1)
		}
	}
	os.Exit(0)
}

func TestBoardConcurrentWritesGoroutines(t *testing.T) {
	store := filepath.Join(t.TempDir(), "board.json")
	const workers = 16
	const perWorker = 10

	var wg sync.WaitGroup
	errs := make(chan error, workers*perWorker)
	for w := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			b := New(store)
			for i := range perWorker {
				body := fmt.Sprintf("worker-%02d-msg-%02d", id, i)
				if _, err := b.SendMessage("agy", "codex", body, "sync", ""); err != nil {
					errs <- err
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("동시 SendMessage 실패: %v", err)
	}

	msgs, err := New(store).ReceiveMessages("codex", false, false, 0)
	if err != nil {
		t.Fatalf("ReceiveMessages 실패: %v", err)
	}
	if got, want := len(msgs), workers*perWorker; got != want {
		t.Fatalf("메시지 수 = %d, 원하는 값 %d", got, want)
	}
	assertNoLeftoverTempFiles(t, store)
}

func TestBoardConcurrentWritesMultiProcess(t *testing.T) {
	store := filepath.Join(t.TempDir(), "board.json")
	const procs = 4
	const perProc = 20

	cmds := make([]*exec.Cmd, 0, procs)
	for p := range procs {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperBoardSubprocessWriter$")
		cmd.Env = append(os.Environ(),
			"GO_WANT_BOARD_WRITER=1",
			"GO_BOARD_WRITER_STORE="+store,
			fmt.Sprintf("GO_BOARD_WRITER_ID=%d", p),
		)
		if err := cmd.Start(); err != nil {
			t.Fatalf("서브프로세스 %d 시작 실패: %v", p, err)
		}
		cmds = append(cmds, cmd)
	}
	for i, cmd := range cmds {
		if outErr := cmd.Wait(); outErr != nil {
			t.Fatalf("서브프로세스 %d 실패: %v", i, outErr)
		}
	}

	msgs, err := New(store).ReceiveMessages("codex", false, false, 0)
	if err != nil {
		t.Fatalf("ReceiveMessages 실패: %v", err)
	}
	if got, want := len(msgs), procs*perProc; got != want {
		t.Fatalf("멀티프로세스 메시지 수 = %d, 원하는 값 %d", got, want)
	}
	assertValidBoardJSON(t, store)
	assertNoLeftoverTempFiles(t, store)
}

func assertValidBoardJSON(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("보드 파일 읽기 실패: %v", err)
	}
	var st boardState
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("보드 JSON 손상: %v", err)
	}
}

func assertNoLeftoverTempFiles(t *testing.T, store string) {
	t.Helper()
	matches, err := filepath.Glob(store + ".tmp.*")
	if err != nil {
		t.Fatalf("임시 파일 검색 실패: %v", err)
	}
	if len(matches) != 0 {
		t.Fatalf("정리되지 않은 임시 파일 발견: %v", matches)
	}
}

// TestReceiveInboxNewestWhenTruncated 는 오래된 미읽음이 limit 를 넘게 쌓여도 새 메시지가 결과에 들어오는지 본다(#90).
func TestReceiveInboxNewestWhenTruncated(t *testing.T) {
	b := New(filepath.Join(t.TempDir(), "board.json"))
	for i := range 25 {
		if _, err := b.SendMessage("agy", "claude", fmt.Sprintf("old-%02d", i), "sync", ""); err != nil {
			t.Fatalf("SendMessage 실패: %v", err)
		}
	}
	if _, err := b.SendMessage("agy", "claude", "new-reply", "reply", "task-x"); err != nil {
		t.Fatalf("SendMessage 실패: %v", err)
	}

	in, err := b.ReceiveInbox("claude", true, false, 20, false)
	if err != nil {
		t.Fatalf("ReceiveInbox 실패: %v", err)
	}
	if in.Total != 26 || !in.Truncated || len(in.Messages) != 20 {
		t.Fatalf("total=%d truncated=%v len=%d, 원하는 값 26/true/20", in.Total, in.Truncated, len(in.Messages))
	}
	if first, last := in.Messages[0].Content, in.Messages[19].Content; first != "old-06" || last != "new-reply" {
		t.Fatalf("최근 20건(오래된 순)이어야 합니다: first=%q last=%q", first, last)
	}

	old, err := b.ReceiveInbox("claude", true, false, 20, true)
	if err != nil || old.Messages[0].Content != "old-00" || old.Messages[19].Content != "old-19" {
		t.Fatalf("oldestFirst 는 가장 오래된 20건이어야 합니다: %v", err)
	}

	// 돌려준 20건만 읽음 처리하고, 고르지 않은 오래된 6건은 미읽음으로 남긴다
	if _, err := b.ReceiveInbox("claude", true, true, 20, false); err != nil {
		t.Fatalf("읽음 처리 실패: %v", err)
	}
	rest, err := b.ReceiveMessages("claude", true, false, 0)
	if err != nil || len(rest) != 6 || rest[0].Content != "old-00" || rest[5].Content != "old-05" {
		t.Fatalf("남은 미읽음이 old-00~old-05 6건이어야 합니다: len=%d err=%v", len(rest), err)
	}
}
