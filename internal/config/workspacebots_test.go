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
		{"enabled: true\n", []string{"bomclaw"}},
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
