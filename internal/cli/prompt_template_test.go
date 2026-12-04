package cli

import (
	"io"
	"os"
	"strings"
	"testing"
)

// TestRunPromptTemplateCmdIncludesAutonomousRules 는 prompt-template CLI 출력에 자율 실행 원칙(#114)이 포함되는지 확인한다.
func TestRunPromptTemplateCmdIncludesAutonomousRules(t *testing.T) {
	wantPhrases := []string{"자율 실행 원칙", "사용자 되묻기 금지", "a2a_send_message", "승인 등급 C", "에스컬레이션"}
	for _, kind := range []string{"task", "review", "investigate"} {
		t.Run(kind, func(t *testing.T) {
			oldStdout := os.Stdout
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatalf("파이프 생성 실패: %v", err)
			}
			os.Stdout = w
			runErr := runPromptTemplateCmd([]string{kind})
			_ = w.Close()
			os.Stdout = oldStdout
			out, readErr := io.ReadAll(r)
			_ = r.Close()
			if runErr != nil {
				t.Fatalf("prompt-template %s 실패: %v", kind, runErr)
			}
			if readErr != nil {
				t.Fatalf("출력 읽기 실패: %v", readErr)
			}
			got := string(out)
			for _, want := range wantPhrases {
				if !strings.Contains(got, want) {
					t.Errorf("prompt-template %s 출력에 %q 가 없다", kind, want)
				}
			}
		})
	}
	if err := runPromptTemplateCmd(nil); err == nil {
		t.Fatal("인자 없이 통과됐다")
	}
	if err := runPromptTemplateCmd([]string{"unknown"}); err == nil {
		t.Fatal("알 수 없는 종류가 통과됐다")
	}
}
