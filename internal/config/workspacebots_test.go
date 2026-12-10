package config

import (
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestWorkspaceBotList(t *testing.T) {
	for _, c := range []struct {
		yaml string
		want []string
	}{
		// Unset: none. A new workspace has its own agent (coord v36); the
		// machine's stay in the operator's workspace.
		{"enabled: true\n", nil},
		{"workspace_bots: [bomclaw2, bomclaw3]\n", []string{"bomclaw2", "bomclaw3"}},
		{"workspace_bots: []\n", []string{}},
	} {
		var a AuthConfig
		if err := yaml.Unmarshal([]byte(c.yaml), &a); err != nil {
			t.Fatal(err)
		}
		if got := a.WorkspaceBotList(); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: %v, want %v", c.yaml, got, c.want)
		}
	}
}
