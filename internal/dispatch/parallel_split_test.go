package dispatch

import (
	"context"
	"strings"
	"testing"
)

func TestParallelSplitWarnOnIndependentItems(t *testing.T) {
	cases := []struct {
		name   string
		prompt string
		reason string
	}{
		{
			name:   "3 checklists",
			prompt: "아래 작업 처리해줘:\n- [ ] 로그인 API 수정\n- [ ] 결제 버그 수정\n- [ ] 알림 문서 갱신",
			reason: "체크리스트 3건",
		},
		{
			name:   "2 checklists",
			prompt: "- [ ] A 수정\n- [ ] B 수정",
			reason: "체크리스트 2건",
		},
		{
			name:   "3 distinct issues",
			prompt: "이슈 #101 로그인, 이슈 #102 결제, 이슈 #103 알림을 한 번에 처리해줘",
			reason: "서로 다른 이슈 번호 3건",
		},
		{
			name:   "3 numbered items",
			prompt: "다음 세 가지를 구현하라:\n1. 사용자 검색 추가\n2. 캐시 만료 수정\n3. 통계 CSV 내보내기",
			reason: "독립 목록 항목 3건",
		},
		{
			name:   "3 bullet items",
			prompt: "작업 목록:\n- 모듈 A 리팩터링\n- 모듈 B 테스트 추가\n- 모듈 C README 갱신",
			reason: "독립 목록 항목 3건",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			writeJobsOffContract(t, `{}`) // parallel_split 기본값 warn
			d := newTestDispatcher(t, newMockPool(t))
			raw, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{"prompt": tc.prompt})
			if err != nil {
				t.Fatalf("warn 위임 실패: %v", err)
			}
			res := raw.(AgyDelegateResult)
			for _, want := range []string{"독립 작업 단일 위임 경고", tc.reason, "a2a_delegate_group", "현재 여유 슬롯"} {
				if !strings.Contains(res.BoardWarning, want) {
					t.Fatalf("경고에 %q 누락: %q", want, res.BoardWarning)
				}
			}
			task := mustTask(t, d, res.TaskID)
			foundArtifact := false
			for _, a := range task.Artifacts {
				if a.Name == parallelSplitArtifactName && strings.Contains(a.Path, tc.reason) {
					foundArtifact = true
				}
			}
			if !foundArtifact {
				t.Fatalf("태스크 기록에 parallel_split 아티팩트 누락: %+v", task.Artifacts)
			}
		})
	}
}

func TestParallelSplitEnforceRejectsAndOffSkips(t *testing.T) {
	multi := "- [ ] 작업 A\n- [ ] 작업 B\n- [ ] 작업 C"
	d := newTestDispatcher(t, newMockPool(t))

	writeJobsOffContract(t, `{"parallel_split":"enforce"}`)
	raw, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{"prompt": multi})
	if err == nil || !strings.Contains(err.Error(), "독립 작업 단일 위임 차단") || !strings.Contains(err.Error(), "a2a_delegate_group") {
		t.Fatalf("enforce 거절 불일치: err=%v res=%+v", err, raw)
	}
	if tasks, _ := d.Board.ListTasks(10); len(tasks) != 0 {
		t.Fatalf("거절된 위임이 태스크를 남김: %+v", tasks)
	}

	writeJobsOffContract(t, `{"parallel_split":"off"}`)
	raw, err = d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{"prompt": multi})
	if err != nil {
		t.Fatalf("off 위임 실패: %v", err)
	}
	if res := raw.(AgyDelegateResult); res.BoardWarning != "" {
		t.Fatalf("off 인데 경고가 남음: %q", res.BoardWarning)
	}
}

func TestParallelSplitNoFalsePositivesAndSkippedInGroup(t *testing.T) {
	writeJobsOffContract(t, `{"parallel_split":"enforce"}`)
	d, repo, base := worktreeFixture(t)
	d.Pool = newMockPool(t)

	singleStructured := "## 목표\n이슈 #97 단일 작업 구현\n" +
		"## 근거 자료\n- gh issue view 97\n- 관련 #95, #96\n- 참고 문서\n" +
		"## 범위\n- internal/dispatch\n- internal/cli\n" +
		"## 금지 구역\n- main 직접 push 금지\n- 타 워크트리 수정 금지\n- go.mod 의존성 추가 금지\n" +
		"## 검증\n- gofmt -l .\n- go vet ./...\n- go test -race ./...\n" +
		"```md\n- [ ] 코드블록 예시 1\n- [ ] 코드블록 예시 2\n```\n" +
		"## 보고 형식\nEVIDENCE:\n"

	for _, prompt := range []string{singleStructured, writePrompt, reviewPrompt} {
		raw, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{"prompt": prompt})
		if err != nil {
			t.Fatalf("단일 작업 프롬프트가 오탐으로 차단됨: %v", err)
		}
		if res := raw.(AgyDelegateResult); res.BoardWarning != "" {
			t.Fatalf("단일 작업 프롬프트에 오탐 경고: %q", res.BoardWarning)
		}
	}

	writeCards(t, `[
		{"id":"w1","executor":{"type":"command","command":["sh","-c","cat >/dev/null; echo ok1"],"prompt_mode":"stdin"}},
		{"id":"w2","executor":{"type":"command","command":["sh","-c","cat >/dev/null; echo ok2"],"prompt_mode":"stdin"}}
	]`)
	if _, err := d.CallTool(context.Background(), "a2a_delegate_group", map[string]any{
		"agents": []any{"w1", "w2"}, "cwd": repo, "worktree_base": base,
		"prompt": "- [ ] 항목 1\n- [ ] 항목 2\n- [ ] 항목 3",
	}); err != nil {
		t.Fatalf("이미 그룹 위임인데 parallel_split 이 차단함: %v", err)
	}
}
