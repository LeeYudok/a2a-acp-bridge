package dispatch

import "os"

// isolateJobsConfig 는 개발 머신의 jobs.json(기본 체인·판정 설정)을 테스트가 읽지 않게 한다(#71 교훈)
func isolateJobsConfig() {
	_ = os.Setenv("A2A_JOBS_FILE", "/nonexistent/dok3orchestrator-test/jobs.json")
}
