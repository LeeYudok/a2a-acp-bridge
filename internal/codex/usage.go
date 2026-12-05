package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Usage holds observable context window and account rate-limit metrics parsed from Codex token_count events.
// Nil pointer fields indicate the metric was not observed (unknown).
type Usage struct {
	ContextUsedTokens   int64    `json:"context_used_tokens,omitempty"`
	ContextWindowTokens int64    `json:"context_window_tokens,omitempty"`
	ContextUsedPercent  *float64 `json:"context_used_percent,omitempty"`
	AccountUsedPercent  *float64 `json:"account_used_percent,omitempty"`
	AccountResetsAt     float64  `json:"account_resets_at,omitempty"`
	Source              string   `json:"source,omitempty"`
}

type tokenCountPayload struct {
	Type       string            `json:"type"`
	Info       *tokenCountInfo   `json:"info"`
	RateLimits *rateLimitsRecord `json:"rate_limits"`
}

type tokenCountInfo struct {
	LastTokenUsage     *tokenUsageCounts `json:"last_token_usage"`
	TotalTokenUsage    *tokenUsageCounts `json:"total_token_usage"`
	ModelContextWindow int64             `json:"model_context_window"`
}

type tokenUsageCounts struct {
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	TotalTokens  int64 `json:"total_tokens"`
}

type rateLimitsRecord struct {
	Primary     *rateLimitWindow `json:"primary"`
	Secondary   *rateLimitWindow `json:"secondary"`
	UsedPercent *float64         `json:"used_percent"`
	ResetsAt    json.RawMessage  `json:"resets_at"`
}

type rateLimitWindow struct {
	UsedPercent *float64        `json:"used_percent"`
	ResetsAt    json.RawMessage `json:"resets_at"`
}

// ParseUsageLine extracts a Usage snapshot from a single Codex JSONL line if it carries token_count metrics.
func ParseUsageLine(line []byte) (*Usage, bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	var env struct {
		Type               string            `json:"type"`
		Payload            json.RawMessage   `json:"payload"`
		Info               *tokenCountInfo   `json:"info"`
		RateLimits         *rateLimitsRecord `json:"rate_limits"`
		Usage              *tokenUsageCounts `json:"usage"`
		ModelContextWindow int64             `json:"model_context_window"`
	}
	if json.Unmarshal(trimmed, &env) != nil {
		return nil, false
	}
	switch env.Type {
	case "event_msg":
		var payload tokenCountPayload
		if json.Unmarshal(env.Payload, &payload) != nil || payload.Type != "token_count" {
			return nil, false
		}
		return buildUsage(payload.Info, payload.RateLimits)
	case "token_count":
		return buildUsage(env.Info, env.RateLimits)
	case "turn.completed":
		var info *tokenCountInfo
		if env.ModelContextWindow > 0 && env.Usage != nil {
			info = &tokenCountInfo{LastTokenUsage: env.Usage, ModelContextWindow: env.ModelContextWindow}
		}
		return buildUsage(info, env.RateLimits)
	default:
		return nil, false
	}
}

func buildUsage(info *tokenCountInfo, limits *rateLimitsRecord) (*Usage, bool) {
	u := &Usage{Source: "codex:token_count"}
	found := false
	if info != nil && info.ModelContextWindow > 0 {
		used := recentTokens(info)
		if used > 0 {
			pct := clampPercent(float64(used) * 100.0 / float64(info.ModelContextWindow))
			u.ContextUsedTokens = used
			u.ContextWindowTokens = info.ModelContextWindow
			u.ContextUsedPercent = &pct
			found = true
		}
	}
	if pct, resetsAt, ok := extractAccountLimit(limits); ok {
		u.AccountUsedPercent = &pct
		u.AccountResetsAt = resetsAt
		found = true
	}
	if !found {
		return nil, false
	}
	return u, true
}

func recentTokens(info *tokenCountInfo) int64 {
	if u := tokenTotal(info.LastTokenUsage); u > 0 {
		return u
	}
	return tokenTotal(info.TotalTokenUsage)
}

func tokenTotal(c *tokenUsageCounts) int64 {
	if c == nil {
		return 0
	}
	if c.TotalTokens > 0 {
		return c.TotalTokens
	}
	if sum := c.InputTokens + c.OutputTokens; sum > 0 {
		return sum
	}
	return 0
}

func extractAccountLimit(limits *rateLimitsRecord) (float64, float64, bool) {
	if limits == nil {
		return 0, 0, false
	}
	windows := []*rateLimitWindow{limits.Primary, limits.Secondary}
	if limits.UsedPercent != nil {
		windows = append(windows, &rateLimitWindow{UsedPercent: limits.UsedPercent, ResetsAt: limits.ResetsAt})
	}
	var bestPct, bestReset float64
	found := false
	for _, w := range windows {
		if w == nil || w.UsedPercent == nil || math.IsNaN(*w.UsedPercent) || math.IsInf(*w.UsedPercent, 0) {
			continue
		}
		pct := clampPercent(*w.UsedPercent)
		reset := parseResetsAt(w.ResetsAt)
		if !found || pct > bestPct || (pct == bestPct && reset > 0 && (bestReset == 0 || reset < bestReset)) {
			bestPct, bestReset, found = pct, reset, true
		}
	}
	return bestPct, bestReset, found
}

func parseResetsAt(raw json.RawMessage) float64 {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if json.Unmarshal(raw, &str) != nil {
			return 0
		}
		if t, err := time.Parse(time.RFC3339, strings.TrimSpace(str)); err == nil {
			return float64(t.UnixNano()) / 1e9
		}
		if v, err := strconv.ParseFloat(strings.TrimSpace(str), 64); err == nil && v > 0 {
			return v
		}
		return 0
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0
	}
	return v
}

func clampPercent(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func mergeUsage(dst, src *Usage) *Usage {
	if src == nil {
		return dst
	}
	if dst == nil {
		cp := *src
		return &cp
	}
	out := *dst
	if src.ContextUsedPercent != nil {
		pct := *src.ContextUsedPercent
		out.ContextUsedPercent = &pct
		out.ContextUsedTokens = src.ContextUsedTokens
		out.ContextWindowTokens = src.ContextWindowTokens
	}
	if src.AccountUsedPercent != nil {
		pct := *src.AccountUsedPercent
		out.AccountUsedPercent = &pct
		out.AccountResetsAt = src.AccountResetsAt
	}
	if out.Source == "" {
		out.Source = src.Source
	}
	return &out
}

func effectiveCodexHome() string {
	if h := os.Getenv("A2A_CODEX_HOME"); h != "" {
		return h
	}
	if h := os.Getenv("CODEX_HOME"); h != "" {
		return h
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".codex")
	}
	return ""
}

// ReadSessionUsage scans Codex session JSONL logs for threadID and returns the latest token_count usage.
func ReadSessionUsage(threadID string) *Usage {
	if strings.TrimSpace(threadID) == "" {
		return nil
	}
	home := effectiveCodexHome()
	if home == "" {
		return nil
	}
	sessionsDir := filepath.Join(home, "sessions")
	path := findSessionLog(sessionsDir, threadID)
	if path == "" {
		return nil
	}
	return parseUsageFile(path)
}

func findSessionLog(dir, threadID string) string {
	var best string
	var bestMod time.Time
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".jsonl") || !strings.Contains(name, threadID) {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil && (best == "" || info.ModTime().After(bestMod)) {
			best, bestMod = path, info.ModTime()
		}
		return nil
	})
	return best
}

func parseUsageFile(path string) *Usage {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), maxJSONLLine)
	var latest *Usage
	for sc.Scan() {
		if u, ok := ParseUsageLine(sc.Bytes()); ok {
			latest = mergeUsage(latest, u)
		}
	}
	return latest
}
