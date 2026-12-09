package sandbox

import (
	"fmt"
	"sync"
	"testing"
)

// Two workspaces never share a uid, however their ids hash; a workspace keeps
// its uid; concurrent gateways allocate from one file (byo-agents.md, L3).
func TestAllocUIDIsUniqueAndStable(t *testing.T) {
	root := t.TempDir()
	const base = 100000
	var mu sync.Mutex
	seen := map[int]string{}
	var wg sync.WaitGroup
	for i := 0; i < 300; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ws := fmt.Sprintf("w_%04d", i)
			uid, err := allocUID(root, ws, base)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if other, ok := seen[uid]; ok {
				t.Errorf("uid %d given to %s and %s", uid, other, ws)
			}
			seen[uid] = ws
		}(i)
	}
	wg.Wait()
	again, err := allocUID(root, "w_0007", base)
	if err != nil || seen[again] != "w_0007" {
		t.Fatalf("w_0007 got %d the second time (%v)", again, err)
	}
	for uid := range seen {
		if uid <= base || uid > base+uidSpan {
			t.Errorf("uid %d out of range", uid)
		}
	}
}
