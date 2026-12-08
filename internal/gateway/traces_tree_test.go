package gateway

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

// A call's cost is the CLI's figure for it, and its requests' costs are that
// figure broken down. The tree shows each once: a turn costs what its calls
// cost, not its calls plus their requests.
func TestTreeCountsEachCostOnce(t *testing.T) {
	t0 := time.Now()
	ms := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Millisecond) }
	runs := []coord.Run{
		{ID: "root", RunType: coord.RunTypeChain, StartedAt: ms(0), EndedAt: ms(100), Status: coord.StatusSuccess},
		{ID: "llm", ParentRunID: "root", RunType: coord.RunTypeLLM, CostUSD: 0.30, StartedAt: ms(5), EndedAt: ms(90), Status: coord.StatusSuccess},
		{ID: "g1", ParentRunID: "llm", RunType: coord.RunTypeGeneration, CostUSD: 0.10, StartedAt: ms(5), EndedAt: ms(30),
			FirstTokenAt: ms(25), Status: coord.StatusSuccess, UsageJSON: `{"input":1,"output":2}`},
		{ID: "t1", ParentRunID: "g1", RunType: coord.RunTypeTool, StartedAt: ms(28), EndedAt: ms(140), Status: coord.StatusError},
		{ID: "g2", ParentRunID: "llm", RunType: coord.RunTypeGeneration, CostUSD: 0.19, StartedAt: ms(40), EndedAt: ms(90), Status: coord.StatusSuccess},
		// A second call still running: no CLI figure yet, so its requests so far.
		{ID: "llm2", ParentRunID: "root", RunType: coord.RunTypeLLM, StartedAt: ms(91), Status: coord.StatusPending},
		{ID: "g3", ParentRunID: "llm2", RunType: coord.RunTypeGeneration, CostUSD: 0.05, StartedAt: ms(91), EndedAt: ms(95), Status: coord.StatusSuccess},
	}
	nodes := buildTree(runs, ms(200))
	by := map[string]runNode{}
	for _, n := range nodes {
		by[n.ID] = n
	}
	near := func(a, b float64) bool { return a-b < 1e-9 && b-a < 1e-9 }
	if !near(by["llm"].SubtreeCostUSD, 0.30) {
		t.Errorf("llm subtree = %v, want its own 0.30", by["llm"].SubtreeCostUSD)
	}
	if !near(by["llm2"].SubtreeCostUSD, 0.05) {
		t.Errorf("running llm subtree = %v, want its requests' 0.05", by["llm2"].SubtreeCostUSD)
	}
	if !near(by["root"].SubtreeCostUSD, 0.35) {
		t.Errorf("root subtree = %v, want 0.35", by["root"].SubtreeCostUSD)
	}
	if by["root"].SubtreeErrors != 1 || by["llm"].ChildCount != 2 {
		t.Errorf("errors %d children %d", by["root"].SubtreeErrors, by["llm"].ChildCount)
	}
	// A tool outliving its request stretches the wall time up the tree.
	if by["g1"].SubtreeWallMS != 135 || by["root"].SubtreeWallMS != 200 {
		t.Errorf("wall g1 %d root %d, want 135 and 200 (the pending call runs to now)", by["g1"].SubtreeWallMS, by["root"].SubtreeWallMS)
	}
	if by["g1"].TTFTMS != 20 {
		t.Errorf("ttft = %d, want 20", by["g1"].TTFTMS)
	}

	b, err := json.Marshal(by["g1"])
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	json.Unmarshal(b, &m)
	if _, ok := m["tags"].([]any); !ok {
		t.Errorf("tags is not a list on the wire: %s", b)
	}
	if m["usage"] == nil || m["id"] != "g1" {
		t.Errorf("node json missing fields: %s", b)
	}
}
