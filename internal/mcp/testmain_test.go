package mcp

import (
	"os"
	"testing"
)

// TestMain 은 개발 머신의 jobs.json·상시 데몬 환경변수를 테스트가 읽지 않게 한다(#71·#100 교훈)
func TestMain(m *testing.M) {
	_ = os.Setenv("A2A_JOBS_FILE", "/nonexistent/dok3orchestrator-test/jobs.json")
	_ = os.Unsetenv("A2A_AGENT_CREDENTIALS_FILE")
	_ = os.Unsetenv("A2A_AGENT_TOKEN")
	_ = os.Unsetenv("A2A_SERVER_URL")
	_ = os.Unsetenv("A2A_SERVER_TOKEN")
	_ = os.Unsetenv("A2A_SERVER_TOKEN_FILE")
	_ = os.Unsetenv("A2A_PRIVILEGED_WRITE_TOKEN")
	os.Exit(m.Run())
}
