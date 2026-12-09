package sandbox

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// uidMapFile records which uid each workspace runs as, under the workspaces'
// root. It is the gateway's (0600, outside every workspace's tree), and every
// gateway on the machine shares it: three agents serve one root.
const uidMapFile = ".bomclaw-uids.json"

// uidSpan is how many workspaces one machine can give a uid of their own.
const uidSpan = 50000

var uidMu sync.Mutex

// allocUID returns ws's uid, giving it the lowest free one above base the
// first time. A uid once given is never given to another workspace, even
// after the first is deleted: its files may still be on disk.
func allocUID(root, ws string, base int) (int, error) {
	uidMu.Lock()
	defer uidMu.Unlock()
	path := filepath.Join(root, uidMapFile)
	unlock, err := lockFile(path + ".lock")
	if err != nil {
		return 0, err
	}
	defer unlock()
	m := map[string]int{}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &m); err != nil {
			return 0, fmt.Errorf("sandbox: %s: %w", path, err)
		}
	} else if !os.IsNotExist(err) {
		return 0, err
	}
	if uid, ok := m[ws]; ok {
		return uid, nil
	}
	taken := make(map[int]bool, len(m))
	for _, u := range m {
		taken[u] = true
	}
	uid := 0
	for i := 1; i <= uidSpan; i++ {
		if !taken[base+i] {
			uid = base + i
			break
		}
	}
	if uid == 0 {
		return 0, fmt.Errorf("sandbox: every uid from %d to %d is taken", base+1, base+uidSpan)
	}
	m[ws] = uid
	b, _ := json.MarshalIndent(m, "", " ")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return 0, err
	}
	if err := os.Rename(tmp, path); err != nil {
		return 0, err
	}
	return uid, nil
}
