package dispatch

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"slices"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/datadir"
	"github.com/LeeYudok/dok3orchestrator/internal/notify"
)

// jobsConfig 는 모든 위임에 적용하는 작업 기본값이다(#81·#83). 데이터 폴더의 jobs.json,
// 재정의 A2A_JOBS_FILE. 파일이 없으면 기본 체인 없이 지금처럼 동작한다.
type jobsConfig struct {
	// DefaultFallback 은 위임에 fallback 이 없을 때 쓰는 대체 에이전트 체인이다. 위임 대상은 빼고 쓴다.
	DefaultFallback []string `json:"default_fallback,omitempty"`
	// MaxAttempts 는 위임에 max_attempts 가 없을 때의 기본값이다(0 이면 내장 기본값).
	MaxAttempts  int    `json:"max_attempts,omitempty"`
	StallTimeout string `json:"stall_timeout,omitempty"`
	// Judge 는 완료 판정 기본값이다: "auto"(기본) 또는 "off".
	Judge string `json:"judge,omitempty"`
	// JudgeAgents 는 완료 판정자 후보 순서다. 비어 있으면 DefaultFallback 을 쓴다.
	JudgeAgents        []string        `json:"judge_agents,omitempty"`
	CloseSessionOnDone *bool           `json:"close_session_on_done,omitempty"`
	SessionIdleTTL     string          `json:"session_idle_ttl,omitempty"`
	NotifyRaw          json.RawMessage `json:"notify,omitempty"`
	Notify             *notify.Config  `json:"-"`
	// PromptContract 는 위임 프롬프트 계약 검사 등급이다(#98): enforce(기본)·warn·off.
	PromptContract string `json:"prompt_contract,omitempty"`
	// MessageContract 는 보드 메시지 계약 모드다: warn(기본)·enforce·off(#102)
	MessageContract string `json:"message_contract,omitempty"`
	// RequireEvidence 는 위임 작업의 최종 답에 EVIDENCE 가 없을 때 같은 세션에 되물을지다. 기본 true(#95)
	RequireEvidence *bool `json:"require_evidence,omitempty"`
	// HandoffThresholds 는 컨텍스트 잔량·계정 사용 한도 사전 인계 임계값이다(#106)
	HandoffThresholds *HandoffThresholds `json:"handoff_thresholds,omitempty"`
	// WorkAssignment 는 양방향 일 배정(pull 요청·점호·진척 확인) 설정이다(#112)
	WorkAssignment *workAssignmentConfig `json:"work_assignment,omitempty"`
	// CoordinatorAbsentAfter 는 지휘자 마지막 heartbeat 이후 부재 박탈까지 기다리는 시간이다. 기본 180s(#105)
	CoordinatorAbsentAfter string `json:"coordinator_absent_after,omitempty"`
	// CoordinatorSuccession 은 coord.json 승인 목록이 비어 있을 때 보조로 쓰는 사전 승인 승계 우선순위 목록이다(#105)
	CoordinatorSuccession []string `json:"coordinator_succession,omitempty"`
	// ReviewQuorum 은 리뷰 위임·완료 판정의 최소 작업자 수다(#97). 비어 있으면 2. 1 이면 단일 리뷰 허용.
	ReviewQuorum *int `json:"review_quorum,omitempty"`
	// ReviewAgents 는 리뷰 기본 그룹 후보 순서다(#97). 비어 있으면 DefaultFallback 을 쓴다.
	ReviewAgents []string `json:"review_agents,omitempty"`
	// ParallelSplit 은 한 프롬프트에 독립 항목이 여러 개일 때 단일 위임 경고/차단 모드다(#97): warn(기본)·enforce·off.
	ParallelSplit string `json:"parallel_split,omitempty"`
}

const (
	defaultContextRemainingThreshold = 20.0
	defaultAccountUsedThreshold      = 85.0
)

// HandoffThresholds configures preemptive handoff thresholds before hitting hard limits (#106).
type HandoffThresholds struct {
	ContextRemainingPercent *float64 `json:"context_remaining_percent,omitempty"`
	ContextUsedPercent      *float64 `json:"context_used_percent,omitempty"`
	AccountUsedPercent      *float64 `json:"account_used_percent,omitempty"`
}

func (c jobsConfig) contextRemainingThreshold() float64 {
	if c.HandoffThresholds != nil {
		if c.HandoffThresholds.ContextRemainingPercent != nil {
			return *c.HandoffThresholds.ContextRemainingPercent
		}
		if c.HandoffThresholds.ContextUsedPercent != nil {
			return 100.0 - *c.HandoffThresholds.ContextUsedPercent
		}
	}
	return defaultContextRemainingThreshold
}

func (c jobsConfig) accountUsedThreshold() float64 {
	if c.HandoffThresholds != nil && c.HandoffThresholds.AccountUsedPercent != nil {
		return *c.HandoffThresholds.AccountUsedPercent
	}
	return defaultAccountUsedThreshold
}

func validateHandoffThresholds(t *HandoffThresholds) error {
	if t == nil {
		return nil
	}
	check := func(name string, p *float64) error {
		if p == nil {
			return nil
		}
		if math.IsNaN(*p) || math.IsInf(*p, 0) || *p <= 0 || *p > 100 {
			return fmt.Errorf("jobs.json handoff_thresholds.%s must be in (0, 100]: %v", name, *p)
		}
		return nil
	}
	if err := check("context_remaining_percent", t.ContextRemainingPercent); err != nil {
		return err
	}
	if err := check("context_used_percent", t.ContextUsedPercent); err != nil {
		return err
	}
	return check("account_used_percent", t.AccountUsedPercent)
}

// workAssignmentConfig 는 jobs.json 의 work_assignment 설정이다(#112).
type workAssignmentConfig struct {
	AutoRequestWork    bool   `json:"auto_request_work,omitempty"`
	IdleThreshold      string `json:"idle_threshold,omitempty"`
	ResponseTimeout    string `json:"response_timeout,omitempty"`
	RollcallInterval   string `json:"rollcall_interval,omitempty"`
	RollcallTimeout    string `json:"rollcall_timeout,omitempty"`
	ProgressCheckAfter string `json:"progress_check_after,omitempty"`
	DeputyAgent        string `json:"deputy_agent,omitempty"`
}

func (c jobsConfig) autoRequestWork() bool {
	return c.WorkAssignment != nil && c.WorkAssignment.AutoRequestWork
}

func (c jobsConfig) workResponseTimeout() time.Duration {
	if c.WorkAssignment != nil {
		if d, err := time.ParseDuration(c.WorkAssignment.ResponseTimeout); err == nil && d > 0 {
			return d
		}
	}
	return board.DefaultWorkResponseTimeout
}

func (c jobsConfig) idleThreshold() time.Duration {
	if c.WorkAssignment != nil {
		if d, err := time.ParseDuration(c.WorkAssignment.IdleThreshold); err == nil && d > 0 {
			return d
		}
	}
	return board.DefaultIdleThreshold
}

func (c jobsConfig) rollcallTimeout() time.Duration {
	if c.WorkAssignment != nil {
		if d, err := time.ParseDuration(c.WorkAssignment.RollcallTimeout); err == nil && d > 0 {
			return d
		}
	}
	return board.DefaultRollcallTimeout
}

func (c jobsConfig) progressCheckAfter() time.Duration {
	if c.WorkAssignment != nil {
		if d, err := time.ParseDuration(c.WorkAssignment.ProgressCheckAfter); err == nil && d > 0 {
			return d
		}
	}
	return board.DefaultProgressCheckAfter
}

func (c jobsConfig) deputyAgent() string {
	if c.WorkAssignment != nil {
		return c.WorkAssignment.DeputyAgent
	}
	return ""
}

func validateWorkAssignment(wa *workAssignmentConfig) error {
	if wa == nil {
		return nil
	}
	checks := []struct{ name, raw string }{
		{"idle_threshold", wa.IdleThreshold},
		{"response_timeout", wa.ResponseTimeout},
		{"rollcall_interval", wa.RollcallInterval},
		{"rollcall_timeout", wa.RollcallTimeout},
		{"progress_check_after", wa.ProgressCheckAfter},
	}
	for _, item := range checks {
		if item.raw == "" {
			continue
		}
		if d, err := time.ParseDuration(item.raw); err != nil || d <= 0 {
			return fmt.Errorf("jobs.json work_assignment.%s must be a positive duration: %q", item.name, item.raw)
		}
	}
	return nil
}

func (c jobsConfig) coordinatorAbsentAfter() (time.Duration, error) {
	if c.CoordinatorAbsentAfter == "" {
		return board.DefaultCoordinatorAbsentAfter, nil
	}
	d, err := time.ParseDuration(c.CoordinatorAbsentAfter)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("jobs.json coordinator_absent_after must be a positive duration: %q", c.CoordinatorAbsentAfter)
	}
	return d, nil
}

const defaultReviewQuorum = 2

// requireEvidence 는 require_evidence 설정값이다. 비어 있으면 true 다.
func (c jobsConfig) requireEvidence() bool {
	return c.RequireEvidence == nil || *c.RequireEvidence
}

// reviewQuorum 은 리뷰 위임·완료 판정의 최소 작업자 수다. 비어 있으면 2 다(#97).
func (c jobsConfig) reviewQuorum() int {
	if c.ReviewQuorum == nil {
		return defaultReviewQuorum
	}
	return *c.ReviewQuorum
}

// reviewCandidates 는 리뷰 기본 그룹에 투입할 후보 에이전트 순서다(#97).
func (c jobsConfig) reviewCandidates() []string {
	if len(c.ReviewAgents) > 0 {
		return c.ReviewAgents
	}
	return c.DefaultFallback
}

// parallelSplitMode 는 독립 작업 분해 검사 모드다. 비어 있으면 warn 이다(#97).
func (c jobsConfig) parallelSplitMode() string {
	if c.ParallelSplit == "" {
		return contractWarn
	}
	return c.ParallelSplit
}

func (c jobsConfig) idleTTL() (time.Duration, error) {
	if c.SessionIdleTTL == "" {
		return 30 * time.Minute, nil
	}
	ttl, err := time.ParseDuration(c.SessionIdleTTL)
	if err != nil || ttl < 0 {
		return 0, fmt.Errorf("jobs.json session_idle_ttl must be a nonnegative duration: %q", c.SessionIdleTTL)
	}
	return ttl, nil
}

func jobsConfigPath() (string, error) {
	if p := os.Getenv("A2A_JOBS_FILE"); p != "" {
		return p, nil
	}
	return datadir.File("jobs.json")
}

// loadJobsConfig 는 jobs.json 을 읽는다. 파일이 없으면 빈 설정이다. 형식이 틀리면 오류다.
func loadJobsConfig() (jobsConfig, error) {
	path, err := jobsConfigPath()
	if err != nil {
		return jobsConfig{}, err
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return jobsConfig{}, nil
	}
	if err != nil {
		return jobsConfig{}, fmt.Errorf("jobs.json 읽기 실패: %w", err)
	}
	var cfg jobsConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return jobsConfig{}, fmt.Errorf("jobs.json 형식 오류(%s): %w", path, err)
	}
	if cfg.Judge != "" && cfg.Judge != judgeAuto && cfg.Judge != judgeOff {
		return jobsConfig{}, fmt.Errorf("jobs.json judge 는 %s 또는 %s 이어야 합니다: %q", judgeAuto, judgeOff, cfg.Judge)
	}
	if cfg.StallTimeout != "" {
		idle, err := time.ParseDuration(cfg.StallTimeout)
		if err != nil || idle <= 0 {
			return jobsConfig{}, fmt.Errorf("jobs.json stall_timeout must be a positive duration: %q", cfg.StallTimeout)
		}
	}
	if _, err := cfg.idleTTL(); err != nil {
		return jobsConfig{}, err
	}
	if _, err := cfg.coordinatorAbsentAfter(); err != nil {
		return jobsConfig{}, err
	}
	switch cfg.PromptContract {
	case "", contractEnforce, contractWarn, contractOff:
	default:
		return jobsConfig{}, fmt.Errorf("jobs.json prompt_contract 는 %s·%s·%s 중 하나여야 합니다: %q", contractEnforce, contractWarn, contractOff, cfg.PromptContract)
	}
	if cfg.ReviewQuorum != nil && (*cfg.ReviewQuorum < 1 || *cfg.ReviewQuorum > 16) {
		return jobsConfig{}, fmt.Errorf("jobs.json review_quorum 은 1~16 이어야 합니다: %d", *cfg.ReviewQuorum)
	}
	switch cfg.ParallelSplit {
	case "", contractWarn, contractEnforce, contractOff:
	default:
		return jobsConfig{}, fmt.Errorf("jobs.json parallel_split 은 %s·%s·%s 중 하나여야 합니다: %q", contractWarn, contractEnforce, contractOff, cfg.ParallelSplit)
	}
	if err := board.SetMessageContract(cfg.MessageContract); err != nil {
		return jobsConfig{}, fmt.Errorf("jobs.json %w", err)
	}
	if err := validateHandoffThresholds(cfg.HandoffThresholds); err != nil {
		return jobsConfig{}, err
	}
	if err := validateWorkAssignment(cfg.WorkAssignment); err != nil {
		return jobsConfig{}, err
	}
	if len(cfg.NotifyRaw) > 0 && string(cfg.NotifyRaw) != "null" {
		var nc notify.Config
		if err := json.Unmarshal(cfg.NotifyRaw, &nc); err != nil {
			log.Printf("dok3orchestrator jobs.json notify config ignored (%s): %v", path, err)
			cfg.Notify = &notify.Config{Enabled: false}
		} else if err := nc.Validate(); err != nil {
			log.Printf("dok3orchestrator jobs.json notify config ignored (%s): %v", path, err)
			cfg.Notify = &notify.Config{Enabled: false}
		} else {
			cfg.Notify = &nc
		}
	}
	return cfg, nil
}

// fallbackFor 는 위임 인자와 설정으로 대체 에이전트 목록을 정한다. explicit 이 false 면
// 기본 체인에서 온 목록이라, 실행할 수 없는 에이전트는 오류 대신 조용히 뺀다.
func (d *Dispatcher) fallbackFor(agentID string, args map[string]any, cfg jobsConfig) (list []string, explicit bool, err error) {
	if v, ok := args["fallback"]; ok && v != nil {
		if s, isStr := v.(string); isStr && (s == "none" || s == "off") {
			return nil, true, nil // 명시적으로 끈다
		}
		list, err = stringList(v)
		if len(list) == 1 && (list[0] == "none" || list[0] == "off") {
			return nil, true, nil // 배열 스키마로 ["none"] 을 준 경우도 끈다
		}
		return list, true, err
	}
	for _, id := range cfg.DefaultFallback {
		if id == agentID || slices.Contains(list, id) {
			continue
		}
		if _, _, berr := d.backendFor(id, emptyJob); berr == nil {
			list = append(list, id)
		}
	}
	return list, false, nil
}

// emptyJob 은 실행 가능 여부만 볼 때 backendFor 에 넘기는 빈 명세다
var emptyJob = board.TaskJob{}

// 완료 판정 모드(#83)
const (
	judgeAuto = "auto"
	judgeOff  = "off"
)
