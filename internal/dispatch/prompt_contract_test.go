package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3orchestrator/internal/acp/acptest"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// writePrompt 는 계약을 만족하는 쓰기 위임 프롬프트다(#98). 테스트가 위임할 때 공통으로 쓴다.
const writePrompt = "## 목표\n끝내기\n## 근거 자료\nREADME.md\n## 범위\n이 폴더\n## 금지 구역\n보드 쓰기\n## 검증\ntrue\n## 보고 형식\nEVIDENCE:\n"

// reviewPrompt 는 계약을 만족하는 리뷰(읽기 전용) 위임 프롬프트다(#98).
const reviewPrompt = "## 목표\n검토하기\n## 근거 자료\neaee51c\n## 범위\n읽기만\n## 금지 구역\n쓰기 금지\n## 검증\ntrue\n## 보고 형식\nEVIDENCE:\n## 대상 커밋\neaee51c\n## 관점\n정확성\n"

// TestPromptContractRejectsMissingItems 은 enforce 에서 빠진 프롬프트가 거절되는지 본다(#98).
func TestPromptContractRejectsMissingItems(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	writeJobsConfig(t, `{}`)
	r, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{"prompt": "바로 해줘"})
	if err == nil || !strings.Contains(err.Error(), "프롬프트 계약 위반") || !strings.Contains(err.Error(), "목표") {
		t.Fatalf("계약 거절 = %v, 원하는 값 위반 오류", err)
	}
	if res, ok := r.(AgyDelegateResult); ok && res.TaskID != "" {
		t.Fatalf("거절됐는데 결과가 남았다: %+v", r)
	}
}

// TestPromptContractWarnRecordsArtifact 는 warn 통과·응답 경고·기록까지 본다(#98).
func TestPromptContractWarnRecordsArtifact(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	writeJobsConfig(t, `{"prompt_contract":"warn"}`)
	r, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{"prompt": "끝까지 " + acptest.PartialOnce})
	if err != nil {
		t.Fatalf("warn 위임 실패: %v", err)
	}
	res := r.(AgyDelegateResult)
	if !strings.Contains(res.BoardWarning, "프롬프트 계약 경고") || !strings.Contains(res.BoardWarning, "목표") {
		t.Fatalf("응답 경고 = %q", res.BoardWarning)
	}
	d.Wait()
	task, err := d.Board.GetTask(res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range task.Artifacts {
		if a.Name == contractArtifactName && strings.Contains(a.Path, "목표") {
			found = true
		}
	}
	if !found {
		t.Fatalf("계약 기록이 위임 기록에 없다: %+v", task.Artifacts)
	}
	if task.State != "completed" || task.Job.Attempts != 2 {
		t.Fatalf("작업 결과 = %s/%d", task.State, task.Job.Attempts)
	}
	last := task.Messages[len(task.Messages)-1].Content
	if !strings.Contains(last, "프롬프트 계약 경고") {
		t.Fatalf("완료 답장에 경고가 없다: %q", last)
	}
}

// TestPromptContractOffSkipsCheck 는 off 면 검사 자체를 건너뛰는지 본다(#98).
func TestPromptContractOffSkipsCheck(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	writeJobsConfig(t, `{"prompt_contract":"off"}`)
	r, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{"prompt": "한 번 " + acptest.PartialOnce, "until_done": false})
	if err != nil {
		t.Fatalf("off 위임 실패: %v", err)
	}
	if res := r.(AgyDelegateResult); res.BoardWarning != "" {
		t.Fatalf("off 인데 경고가 남았다: %q", res.BoardWarning)
	}
}

// TestPromptContractVerifySubstitutes 는 verify 인자가 검증 항목을 대체하는지 본다(#98).
func TestPromptContractVerifySubstitutes(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	writeJobsConfig(t, `{}`)
	prompt := "## 목표\n완료\n## 근거 자료\na\n## 범위\nb\n## 금지 구역\nc\n## 보고 형식\nEVIDENCE:\n" // 검증만 빠짐
	if _, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{"prompt": prompt}); err == nil {
		t.Fatal("검증이 빠졌는데 통과됐다")
	}
	if _, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{"prompt": prompt, "verify": "true"}); err != nil {
		t.Fatalf("verify 대체 실패: %v", err)
	}
}

// TestPromptContractReviewNeedsCommitAndPerspective 는 읽기 전용 위임이 리뷰 항목까지 요구하는지 본다(#98).
func TestPromptContractReviewNeedsCommitAndPerspective(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	writeJobsConfig(t, `{}`)
	base := reviewPrompt
	before, _ := strings.CutSuffix(base, "## 관점\n정확성\n")
	if _, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{"prompt": before, "sandbox": "read-only"}); err == nil {
		t.Fatal("관점이 빠진 리뷰가 통과됐다")
	}
	r, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{"prompt": base, "sandbox": "read-only"})
	if err != nil {
		t.Fatalf("리뷰 위임 실패: %v", err)
	}
	if res := r.(AgyDelegateResult); res.BoardWarning != "" {
		t.Fatalf("온전한 리뷰에 경고가 남았다: %q", res.BoardWarning)
	}
}

// TestPromptTemplateCLI 는 CLI 빈 틀 출력과 종류 검증을 본다(#98·#114).
func TestPromptTemplateCLI(t *testing.T) {
	wantAutonomous := []string{"자율 실행 원칙", "사용자 되묻기 금지", "a2a_send_message", "승인 등급 C", "에스컬레이션"}
	for _, kind := range []string{"task", "review", "investigate"} {
		tpl, err := PromptTemplate(kind)
		if err != nil {
			t.Fatalf("틀 %s: %v", kind, err)
		}
		// 틀 자체가 계약을 만족해야 쓸모 있다
		if rep, cerr := contractCheck("enforce", tpl, kind, ""); cerr != nil || rep.Warning != "" {
			t.Fatalf("%s 틀이 자기 계약을 통과하지 못한다: %v", kind, cerr)
		}
		for _, want := range wantAutonomous {
			if !strings.Contains(tpl, want) {
				t.Errorf("%s 틀에 자율 실행 원칙 문구 %q 가 없다", kind, want)
			}
		}
	}
	if _, err := contractCheck("enforce", "## 자율 실행 원칙\n"+autonomousExecutionBody, "task", ""); err == nil {
		t.Fatal("자율 실행 원칙만 있는 프롬프트가 필수 항목 검사를 통과했다")
	}
	if _, err := PromptTemplate("nope"); err == nil {
		t.Fatal("없는 종류가 통과됐다")
	}
}

// TestContractAppendixReachesWorker 는 작업자 프롬프트에 자율 실행 원칙·검증·보고 문구가 붙는지 본다(#98·#114).
func TestContractAppendixReachesWorker(t *testing.T) {
	wantPhrases := []string{"자율 실행 원칙(#114)", "사용자 되묻기 금지", "a2a_send_message", "승인 등급 C", "에스컬레이션", "보고 계약", "echo 개수검증", "EVIDENCE:"}
	for _, tc := range []struct {
		name      string
		untilDone bool
	}{
		{name: "until_done_false", untilDone: false},
		{name: "until_done_true", untilDone: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := filepath.Join(t.TempDir(), "tools.log")
			prompts := filepath.Join(t.TempDir(), "prompts.log")
			acptest.LogMethods(t, logs)
			acptest.LogPrompts(t, prompts)
			d := newTestDispatcher(t, newMockPool(t))
			writeJobsConfig(t, `{}`)
			delegateAgy(t, d, map[string]any{"prompt": writePrompt + " 검증해라", "verify": "echo 개수검증", "until_done": tc.untilDone})
			raw, err := os.ReadFile(prompts)
			if err != nil {
				t.Fatalf("프롬프트 로그 읽기 실패: %v", err)
			}
			got := string(raw)
			for _, want := range wantPhrases {
				if !strings.Contains(got, want) {
					t.Errorf("%s: 작업자 프롬프트에 %q 가 없다\n%s", tc.name, want, got)
				}
			}
		})
	}
}

// TestJobPromptDefaultContractOffInTests 는 TestMain 의 off 설정이 실제로 적용됐는지 본다(#98).
func TestJobPromptDefaultContractOffInTests(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	delegateAgy(t, d, map[string]any{"prompt": writePrompt}) // writePrompt 로 위임해도 경고·오류가 나면 안 된다
	if _, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{"prompt": "계약 무시"}); err != nil {
		t.Fatalf("테스트 기본 off 가 안 통한다: %v", err)
	}
}

var _ = board.Task{} // board 패키지 참조 유지(제거 시 임포트 정리)
