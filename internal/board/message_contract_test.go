package board

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
)

func useContract(t *testing.T, mode string) {
	t.Helper()
	prev := MessageContract()
	if err := SetMessageContract(mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetMessageContract(prev) })
}

func TestEvidenceLevel(t *testing.T) {
	cases := []struct{ name, content, want string }{
		{"없음", "다 했습니다.", EvidenceMissing},
		{"이름표만", "EVIDENCE: 확인했습니다\nUNVERIFIED: 없음", EvidenceWeak},
		{"보드 ID만", "EVIDENCE: Claude 보드 메시지 msg-faccf2f412 및 LeeYudok/skills#300.", EvidenceWeak},
		{"파일:줄", "EVIDENCE: internal/board/board.go:190 에서 state 를 덮어쓴다", EvidencePresent},
		{"명령 결과", "- **EVIDENCE**:\n- `go test -race ./...` 통과", EvidencePresent},
		{"커밋", "EVIDENCE: 476cc0d 에서 재현", EvidencePresent},
		{"URL", "근거: https://github.com/LeeYudok/dok3orchestrator/pull/113", EvidencePresent},
		{"키=값", "EVIDENCE: a2a_task_status(task-65f6e182b1)=working", EvidencePresent},
		{"숫자만은 SHA 아님", "EVIDENCE: 1796147047 에 갱신", EvidenceWeak},
		{"UNVERIFIED 의 근거는 안 셈", "EVIDENCE: 봤음\nUNVERIFIED: go.mod:3 은 못 봄", EvidenceWeak},
	}
	for _, c := range cases {
		if got := EvidenceLevel(c.content); got != c.want {
			t.Errorf("%s: EvidenceLevel = %s, want %s", c.name, got, c.want)
		}
	}
}

func TestCheckMessageContract(t *testing.T) {
	question := "## 목표\nX 를 정한다\n## 근거 자료\n- a.go:1\n## 물을 것\n1. A/B\n## 제약\n- 쓰기 금지\n## 답 형식\nDECISION·EVIDENCE·UNVERIFIED"
	if got := CheckMessageContract("delegate", question); len(got) != 0 {
		t.Fatalf("갖춘 질문 누락 = %v", got)
	}
	if got := CheckMessageContract("delegate", "이거 해 줘"); !slices.Equal(got, []string{"goal", "sources", "ask", "constraints", "reply_format"}) {
		t.Fatalf("빈 질문 누락 = %v", got)
	}
	if got := CheckMessageContract("review", question); len(got) != 0 {
		t.Fatalf("질문 꼴 review 는 질문 계약으로 통과해야 한다: %v", got)
	}
	if got := CheckMessageContract("reply", "LGTM"); !slices.Equal(got, []string{"evidence", "unverified"}) {
		t.Fatalf("근거 없는 답 누락 = %v", got)
	}
	if got := CheckMessageContract("reply", "EVIDENCE: `go vet ./...` 통과\nUNVERIFIED: 없음"); len(got) != 0 {
		t.Fatalf("근거 있는 답 누락 = %v", got)
	}
	for _, intent := range []string{"chat", "sync"} {
		if got := CheckMessageContract(intent, "안녕"); got != nil {
			t.Fatalf("%s 는 권장만이라 검사하지 않는다: %v", intent, got)
		}
	}
}

func TestSendReplyThreadsAndScores(t *testing.T) {
	useContract(t, ContractWarn)
	b := New(filepath.Join(t.TempDir(), "board.json"))
	q, err := b.SendMessage("claude", "codex", "## 목표\n정한다\n## 근거 자료\n- a.go:1\n## 물을 것\nA/B\n## 제약\n없음\n## 답 형식\nDECISION", "delegate", "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := b.SendReply("codex", "", "DECISION: A\nEVIDENCE: a.go:1 확인\nUNVERIFIED: 없음", "reply", q.MessageID)
	if err != nil {
		t.Fatal(err)
	}
	if r.TaskID != q.TaskID || r.ToAgent != "claude" || r.ReplyTo != q.MessageID {
		t.Fatalf("답 스레드 = task %s to %s reply_to %s, want %s/claude/%s", r.TaskID, r.ToAgent, r.ReplyTo, q.TaskID, q.MessageID)
	}
	if r.Score == nil || r.Score.Total != 4 || r.Score.Answers != q.MessageID {
		t.Fatalf("답 점수 = %+v", r.Score)
	}
	if _, err := b.SendReply("codex", "", "x", "reply", "msg-nothere"); !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("없는 reply_to = %v", err)
	}
	stored, err := b.LookupMessage(r.MessageID)
	if err != nil || stored.Score == nil || stored.Evidence != EvidencePresent {
		t.Fatalf("저장된 답 = %+v, %v", stored, err)
	}
}

func TestContractOffRecordsNothing(t *testing.T) {
	useContract(t, ContractOff)
	b := New(filepath.Join(t.TempDir(), "board.json"))
	m, err := b.SendMessage("codex", "claude", "LGTM", "reply", "")
	if err != nil {
		t.Fatal(err)
	}
	if m.Score != nil || m.Evidence != "" || m.ContractMissing != nil {
		t.Fatalf("off 인데 기록함: %+v", m)
	}
	if err := SetMessageContract("strict"); err == nil {
		t.Fatal("알 수 없는 모드를 받아들였다")
	}
}
