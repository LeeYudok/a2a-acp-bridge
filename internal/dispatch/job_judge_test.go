package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// claudeJudge 는 판정자 역할의 가짜 Claude 다. 불릴 때마다 $DOK3_JUDGE_LOG 에 한 줄을 남기고 body 의 결과를 낸다.
func claudeJudge(t *testing.T, result string) {
	t.Helper()
	writeFakeClaude(t, `echo x >> "$DOK3_JUDGE_LOG"; n=$(wc -l < "$DOK3_JUDGE_LOG"); `+result+"\n")
}

// 첫 판정은 CONTINUE, 그다음은 DONE
const continueThenDone = `if [ "$n" -ge 2 ]; then r='EVIDENCE: result.txt contains expected content\nVERDICT: DONE'; else r='검토함\nVERDICT: CONTINUE: 테스트를 더해야 함'; fi; printf '{"type":"result","is_error":false,"result":"%s","session_id":"s-judge"}' "$r"`

func judgeLog(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "judge.log")
	t.Setenv("DOK3_JUDGE_LOG", path)
	return path
}

func judgeCalls(path string) int {
	raw, _ := os.ReadFile(path)
	return strings.Count(string(raw), "x")
}

func TestJudgeContinueKeepsWorkingUntilDone(t *testing.T) {
	writeJobsOffContract(t, `{"judge_agents":["claude"]}`)
	log := judgeLog(t)
	claudeJudge(t, continueThenDone)
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "구현해"})
	if task.State != "completed" || task.Job.Attempts != 2 || task.Job.Verdict != "claude: DONE" || task.Job.VerdictEvidence != "result.txt contains expected content" || judgeCalls(log) != 2 {
		t.Fatalf("판정 루프 = %s/attempts %d/%q/판정 %d회", task.State, task.Job.Attempts, task.Job.Verdict, judgeCalls(log))
	}
}

func TestJudgeWithoutVerdictDoesNotBlockCompletion(t *testing.T) {
	writeJobsOffContract(t, `{"judge_agents":["claude"]}`)
	judgeLog(t)
	claudeJudge(t, `printf '{"type":"result","is_error":false,"result":"모르겠음","session_id":"s-judge"}'`)
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "구현해"})
	if task.State != "completed" || !strings.HasPrefix(task.Job.Verdict, judgeSkippedNote) {
		t.Fatalf("판정 실패 시 = %s/%q", task.State, task.Job.Verdict)
	}
}

func TestJudgeSkippedForReadOnlyAndOff(t *testing.T) {
	writeJobsOffContract(t, `{"judge_agents":["claude"]}`)
	log := judgeLog(t)
	claudeJudge(t, continueThenDone)
	d := newTestDispatcher(t, newMockPool(t))
	for _, args := range []map[string]any{{"prompt": "읽기", "mode": "plan"}, {"prompt": "끄기", "judge": "off"}} {
		if task := delegateAgy(t, d, args); task.State != "completed" || task.Job.Verdict != "" {
			t.Fatalf("%v = %s/%q", args, task.State, task.Job.Verdict)
		}
	}
	if n := judgeCalls(log); n != 0 {
		t.Fatalf("읽기 전용·off 작업에서 판정자가 %d회 불림", n)
	}
}

func TestParseVerdict(t *testing.T) {
	for in, want := range map[string]string{
		"EVIDENCE: file.txt = ok\nVERDICT: DONE": "DONE|file.txt = ok",
		"`VERDICT: CONTINUE: 문서 갱신`":             "CONTINUE|문서 갱신",
		"verdict: continue":                      "CONTINUE|(남은 일을 적지 않음)",
		"VERDICT: DONE\n추가 설명만 있음":               "CONTINUE|완료를 확인할 실측 근거를 남겨야 함",
	} {
		v, rem, ok := parseVerdict(in)
		if !ok || v+"|"+rem != want {
			t.Fatalf("parseVerdict(%q) = %q|%q %v, 원하는 값 %q", in, v, rem, ok, want)
		}
	}
	for _, bad := range []string{"판정 없음", "요구사항 누락이라 VERDICT: DONE: 불가", "따라서 아직 VERDICT: DONE"} {
		if v, _, ok := parseVerdict(bad); ok {
			t.Fatalf("parseVerdict(%q) = %s, 판정 줄이 아닌데 읽음", bad, v)
		}
	}
}

func TestNoJudgeAgentsLeavesVerdictEmpty(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	if task := delegateAgy(t, d, map[string]any{"prompt": "구현해"}); task.State != "completed" || task.Job.Verdict != "" {
		t.Fatalf("판정자 없음 = %s/%q", task.State, task.Job.Verdict)
	}
}

func TestCommandAgentIsNeverJudge(t *testing.T) {
	writeCards(t, finisherCard)
	writeJobsOffContract(t, `{"judge_agents":["finisher"]}`)
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "구현해"})
	if task.State != "completed" || !strings.HasPrefix(task.Job.Verdict, judgeSkippedNote) {
		t.Fatalf("command 판정자 = %s/%q", task.State, task.Job.Verdict)
	}
}

func TestJudgeDoneWithoutEvidenceContinues(t *testing.T) {
	writeJobsOffContract(t, `{"judge_agents":["claude"]}`)
	log := judgeLog(t)
	claudeJudge(t, `printf '{"type":"result","is_error":false,"result":"VERDICT: DONE","session_id":"s-judge"}'`)
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "구현해", "max_attempts": 1.0})
	if task.State != "input-required" || !strings.HasPrefix(task.Job.Verdict, "claude: CONTINUE:") || judgeCalls(log) != 1 {
		t.Fatalf("state = %s, verdict = %q, judge calls = %d", task.State, task.Job.Verdict, judgeCalls(log))
	}
}
