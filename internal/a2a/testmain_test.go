package a2a

import (
	"os"
	"testing"
)

// TestMain 은 개발 머신의 jobs.json 을 테스트가 읽지 않게 한다(#71 교훈)
func TestMain(m *testing.M) {
	_ = os.Setenv("A2A_JOBS_FILE", "/nonexistent/dok3orchestrator-test/jobs.json")
	os.Exit(m.Run())
}
