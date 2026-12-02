package board

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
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
		{"보드 ID만", "EVIDENCE: 보드 메시지 msg-a0000000a1 및 example/repo#3.", EvidenceWeak},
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

// TestIssue102ExperimentReproduces 는 #102 실측 1(같은 상대·같은 상황, 빈약한 질문 A vs 계약 질문 B)과
// 구조·근거 형태가 같은 합성 메시지를 순서대로 보내 자동 채점이 사람 채점(A 1/4, B 4/4)과 같은지 본다.
// fixture 는 공개 레포라 실제 보드 내용 대신 익명 합성본을 쓴다(#118).
func TestIssue102ExperimentReproduces(t *testing.T) {
	useContract(t, ContractWarn)
	raw, err := os.ReadFile(filepath.Join("testdata", "issue102_ab.json"))
	if err != nil {
		t.Fatal(err)
	}
	var msgs []Message
	if err := json.Unmarshal(raw, &msgs); err != nil {
		t.Fatal(err)
	}
	st := boardState{}
	got := map[string]Message{}
	for _, m := range msgs {
		sent, err := addMessage(&st, m.FromAgent, m.ToAgent, m.Content, m.Intent, m.TaskID, "", "")
		if err != nil {
			t.Fatal(err)
		}
		got[m.MessageID] = sent
	}
	a, b := got["msg-a0000000a3"], got["msg-b0000000b2"]
	if a.Score == nil || b.Score == nil {
		t.Fatalf("답 채점이 없다: A=%v B=%v", a.Score, b.Score)
	}
	if a.Score.Total != 1 || a.Score.Thread || a.Score.Decision || a.Score.Evidence || !a.Score.Unverified {
		t.Errorf("A 채점 = %s, want 1/4 (unverified 만)", a.Score)
	}
	if b.Score.Total != 4 || b.Score.Answers != got["msg-b0000000b1"].MessageID {
		t.Errorf("B 채점 = %s (질문 %s), want 4/4 (질문 %s)", b.Score, b.Score.Answers, got["msg-b0000000b1"].MessageID)
	}
	if a.Evidence != EvidenceWeak || b.Evidence != EvidencePresent {
		t.Errorf("근거 수준 A=%s B=%s, want weak/present", a.Evidence, b.Evidence)
	}
	if q := got["msg-b0000000b1"]; q.Score != nil || len(q.ContractMissing) != 0 {
		t.Errorf("B 질문(review 꼴 질문)은 채점·누락 표시가 없어야 한다: %v %v", q.Score, q.ContractMissing)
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

func TestReplyContractNeedsThreadAndRequestedDecision(t *testing.T) {
	useContract(t, ContractWarn)
	b := New(filepath.Join(t.TempDir(), "board.json"))
	askDecision, err := b.SendMessage("alice", "bob", "## 목표\n고른다\n## 근거 자료\n- a.go:1\n## 물을 것\nA/B\n## 제약\n없음\n## 답 형식\nDECISION: A|B\nEVIDENCE·UNVERIFIED", "delegate", "")
	if err != nil {
		t.Fatal(err)
	}
	noDecision, err := b.SendReply("bob", "", "EVIDENCE: a.go:1 확인\nUNVERIFIED: 없음", "reply", askDecision.MessageID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(noDecision.ContractMissing, []string{"decision"}) {
		t.Fatalf("결정 요청에 DECISION 없는 답 누락 = %v", noDecision.ContractMissing)
	}
	// 결정 요청이 없는 질문에는 DECISION 을 요구하지 않는다(기존 의도와 호환)
	plain, _ := b.SendMessage("alice", "bob", "## 목표\n확인\n## 근거 자료\n- a.go:1\n## 물을 것\n상태\n## 제약\n없음\n## 답 형식\nEVIDENCE·UNVERIFIED", "delegate", "")
	ok, err := b.SendReply("bob", "", "EVIDENCE: a.go:1 확인\nUNVERIFIED: 없음", "reply", plain.MessageID)
	if err != nil || len(ok.ContractMissing) != 0 {
		t.Fatalf("결정 요청 없는 질문의 답 누락 = %v, %v", ok.ContractMissing, err)
	}
	stray, _ := b.SendMessage("bob", "alice", "EVIDENCE: a.go:1\nUNVERIFIED: 없음", "reply", "")
	if !slices.Equal(stray.ContractMissing, []string{"thread"}) {
		t.Fatalf("스레드 없는 답 누락 = %v", stray.ContractMissing)
	}
}

func TestReplyToDirection(t *testing.T) {
	b := New(filepath.Join(t.TempDir(), "board.json"))
	q, err := b.SendMessage("alice", "bob", "질문", "chat", "")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, from, to string }{
		{"수신자가 아닌 제3자", "carol", ""},
		{"자기 메시지", "alice", ""},
		{"원 발신자가 아닌 곳으로", "bob", "carol"},
		{"운영자도 받는 사람을 바꿀 수 없음", OperatorAgent, "carol"},
	}
	for _, c := range cases {
		if _, err := b.SendReply(c.from, c.to, "답", "reply", q.MessageID); !errors.Is(err, ErrReplyNotAddressed) {
			t.Errorf("%s: err = %v, want ErrReplyNotAddressed", c.name, err)
		}
	}
	if r, err := b.SendReply("bob", "alice", "답", "reply", q.MessageID); err != nil || r.ToAgent != "alice" {
		t.Fatalf("수신자의 답 = %+v, %v", r, err)
	}
	if r, err := b.SendReply(OperatorAgent, "", "운영자 답", "reply", q.MessageID); err != nil || r.ToAgent != "alice" || r.TaskID != q.TaskID {
		t.Fatalf("운영자 답 = %+v, %v", r, err)
	}
}

func TestSendReplyContextCancellationAndReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.json")
	b := New(path)
	q, err := b.SendMessage("claude", "codex", "질문", "delegate", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithMessageRequestKey(context.Background(), "session:reply-1")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := New(path).SendReplyContext(canceled, "codex", "", "답", "reply", q.MessageID); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled SendReplyContext = %v", err)
	}
	first, err := New(path).SendReplyContext(ctx, "codex", "", "답", "reply", q.MessageID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := New(path).SendReplyContext(ctx, "codex", "", "답", "reply", q.MessageID)
	if err != nil || !reflect.DeepEqual(second, first) {
		t.Fatalf("replayed SendReplyContext = %+v, %v; want %+v", second, err, first)
	}
	inbox, err := New(path).ReceiveInbox("claude", false, false, 20, false)
	if err != nil || inbox.Total != 1 {
		t.Fatalf("inbox = %+v, %v; want one reply", inbox, err)
	}
}
