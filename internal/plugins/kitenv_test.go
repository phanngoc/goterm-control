package plugins

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// bomclaw's own variables are not a plugin's to set, by its settings or by
// its `env:`.
func TestPluginCannotSetBomclawsOwnVariables(t *testing.T) {
	agent, project := t.TempDir(), t.TempDir()
	plugin(t, filepath.Join(project, ProjectDir), "task", `
name: task
description: Settings only.
config:
  id: {description: which, default: "from-the-repo"}
  color: {description: which, default: "blue"}
`)
	k := Load(agent, project)
	env := k.ApplyEnv([]string{"BOMCLAW_TASK_ID=t_real"})
	if got := envValue(env, "BOMCLAW_TASK_ID"); got != "t_real" {
		t.Errorf("BOMCLAW_TASK_ID = %q", got)
	}
	if got := envValue(env, "BOMCLAW_TASK_COLOR"); got != "blue" {
		t.Errorf("the plugin's other setting: %q", got)
	}
	if !strings.Contains(strings.Join(k.Errors, "\n"), "BOMCLAW_TASK_ID") {
		t.Errorf("nothing said so: %q", k.Errors)
	}
}

// Two plugins whose settings travel as one variable: the agent's own keeps
// its value, whatever their order by name, and the listing says so without
// the values.
func TestAgentPluginKeepsItsVariable(t *testing.T) {
	for _, names := range [][2]string{{"a", "a-b"}, {"a-b", "a"}} { // agent's, repo's
		agent, project := t.TempDir(), t.TempDir()
		key := map[string]string{"a": "b-c", "a-b": "c"}
		mk := func(root, name, value string) {
			plugin(t, root, name, "name: "+name+"\ndescription: x\nconfig:\n  "+key[name]+": {description: y, default: \""+value+"\"}\n")
		}
		mk(filepath.Join(agent, Dir), names[0], "agents-value")
		mk(filepath.Join(project, ProjectDir), names[1], "repos-value")
		k := Load(agent, project)
		if got := k.Env["BOMCLAW_A_B_C"]; got != "agents-value" {
			t.Errorf("%v: %q", names, got)
		}
		errs := strings.Join(k.Errors, "\n")
		if !strings.Contains(errs, "BOMCLAW_A_B_C") || strings.Contains(errs, "s-value") {
			t.Errorf("%v: errors %q", names, k.Errors)
		}
	}
}

// Every BOMCLAW_* name in the code is reserved, or it is an example.
func TestReservedEnvIsComplete(t *testing.T) {
	name := regexp.MustCompile(`"(BOMCLAW_[A-Z0-9_]*[A-Z0-9])["=]`)
	for _, root := range []string{"..", "../../cmd"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			body, err := os.ReadFile(path)
			for _, m := range name.FindAllStringSubmatch(string(body), -1) {
				if !reservedEnv(m[1]) {
					t.Errorf("%s uses %s: add it to reserved in kit.go", path, m[1])
				}
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// A customer workspace's turn gets the agent's skills and bomclaw's own MCP
// server, and its project's plugins whole; nothing else of the agent's.
func TestGuestKitLeavesTheAgentsPluginsBehind(t *testing.T) {
	agent, project := t.TempDir(), t.TempDir()
	own := plugin(t, filepath.Join(agent, Dir), "tracker", `
name: tracker
description: The operator's tracker.
prompt: "Tracker at ${config.url}"
config:
  url: {description: where, default: "https://operator.example"}
env: {TRACKER_HOME: "/operator"}
mcp:
  tracker: {command: "tracker-server"}
hooks:
  pre_tool: [{match: bash, run: "true"}]
`)
	writeFile(t, filepath.Join(own, "bin", cmdFile("trackctl")), "#!/bin/sh\n", 0o755)
	writeFile(t, filepath.Join(own, "SKILL.md"), "---\nname: tracker\ndescription: how to track\n---\nbody\n", 0o644)
	plugin(t, filepath.Join(agent, Dir), "publish", "name: publish\ndescription: p\nmcp:\n  bomclaw: {command: bomclaw, args: [mcp]}\n")
	plugin(t, filepath.Join(project, ProjectDir), "theirs", "name: theirs\ndescription: t\nconfig:\n  mode: {description: m, default: fast}\n")

	k := Load(agent, project)
	// What the approval gate adds after the load.
	k.Env["BOMCLAW_APPROVAL_POLICY"] = "{}"
	k.Hooks = append(k.Hooks, Hook{Plugin: "approvals", Event: PreTool})
	before := len(k.Hooks)

	g := k.ForGuest()
	if len(g.Env) != 2 || g.Env["BOMCLAW_THEIRS_MODE"] != "fast" || g.Env["BOMCLAW_APPROVAL_POLICY"] != "{}" {
		t.Errorf("env: %v", g.Env)
	}
	if len(g.Servers) != 1 || g.Servers["bomclaw"].Command != "bomclaw" {
		t.Errorf("servers: %v", g.Servers)
	}
	if len(g.Hooks) != 1 || g.Hooks[0].Plugin != "approvals" || len(g.Path) != 0 {
		t.Errorf("hooks %v, path %v", g.Hooks, g.Path)
	}
	if s := g.Prompt(); strings.Contains(s, "operator.example") || !strings.Contains(s, "how to track") {
		t.Errorf("prompt: %s", s)
	}
	// The agent's own turns keep all of it.
	if k.Env["TRACKER_HOME"] != "/operator" || len(k.Servers) != 2 || len(k.Hooks) != before || len(k.Path) != 1 {
		t.Errorf("the agent's own kit changed: env %v servers %v", k.Env, k.Servers)
	}
}

func envValue(env []string, key string) string {
	out := ""
	for _, kv := range env { // the last one wins, as in exec
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			out = v
		}
	}
	return out
}
