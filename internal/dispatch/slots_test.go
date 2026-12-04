package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
)

func TestDiscoverAgentsFreeSlotsUsesRegisteredCardsOnly(t *testing.T) {
	writeCards(t, `[
		{"id":"codex-deepseek","family":"codex","availability":"available","executor":{"type":"codex","command":["codex-local"]}},
		{"id":"pi","family":"pi","availability":"available","executor":{"type":"pi","command":["pi"]}}
	]`)
	poolPath := filepath.Join(t.TempDir(), "pool.json")
	const poolCfg = `{"max_total":6,"families":{"codex":{"min":0,"max":2},"codex-glm":{"min":0,"max":3},"pi":{"min":0,"max":1}}}`
	if err := os.WriteFile(poolPath, []byte(poolCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_POOL_FILE", poolPath)

	d := newTestDispatcher(t, nil)
	families := agents.Families(agents.Cards())
	if _, err := d.Board.StartDelegation("user", "codex-deepseek", "work", "", families); err != nil {
		t.Fatal(err)
	}

	raw, err := d.CallTool(context.Background(), "a2a_discover_agents", map[string]any{})
	if err != nil {
		t.Fatalf("a2a_discover_agents 실패: %v", err)
	}
	disc := raw.(agents.Discovery)
	if disc.FreeSlots == nil {
		t.Fatal("Discovery.FreeSlots 가 비어 있음")
	}
	if disc.FreeSlots.Running != 1 || disc.FreeSlots.FreeSlots == nil || *disc.FreeSlots.FreeSlots != 5 {
		t.Fatalf("전체 여유 슬롯 불일치: %+v", disc.FreeSlots)
	}
	byFam := map[string]agents.FamilySlots{}
	for _, f := range disc.FreeSlots.Families {
		byFam[f.Family] = f
	}
	if _, phantom := byFam["codex-glm"]; phantom {
		t.Fatalf("등록되지 않은 계열 codex-glm 이 free_slots 에 노출됨: %+v", disc.FreeSlots.Families)
	}
	codexSlots, ok := byFam["codex"]
	if !ok || codexSlots.Running != 1 || codexSlots.FreeSlots == nil || *codexSlots.FreeSlots != 1 ||
		!slices.Equal(codexSlots.Agents, []string{"codex", "codex-deepseek"}) {
		t.Fatalf("codex 계열 슬롯 불일치: %+v", codexSlots)
	}
	piSlots, ok := byFam["pi"]
	if !ok || piSlots.Running != 0 || piSlots.FreeSlots == nil || *piSlots.FreeSlots != 1 {
		t.Fatalf("pi 계열 슬롯 불일치: %+v", piSlots)
	}
}
