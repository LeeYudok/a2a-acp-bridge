package dispatch

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/LeeYudok/dok3orchestrator/internal/acp"
	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/claude"
)

// delegateACP 는 ACP 에이전트 위임을 시작한다(#60)
func (d *Dispatcher) delegateACP(ctx context.Context, agentID string, pool *acp.SessionPool, args map[string]any) (AgyDelegateResult, error) {
	sid, cwd := d.resolveAgentSession(agentID, args, "session_id")
	t := agyTurn{
		from: d.caller(args), cwd: cwd, sid: sid, prompt: strArg(args, "prompt", ""),
		sessionName: strArg(args, "session_name", ""), mode: strArg(args, "mode", ""), model: strArg(args, "model", ""),
	}
	// ACP 위임도 sandbox·permission 인자를 받는다(#98). 리뷰 계약 분류가 이를 읽는다.
	if s := strArg(args, "sandbox", ""); s != "" {
		return d.startJob(ctx, args, agentID, acpBackend{pool: pool}, t, jobExtra{sandbox: s})
	}
	return d.startJob(ctx, args, agentID, acpBackend{pool: pool}, t, jobExtra{})
}

// jobExtra 는 실행기별 명세다
type jobExtra struct {
	sandbox, permissionMode string
	// piSession 이면 세션 ID 가 없을 때 작업 ID 로 결정적인 Pi 세션 ID 를 만든다
	piSession bool
}

// startJob 은 어느 실행기든 같은 작업 루프로 위임을 시작한다. 실행 명세를 보드에 저장해 끝까지 이어 가고,
// 재시작 뒤 복구와 대체 에이전트 넘김을 할 수 있게 한다(#60·#67·#68). extra 는 실행기별 명세(샌드박스·권한)다.
func (d *Dispatcher) startJob(ctx context.Context, args map[string]any, agentID string, backend jobBackend, t agyTurn, extra jobExtra) (AgyDelegateResult, error) {
	cfg, err := loadJobsConfig()
	if err != nil {
		return AgyDelegateResult{}, err
	}
	if t.from, t.fromSession, err = d.resolveFromSession(args, t.from); err != nil {
		return AgyDelegateResult{}, err
	}
	spec, err := jobSpec(agentID, args, cfg)
	if err != nil {
		return AgyDelegateResult{}, err
	}
	if spec.Fallback, _, err = d.fallbackFor(agentID, args, cfg); err != nil {
		return AgyDelegateResult{}, err
	}
	if t.sid == "" && d.Board.CooldownUntil(agentID) > 0 {
		for i, cand := range spec.Fallback {
			if d.Board.CooldownUntil(cand) > 0 {
				continue
			}
			if candBackend, _, berr := d.backendFor(cand, spec); berr == nil {
				orig := agentID
				agentID = cand
				backend = candBackend
				spec.Fallback = append(slices.Clone(spec.Fallback[:i]), spec.Fallback[i+1:]...)
				spec.Handoffs = append(spec.Handoffs, fmt.Sprintf("%s→%s: %s 사용량 한도(쿨다운) 중 자동 우회", orig, cand, orig))
				break
			}
		}
	}
	if spec.Judge, spec.JudgeAgents, err = judgeSpec(args, cfg); err != nil {
		return AgyDelegateResult{}, err
	}
	spec.SkipEvidence = !boolArg(args, "require_evidence", cfg.requireEvidence())
	spec.Sandbox, spec.PermissionMode = extra.sandbox, extra.permissionMode
	spec.Mode = t.mode                // 읽기 전용 분류(readOnlyJob)가 ACP mode=plan 도 본다(#98)
	spec.ReadOnly = readOnlyJob(spec) // 계약 검사에서 리뷰 위임(읽기 전용)을 분류하는 데 쓴다(#98)
	// 위임 프롬프트 계약 접수 게이트(#98). enforce 면 빠진 항목을 알리고 거절한다.
	contract, err := contractCheck(cfg.PromptContract, t.prompt, delegationKind(spec.ReadOnly), strArg(args, "verify", ""))
	if err != nil {
		return AgyDelegateResult{}, err
	}
	// 단일 위임에 독립 항목이 여러 개 들어왔는지 검사한다(#97). 그룹 내부 위임은 제외한다.
	_, inGroup := ctx.Value(groupContextKey{}).(groupMember)
	var splitRep ParallelSplitReport
	if !inGroup {
		if splitRep, err = parallelSplitCheck(cfg.parallelSplitMode(), t.prompt, d.slotSummary()); err != nil {
			return AgyDelegateResult{}, err
		}
	}
	if err := d.checkJobOptions(ctx, agentID, t.from, spec); err != nil {
		return AgyDelegateResult{}, err
	}
	var reviewWarn string
	if !inGroup {
		autoRes, handled, warn, gerr := d.maybeAutoReviewGroup(ctx, args, agentID, spec, t, cfg, contract, splitRep)
		if gerr != nil || handled {
			return autoRes, gerr
		}
		reviewWarn = warn
	}
	var claudeSession string
	if _, ok := backend.(claudeBackend); ok && t.sid == "" {
		claudeSession, err = claude.NewSessionID()
		if err != nil {
			return AgyDelegateResult{}, err
		}
	}
	msg, err := d.startDelegation(ctx, args, &t.cwd, t.from, agentID, t.prompt, t.sid)
	if err != nil {
		return AgyDelegateResult{}, err
	}
	t.taskID = msg.TaskID
	if claudeSession != "" {
		t.sid, t.newSession = claudeSession, true
		if t.sessionName != "" {
			_, _ = d.Board.UpsertSession(t.sessionName, agentID, t.sid, t.cwd, t.mode, t.model)
		}
	}
	if extra.piSession && t.sid == "" {
		t.sid = deterministicPiSessionID(agentID, t.sessionName, t.cwd, t.taskID)
		if t.sessionName != "" {
			_, _ = d.Board.UpsertSession(t.sessionName, agentID, t.sid, t.cwd, t.mode, t.model)
		}
	}
	spec.Prompt, spec.Cwd, spec.Mode, spec.Model, spec.SessionName = t.prompt, t.cwd, t.mode, t.model, t.sessionName
	if _, isACP := backend.(acpBackend); !isACP {
		spec.Mode = "" // job.mode 는 ACP 모드만 담는다. 샌드박스·권한은 각자 칸에 있다
	}
	extraWarning := joinWarnings(splitRep.Warning, reviewWarn)
	r := jobRun{agentID: agentID, backend: backend, t: t, prompt: t.prompt, sessionPolicy: &cfg, contract: contract, extraWarning: extraWarning}
	if _, err := d.Board.UpdateTaskJob(t.taskID, &spec, func(task *board.Task) error {
		if t.fromSession != "" {
			task.CreatorSession = t.fromSession
		}
		if t.sid != "" {
			task.SessionRef = t.sid // 결정적 Pi 세션처럼 시작 전에 정한 세션도 복구가 볼 수 있게 남긴다
		}
		// 프롬프트 계약·병렬 분해 검사 결과를 위임 기록에 남긴다(#97·#98). 경고가 있을 때만 기록한다.
		if contract.Warning != "" {
			task.Artifacts = append(task.Artifacts, board.Artifact{Name: contractArtifactName, Path: contract.Warning})
		}
		if splitRep.Warning != "" {
			task.Artifacts = append(task.Artifacts, board.Artifact{Name: parallelSplitArtifactName, Path: splitRep.Warning})
		}
		return nil
	}); err != nil {
		_, _ = d.Board.UpsertTask(t.from, agentID, t.prompt, "failed", t.taskID, t.sid)
		return AgyDelegateResult{}, err
	}
	if !boolArg(args, "async", false) {
		return d.runJob(ctx, r)
	}
	d.goAsyncJob(t.taskID, func(actx context.Context) { _, _ = d.runJob(actx, r) })
	return AgyDelegateResult{
		Agent: agentID, Protocol: backend.protocol(), SessionID: t.sid, SessionName: t.sessionName,
		TaskID: t.taskID, StopReason: "queued", ToolCalls: []string{}, Async: true,
		BoardWarning: joinWarnings(contract.Warning, extraWarning),
	}, nil
}

func jobSpec(agentID string, args map[string]any, cfg jobsConfig) (board.TaskJob, error) {
	resume := strArg(args, "resume", board.ResumeSession)
	if resume != board.ResumeManual && resume != board.ResumeSession {
		return board.TaskJob{}, fmt.Errorf("resume 은 %s 또는 %s 이어야 합니다: %q", board.ResumeManual, board.ResumeSession, resume)
	}
	attempts := defaultJobAttempts
	if cfg.MaxAttempts > 0 {
		attempts = cfg.MaxAttempts
	}
	if v, ok := args["max_attempts"]; ok && v != nil {
		n, err := poolInt(v, "max_attempts")
		if err != nil {
			return board.TaskJob{}, err
		}
		attempts = n
	}
	if attempts < 1 || attempts > maxJobAttempts {
		return board.TaskJob{}, fmt.Errorf("max_attempts 는 1~%d 이어야 합니다: %d", maxJobAttempts, attempts)
	}
	return board.TaskJob{
		Agent: agentID, Verify: strArg(args, "verify", ""), Resume: resume, HoldLease: boolArg(args, "hold_lease", false),
		UntilDone:    boolArg(args, "until_done", true),
		StallTimeout: cfg.StallTimeout,
		Phase:        board.JobRunning, MaxAttempts: attempts, Runner: runnerID, RunnerPID: os.Getpid(),
	}, nil
}

// checkJobOptions 는 hold_lease 권한과 대체 에이전트 목록을 검사한다
func (d *Dispatcher) checkJobOptions(ctx context.Context, agentID, from string, spec board.TaskJob) error {
	if spec.HoldLease {
		if actor := d.PrivilegedActor(ctx); actor == "" || actor == "user" || actor != from {
			return fmt.Errorf("hold_lease 는 호스트가 지정한 A2A_AGENT_ID 와 같은 발신자만 쓸 수 있습니다")
		}
	}
	seen := []string{agentID}
	for _, id := range spec.Fallback {
		if slices.Contains(seen, id) {
			return fmt.Errorf("fallback 에 같은 에이전트가 두 번 있거나 위임 대상과 같습니다: %s", id)
		}
		seen = append(seen, id)
		if _, _, err := d.backendFor(id, spec); err != nil {
			return fmt.Errorf("fallback: %w", err)
		}
		if card, ok := agents.Find(id); ok && card.Executor != nil && card.Executor.Type == "codex" {
			if err := d.checkCodexSandbox(ctx, spec.Sandbox); err != nil {
				return fmt.Errorf("fallback %s: %w", id, err)
			}
		}
	}
	return nil
}

// stringList 는 JSON 배열이나 쉼표로 구분한 문자열을 문자열 목록으로 바꾼다
func stringList(v any) ([]string, error) {
	var out []string
	switch x := v.(type) {
	case nil:
		return nil, nil
	case string:
		for _, part := range strings.Split(x, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	case []string:
		out = append(out, x...)
	case []any:
		for _, e := range x {
			s, ok := e.(string)
			if !ok || s == "" {
				return nil, fmt.Errorf("fallback 은 에이전트 ID 문자열 목록이어야 합니다")
			}
			out = append(out, s)
		}
	default:
		return nil, fmt.Errorf("fallback 은 에이전트 ID 문자열 목록이어야 합니다")
	}
	return out, nil
}

// goAsyncJob 은 요청과 분리된 컨텍스트로 백그라운드 작업을 띄우고 즉시 취소 핸들을 등록한다(#100).
func (d *Dispatcher) goAsyncJob(taskID string, fn func(context.Context)) {
	ctx, cancel := d.asyncContext()
	d.registerActiveJob(taskID, cancel)
	d.asyncWG.Add(1)
	go func() {
		defer d.asyncWG.Done()
		defer func() {
			d.unregisterActiveJob(taskID)
			cancel()
		}()
		fn(ctx)
	}()
}
