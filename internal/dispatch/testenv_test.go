package dispatch

import (
	"os"
	"path/filepath"
)

// isolateJobsConfig 는 개발 머신의 jobs.json(기본 체인·판정 설정)을 테스트가 읽지 않게 한다(#71 교훈).
// 프롬프트 계약은 테스트에서 기본 off 로 둔다 — 개별 테스트가 writeJobsConfig 로 다시 쓸 수 있다(#98).
// 기존 테스트의 가짜 에이전트는 EVIDENCE 없이 답하므로 근거 되묻기(#95)는 끈 설정을 쓴다.
// 근거 되묻기는 evidence_test.go 가 따로 켜서 검사한다.
func isolateJobsConfig() {
	dir, err := os.MkdirTemp("", "dok3orchestrator-test-jobs-")
	if err != nil {
		panic(err)
	}
	path := filepath.Join(dir, "jobs.json")
	if err := os.WriteFile(path, []byte(`{"require_evidence": false}`), 0o600); err != nil {
		panic(err)
	}
	_ = os.Setenv("A2A_JOBS_FILE", path)
}

// isolatePromptContractOff 는 임시 jobs.json 에 prompt_contract: off 를 적어 테스트가 계약 검사 없이
// 위임하도록 한다(#98). 돌려준 함수는 시험 종료 뒤 임시 파일을 지운다.
func isolatePromptContractOff() func() {
	dir, err := os.MkdirTemp("", "dok3-dispatch-test")
	if err != nil {
		return func() {}
	}
	path := filepath.Join(dir, "jobs.json")
	_ = os.WriteFile(path, []byte(`{"prompt_contract":"off","require_evidence":false}`), 0o600)
	_ = os.Setenv("A2A_JOBS_FILE", path)
	return func() { _ = os.RemoveAll(dir) }
}
