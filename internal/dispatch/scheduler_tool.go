package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/claude"
)

// QueueActionResult 는 enqueue·approve 응답이다.
type QueueActionResult struct {
	Task     board.Task     `json:"task"`
	Schedule ScheduleReport `json:"schedule"`
}

// QueueStatusResult 는 status 응답이다.
type QueueStatusResult struct {
	Scheduler board.SchedulerState `json:"scheduler"`
	Tasks     []board.Task         `json:"tasks"`
}

func queueTool() ToolSchema {
	props := withJobProps(map[string]any{
		"action":                enumProp([]string{"enqueue", "approve", "status", "dispatch", "agent_return"}),
		"task_id":               strProp("승인할 대기 작업 ID (approve 전용)"),
		"agent_id":              strProp("복귀한 에이전트 ID (agent_return 전용, 선택)"),
		"title":                 strProp("작업 제목 (선택, 생략 시 prompt 요약)"),
		"prompt":                strProp("대기열에 등록할 작업 프롬프트 (enqueue 필수)"),
		"approved":              map[string]any{"type": "boolean", "description": "사용자 실행 승인 여부 (기본 false)"},
		"priority":              map[string]any{"type": "integer", "description": "우선순위(클수록 먼저 배정, 기본 0)"},
		"depends_on":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "선행 작업 task_id 목록(DAG)"},
		"agents":                map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "허용/선호 에이전트 ID 목록 (비면 가용 전체)"},
		"required_capabilities": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "필요한 Agent Card 역량 키 목록"},
		"issue_ref":             strProp("연관 이슈 참조 (예: #108)"),
		"scope":                 strProp("사용자 작업 범위 ID (범위 완료 시 자동 보고)"),
		"worktree_base":         strProp("배정 시 생성할 전용 워크트리 Git 리비전 (예: HEAD)"),
		"cwd":                   strProp("작업 디렉터리 (선택)"),
		"mode":                  enumProp(modeEnum),
		"model":                 strProp("적용할 모델 ID (선택)"),
		"sandbox":               enumProp([]string{"read-only", "workspace-write", "danger-full-access"}),
		"permission_mode":       enumProp(claude.PermissionModes),
		"read_only":             map[string]any{"type": "boolean", "description": "읽기 전용 작업 여부"},
		"from_agent":            fromProp(),
	})
	return ToolSchema{
		Name:        "a2a_task_queue",
		Description: "승인된 대기 작업(DAG)을 등록·승인·조회하고 가용한 에이전트에 즉시 자동 배정합니다(#108). action: enqueue | approve | status | dispatch | agent_return.",
		InputSchema: objectSchema(props, "action"),
	}
}

func (d *Dispatcher) callTaskQueue(ctx context.Context, args map[string]any) (any, error) {
	switch action := strArg(args, "action", "status"); action {
	case "enqueue":
		return d.callQueueEnqueue(ctx, args)
	case "approve":
		return d.callQueueApprove(ctx, args)
	case "status":
		state, tasks, err := d.Board.SchedulerStatus()
		if err != nil {
			return nil, err
		}
		return QueueStatusResult{Scheduler: state, Tasks: tasks}, nil
	case "dispatch":
		return d.ScheduleTasksContext(ctx)
	case "agent_return":
		if agentID := strArg(args, "agent_id", ""); agentID != "" {
			if err := d.Board.ClearCooldown(agentID); err != nil {
				return nil, err
			}
		}
		return d.ScheduleTasksContext(ctx)
	default:
		return nil, fmt.Errorf("a2a_task_queue: 알 수 없는 action %q (enqueue|approve|status|dispatch|agent_return)", action)
	}
}

func (d *Dispatcher) callQueueEnqueue(ctx context.Context, args map[string]any) (QueueActionResult, error) {
	cfg, err := loadJobsConfig()
	if err != nil {
		return QueueActionResult{}, err
	}
	q, err := d.parseQueueSpec(args, cfg)
	if err != nil {
		return QueueActionResult{}, err
	}
	creator := d.caller(args)
	if q.Approved {
		if err := d.authorizeQueueApproval(ctx, creator); err != nil {
			return QueueActionResult{}, err
		}
		q.ApprovedBy = creator
	}
	task, err := d.Board.EnqueueTask(creator, strArg(args, "title", ""), q)
	if err != nil {
		return QueueActionResult{}, err
	}
	srep, err := d.ScheduleTasksContext(ctx)
	if err != nil {
		return QueueActionResult{}, err
	}
	if updated, gerr := d.Board.GetTask(task.TaskID); gerr == nil {
		task = updated
	}
	return QueueActionResult{Task: task, Schedule: srep}, nil
}

func (d *Dispatcher) callQueueApprove(ctx context.Context, args map[string]any) (QueueActionResult, error) {
	taskID := strArg(args, "task_id", "")
	if taskID == "" {
		return QueueActionResult{}, fmt.Errorf("a2a_task_queue approve: task_id 가 필요합니다")
	}
	actor := d.caller(args)
	if err := d.authorizeQueueApproval(ctx, actor); err != nil {
		return QueueActionResult{}, err
	}
	task, err := d.Board.ApproveTask(taskID, actor)
	if err != nil {
		return QueueActionResult{}, err
	}
	srep, err := d.ScheduleTasksContext(ctx)
	if err != nil {
		return QueueActionResult{}, err
	}
	if updated, gerr := d.Board.GetTask(task.TaskID); gerr == nil {
		task = updated
	}
	return QueueActionResult{Task: task, Schedule: srep}, nil
}

func (d *Dispatcher) authorizeQueueApproval(ctx context.Context, actor string) error {
	if priv := d.PrivilegedActor(ctx); priv == "user" {
		return nil
	}
	if actor == "" || actor == agents.User {
		return nil
	}
	lease, err := d.Board.GetCoordinator()
	if err != nil {
		return err
	}
	if lease == nil || board.CoordinatorStatus(lease, time.Now()) != "active" || lease.Leader == actor {
		return nil
	}
	return fmt.Errorf("작업 승인은 user 또는 활성 지휘자(%s)만 할 수 있습니다", lease.Leader)
}

func (d *Dispatcher) parseQueueSpec(args map[string]any, cfg jobsConfig) (board.TaskQueue, error) {
	prompt := strings.TrimSpace(strArg(args, "prompt", ""))
	if prompt == "" {
		return board.TaskQueue{}, fmt.Errorf("a2a_task_queue enqueue: prompt 가 필요합니다")
	}
	resume := strArg(args, "resume", board.ResumeSession)
	if resume != board.ResumeManual && resume != board.ResumeSession {
		return board.TaskQueue{}, fmt.Errorf("resume 은 %s 또는 %s 이어야 합니다: %q", board.ResumeManual, board.ResumeSession, resume)
	}
	attempts := 0
	if v, ok := args["max_attempts"]; ok && v != nil {
		n, err := poolInt(v, "max_attempts")
		if err != nil {
			return board.TaskQueue{}, err
		}
		if n < 1 || n > maxJobAttempts {
			return board.TaskQueue{}, fmt.Errorf("max_attempts 는 1~%d 이어야 합니다: %d", maxJobAttempts, n)
		}
		attempts = n
	}
	priority := 0
	if v, ok := args["priority"]; ok && v != nil {
		n, err := signedIntArg(v, "priority")
		if err != nil {
			return board.TaskQueue{}, err
		}
		priority = n
	}
	judgeMode := strArg(args, "judge", "")
	if judgeMode != "" && judgeMode != judgeAuto && judgeMode != judgeOff {
		return board.TaskQueue{}, fmt.Errorf("judge 는 %s 또는 %s 이어야 합니다: %q", judgeAuto, judgeOff, judgeMode)
	}
	fallback, err := stringList(args["fallback"])
	if err != nil {
		return board.TaskQueue{}, err
	}
	sandbox := strArg(args, "sandbox", "")
	permMode := strArg(args, "permission_mode", "")
	mode := strArg(args, "mode", "")
	readOnly := boolArg(args, "read_only", false) || sandbox == "read-only" || permMode == "plan" || mode == "plan"
	if _, err := contractCheck(cfg.PromptContract, prompt, delegationKind(readOnly), strArg(args, "verify", "")); err != nil {
		return board.TaskQueue{}, err
	}
	q := board.TaskQueue{
		Approved:             boolArg(args, "approved", false),
		Priority:             priority,
		DependsOn:            strSliceArg(args, "depends_on"),
		Agents:               strSliceArg(args, "agents"),
		RequiredCapabilities: strSliceArg(args, "required_capabilities"),
		IssueRef:             strArg(args, "issue_ref", ""),
		Scope:                strArg(args, "scope", ""),
		Prompt:               prompt,
		Cwd:                  strArg(args, "cwd", d.DefaultCwd),
		WorktreeBase:         strArg(args, "worktree_base", ""),
		Mode:                 mode,
		Sandbox:              sandbox,
		PermissionMode:       permMode,
		ReadOnly:             readOnly,
		Model:                strArg(args, "model", ""),
		Verify:               strArg(args, "verify", ""),
		Resume:               resume,
		MaxAttempts:          attempts,
		Fallback:             fallback,
		Judge:                judgeMode,
		HoldLease:            boolArg(args, "hold_lease", false),
	}
	if v, ok := args["until_done"]; ok {
		if b, isBool := v.(bool); isBool {
			q.UntilDone = &b
		}
	}
	if v, ok := args["require_evidence"]; ok {
		if b, isBool := v.(bool); isBool {
			q.RequireEvidence = &b
		}
	}
	return q, nil
}

func signedIntArg(v any, key string) (int, error) {
	switch n := v.(type) {
	case int:
		return n, nil
	case int64:
		return int(n), nil
	case json.Number:
		if i, err := strconv.Atoi(strings.TrimSpace(n.String())); err == nil {
			return i, nil
		}
	case float64:
		if float64(int(n)) == n {
			return int(n), nil
		}
	}
	return 0, fmt.Errorf("%s 는 정수여야 합니다: %v", key, v)
}

func (d *Dispatcher) reportCompletedScope(done board.CompletedScopeReport, cfg jobsConfig) {
	var b strings.Builder
	fmt.Fprintf(&b, "범위(%s) 작업 완료 보고: 전체 %d건 (완료 %d, 실패 %d, 취소 %d)\n",
		done.Scope, done.Summary.Total, done.Summary.Completed, done.Summary.Failed, done.Summary.Canceled)
	lastTaskID := ""
	for _, t := range done.Tasks {
		lastTaskID = t.TaskID
		verified := ""
		if t.Job != nil && t.Job.Verified {
			verified = " [verified]"
		}
		fmt.Fprintf(&b, "EVIDENCE: task=%s state=%s assignee=%s%s\n", t.TaskID, t.State, t.Assignee, verified)
	}
	b.WriteString("UNVERIFIED: 없음")
	reporter := d.schedulerActor()
	_, _ = d.Board.SendMessage(reporter, done.Recipient, strings.TrimSpace(b.String()), "reply", lastTaskID)
	if len(done.Tasks) > 0 {
		d.notifyTask(&cfg, done.Tasks[len(done.Tasks)-1], "completed", b.String())
	}
}
