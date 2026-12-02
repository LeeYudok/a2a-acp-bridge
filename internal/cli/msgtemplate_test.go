package cli

import (
	"testing"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// 템플릿을 채우지 않고 그대로 보내도 계약 이름표는 모두 갖춘다(#102 할 일 3)
func TestMsgTemplatesSatisfyContract(t *testing.T) {
	cases := map[string]string{"question": "delegate", "review": "review", "reply": "reply"}
	for name, intent := range cases {
		tpl := msgTemplates[name]
		if tpl == "" {
			t.Fatalf("%s 템플릿 없음", name)
		}
		missing := board.CheckMessageContract(intent, tpl)
		// 빈 틀의 EVIDENCE 는 자리표시자라 구체 근거가 없다. 이름표만 확인한다.
		for _, m := range missing {
			if m != "evidence" {
				t.Errorf("%s 템플릿 누락 = %v", name, missing)
			}
		}
	}
	if err := runMsgTemplateCmd([]string{"nope"}); err == nil {
		t.Fatal("알 수 없는 템플릿을 받아들였다")
	}
}

func TestWatchMessageEventCarriesContractFields(t *testing.T) {
	score := &board.ReplyScore{Thread: true, Total: 1}
	cur := board.Snapshot{Messages: []board.Message{{MessageID: "msg-1", FromAgent: "codex", ToAgent: "claude", Intent: "reply",
		ReplyTo: "msg-0", Evidence: board.EvidenceWeak, ContractMissing: []string{"evidence"}, Score: score}}}
	evs := diffBoard(board.Snapshot{}, cur, "claude", false)
	if len(evs) != 1 || evs[0].ReplyTo != "msg-0" || evs[0].Evidence != board.EvidenceWeak || evs[0].Score != score || len(evs[0].ContractMissing) != 1 {
		t.Fatalf("watch 이벤트 = %+v", evs)
	}
}
