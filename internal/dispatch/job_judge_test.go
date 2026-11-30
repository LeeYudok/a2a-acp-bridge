package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// judgeCards 는 첫 판정에서 CONTINUE, 그다음 DONE 을 주는 판정자와 VERDICT 없이 답하는 판정자다.
// 판정자는 불릴 때마다 $DOK3_JUDGE_LOG 에 한 줄을 남긴다.
const judgeCards = `[
	{"id":"judge","executor":{"type":"command","command":["sh","-c","cat >/dev/null; echo x >> \"$DOK3_JUDGE_LOG\"; if [ $(wc -l < \"$DOK3_JUDGE_LOG\") -ge 2 ]; then echo 'VERDICT: DONE'; else echo '검토함'; echo 'VERDICT: CONTINUE: 테스트를 더해야 함'; fi"],"prompt_mode":"stdin"}},
	{"id":"mute","executor":{"type":"command","command":["sh","-c","cat >/dev/null; echo x >> \"$DOK3_JUDGE_LOG\"; echo 모르겠음"],"prompt_mode":"stdin"}}
]`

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
	writeCards(t, judgeCards)
	writeJobsConfig(t, `{"judge_agents":["judge"]}`)
	log := judgeLog(t)
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "구현해"})
	if task.State != "completed" || task.Job.Attempts != 2 || task.Job.Verdict != "judge: DONE" || judgeCalls(log) != 2 {
		t.Fatalf("판정 루프 = %s/attempts %d/%q/판정 %d회", task.State, task.Job.Attempts, task.Job.Verdict, judgeCalls(log))
	}
}

func TestJudgeWithoutVerdictDoesNotBlockCompletion(t *testing.T) {
	writeCards(t, judgeCards)
	writeJobsConfig(t, `{"judge_agents":["mute"]}`)
	judgeLog(t)
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "구현해"})
	if task.State != "completed" || !strings.HasPrefix(task.Job.Verdict, judgeSkippedNote) {
		t.Fatalf("판정 실패 시 = %s/%q", task.State, task.Job.Verdict)
	}
}

func TestJudgeSkippedForReadOnlyAndOff(t *testing.T) {
	writeCards(t, judgeCards)
	writeJobsConfig(t, `{"judge_agents":["judge"]}`)
	log := judgeLog(t)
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
		"검토\nVERDICT: DONE":          "DONE|",
		"`VERDICT: CONTINUE: 문서 갱신`": "CONTINUE|문서 갱신",
		"verdict: continue":          "CONTINUE|(남은 일을 적지 않음)",
		"VERDICT: DONE\n추가 설명만 있음":   "DONE|",
	} {
		v, rem, ok := parseVerdict(in)
		if !ok || v+"|"+rem != want {
			t.Fatalf("parseVerdict(%q) = %q|%q %v, 원하는 값 %q", in, v, rem, ok, want)
		}
	}
	if _, _, ok := parseVerdict("판정 없음"); ok {
		t.Fatal("VERDICT 없는 응답을 판정으로 읽음")
	}
}
