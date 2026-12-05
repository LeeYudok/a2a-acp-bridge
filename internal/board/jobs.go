package board

import (
	"errors"
	"fmt"
)

// 작업 단계(TaskJob.Phase)
const (
	JobRunning      = "running"      // 런타임에서 턴 실행 중
	JobSettling     = "settling"     // 시도를 마친 세션에서 진행 기록을 남기는 중
	JobHandingOff   = "handing_off"  // 한도 임계값 도달로 작업(및 지휘권)을 인계하는 중(#106)
	JobVerifying    = "verifying"    // 완료 조건 검증 명령 실행 중
	JobReconnecting = "reconnecting" // 재시작 후 런타임 세션에 다시 붙는 중
	JobInterrupted  = "interrupted"  // 실행 프로세스가 사라져 사람이 확인해야 함
	JobSuspended    = "suspended"    // 실행 시간 상한으로 멈춤. 프로세스가 끝나면 복구가 이어 간다
	JobDone         = "done"         // 완료·실패·취소로 종료
)

// 재개 정책(TaskJob.Resume)
const (
	ResumeManual  = "manual"  // 중단되면 input-required 로 두고 사람이 판단한다
	ResumeSession = "session" // 런타임 세션에 다시 붙어 이어서 실행한다
)

var (
	// ErrNoJob 은 작업 명세가 없는 태스크를 갱신하려 할 때 반환한다
	ErrNoJob = errors.New("작업 명세가 없음")
	// ErrNotJobOwner 는 다른 프로세스가 넘겨받은 작업을 고치려 할 때 반환한다
	ErrNotJobOwner = errors.New("작업을 실행하는 프로세스가 아님")
	// ErrJobClosed 는 이미 끝난(completed·failed·canceled) 작업을 고치려 할 때 반환한다
	ErrJobClosed = errors.New("이미 끝난 작업")
)

// TaskJob 은 서버 재시작 뒤에도 작업을 이어가기 위해 보드에 저장하는 실행 명세다(#60)
type TaskJob struct {
	Agent           string          `json:"agent"`
	Prompt          string          `json:"prompt"`
	Cwd             string          `json:"cwd"`
	Mode            string          `json:"mode,omitempty"`
	Sandbox         string          `json:"sandbox,omitempty"`         // Codex·Pi 샌드박스
	PermissionMode  string          `json:"permission_mode,omitempty"` // Claude 권한 모드
	ReadOnly        bool            `json:"read_only,omitempty"`       // 읽기 전용으로 시작한 작업. 다른 실행기로 넘겨도 유지한다
	Model           string          `json:"model,omitempty"`
	SessionName     string          `json:"session_name,omitempty"`
	Verify          string          `json:"verify,omitempty"`
	Resume          string          `json:"resume"`
	HoldLease       bool            `json:"hold_lease,omitempty"`
	UntilDone       bool            `json:"until_done,omitempty"` // 완료 표시가 나올 때까지 같은 세션에서 계속한다(#67)
	Phase           string          `json:"phase"`
	Attempts        int             `json:"attempts"`
	VerifyRuns      int             `json:"verify_runs,omitempty"` // verify 명령을 시작한 횟수. 검증 단계 보류·재개도 max_attempts 로 묶는다
	StallTimeout    string          `json:"stall_timeout,omitempty"`
	MaxAttempts     int             `json:"max_attempts"`
	Runner          string          `json:"runner,omitempty"`
	RunnerPID       int             `json:"runner_pid,omitempty"`
	LastError       string          `json:"last_error,omitempty"`
	Judge           string          `json:"judge,omitempty"`         // 완료 판정: auto(기본) 또는 off(#83)
	SkipEvidence    bool            `json:"skip_evidence,omitempty"` // true 면 최종 답에 EVIDENCE 가 없어도 되묻지 않는다(#95 require_evidence=false)
	JudgeAgents     []string        `json:"judge_agents,omitempty"`  // 판정자 후보 순서
	VerdictEvidence string          `json:"verdict_evidence,omitempty"`
	Settlement      *JobSettlement  `json:"settlement,omitempty"`
	Verdict         string          `json:"verdict,omitempty"`         // 마지막 판정 결과 "<판정자>: DONE|CONTINUE: …"
	NotBefore       float64         `json:"not_before,omitempty"`      // 이 시각(Unix 초) 전에는 복구가 넘겨받지 않는다(#82)
	QuotaWaits      int             `json:"quota_waits,omitempty"`     // 사용량 한도로 보류한 횟수. 상한을 넘으면 사람 확인으로 넘긴다(#82)
	FreshResume     bool            `json:"fresh_resume,omitempty"`    // 세션 없이 보류해 재개 때 원래 요청으로 새로 시작한다(#82)
	Verified        bool            `json:"verified,omitempty"`        // verify 명령이 통과해 끝났을 때만 true
	Fallback        []string        `json:"fallback,omitempty"`        // 남은 대체 에이전트(#68)
	Handoffs        []string        `json:"handoffs,omitempty"`        // "이전→다음: 사유" 넘김 이력
	Usage           *UsageMetrics   `json:"usage,omitempty"`           // 최근 관측된 컨텍스트·계정 사용량(#106)
	Handoff         *HandoffRecord  `json:"handoff,omitempty"`         // 진행 중이거나 마지막으로 완료한 사전 인계 기록(#106)
	HandoffHistory  []HandoffRecord `json:"handoff_history,omitempty"` // 이전 완료 인계 이력(#106)
}

// JobSettlement records the pending outcome and the separate note-writing budget.
type JobSettlement struct {
	State    string `json:"state"`
	Reason   string `json:"reason"`
	Reply    string `json:"reply,omitempty"`
	Attempts int    `json:"attempts"`
	Note     string `json:"note,omitempty"`
}

// UpdateTaskJob 은 보드 잠금 안에서 태스크의 작업 명세를 고친다. create 가 있으면 명세가 없을 때 만든다.
func (b *Board) UpdateTaskJob(taskID string, create *TaskJob, fn func(*Task) error) (Task, error) {
	var out Task
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		i := findTask(st.Tasks, taskID)
		if i < 0 {
			return fmt.Errorf("%s: 태스크를 찾을 수 없음", taskID)
		}
		t := &st.Tasks[i]
		if t.Job == nil {
			if create == nil {
				return fmt.Errorf("%s: %w", taskID, ErrNoJob)
			}
			job := *create
			t.Job = &job
		}
		if fn != nil {
			if err := fn(t); err != nil {
				return err
			}
		}
		t.UpdatedAt = nowSeconds()
		out = attachMessages(*t, st.Messages)
		return b.save(st)
	})
	return out, err
}

// UpdateOwnedJob 은 runner 가 작업을 소유하고 작업이 아직 끝나지 않았을 때만 fn 을 적용한다
func (b *Board) UpdateOwnedJob(taskID, runner string, fn func(*Task) error) (Task, error) {
	return b.UpdateTaskJob(taskID, nil, func(t *Task) error {
		if err := ownedOpen(t, runner); err != nil {
			return err
		}
		return fn(t)
	})
}

// FinishOwnedJob 은 소유자를 확인한 뒤 응답을 남기고 태스크를 state 로 바꾼다. mut 로 명세를 함께 고친다.
func (b *Board) FinishOwnedJob(taskID, runner, from, to, content, state, session string, mut func(*TaskJob)) error {
	return b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		i := findTask(st.Tasks, taskID)
		if i < 0 {
			return fmt.Errorf("%s: 태스크를 찾을 수 없음", taskID)
		}
		if err := ownedOpen(&st.Tasks[i], runner); err != nil {
			return err
		}
		if mut != nil {
			mut(st.Tasks[i].Job)
		}
		if _, err := addMessageReply(&st, from, to, content, "reply", taskID, state, session, "", st.Tasks[i].CreatorSession, MessageContract()); err != nil {
			return err
		}
		return b.save(st)
	})
}

func ownedOpen(t *Task, runner string) error {
	switch {
	case t.Job == nil:
		return fmt.Errorf("%s: %w", t.TaskID, ErrNoJob)
	case t.Job.Runner != runner:
		return fmt.Errorf("%s: %w", t.TaskID, ErrNotJobOwner)
	case terminalState(t.State):
		return fmt.Errorf("%s: %w (%s)", t.TaskID, ErrJobClosed, t.State)
	}
	return nil
}

// ClaimOrphanJobs 는 실행 프로세스를 잃은 working 작업을 runner 로 넘겨받고 넘겨받은 목록을 반환한다.
// orphan 이 true 를 돌려준 작업만 넘겨받는다. 여러 서버가 동시에 시작해도 한 작업은 한 서버만 받는다.
func (b *Board) ClaimOrphanJobs(runner string, pid int, orphan func(Task) bool) ([]Task, error) {
	var claimed []Task
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		for i := range st.Tasks {
			t := &st.Tasks[i]
			if t.Job == nil || t.State != "working" || !orphan(*t) {
				continue
			}
			t.Job.Runner, t.Job.RunnerPID = runner, pid
			t.UpdatedAt = nowSeconds()
			claimed = append(claimed, *t)
		}
		if len(claimed) == 0 {
			return nil
		}
		return b.save(st)
	})
	return claimed, err
}

// ReapStaleTasksWithoutJob 은 작업 명세(Job)가 없는 stale working 태스크를 input-required 로 전이하고
// 유령 작업이 풀에 쌓이지 않게 정리한다(#100).
func (b *Board) ReapStaleTasksWithoutJob(cutoff float64, reason string) ([]Task, error) {
	var reaped []Task
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		now := nowSeconds()
		for i := range st.Tasks {
			t := &st.Tasks[i]
			if t.Job != nil || t.State != "working" || t.UpdatedAt > cutoff {
				continue
			}
			t.State = "input-required"
			t.UpdatedAt = now
			from := t.Assignee
			if from == "" {
				from = "user"
			}
			to := t.Creator
			if to == "" {
				to = "user"
			}
			_, _ = addMessageReply(&st, from, to, reason, "sync", t.TaskID, "", "", "", t.CreatorSession, MessageContract())
			reaped = append(reaped, attachMessages(*t, st.Messages))
		}
		if len(reaped) == 0 {
			return nil
		}
		return b.save(st)
	})
	return reaped, err
}

func findTask(tasks []Task, taskID string) int {
	for i := range tasks {
		if tasks[i].TaskID == taskID {
			return i
		}
	}
	return -1
}

// terminalState 는 더 이상 실행하지 않는 태스크 상태인지 알려 준다
func terminalState(state string) bool {
	return state == "completed" || state == "failed" || state == "canceled"
}

// SetCooldown 은 에이전트를 until(Unix 초)까지 쓰지 않도록 기록한다(#82)
func (b *Board) SetCooldown(agent string, until float64) error {
	return b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		if st.Cooldowns == nil {
			st.Cooldowns = map[string]float64{}
		}
		if until > st.Cooldowns[agent] {
			st.Cooldowns[agent] = until
		}
		return b.save(st)
	})
}

// CooldownUntil 은 에이전트의 한도 대기가 끝나는 시각을 돌려준다. 대기 중이 아니면 0 이다.
func (b *Board) CooldownUntil(agent string) float64 {
	var until float64
	_ = b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		if v := st.Cooldowns[agent]; v > nowSeconds() {
			until = v
		}
		return nil
	})
	return until
}

// ClearCooldown 은 복귀한 에이전트의 한도 대기를 해제한다(#108).
func (b *Board) ClearCooldown(agent string) error {
	return b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		if _, ok := st.Cooldowns[agent]; !ok {
			return nil
		}
		delete(st.Cooldowns, agent)
		return b.save(st)
	})
}
