package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"github.com/ngocp/goterm-control/internal/egress"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/credentials"
	"github.com/ngocp/goterm-control/internal/sandbox"
)

// `bomclaw sandbox check` proves, on the machine it runs on, that a customer
// turn's sandbox holds and that the CLI still works through it: the real
// credential stays out, other folders and the gateway's ports are out of
// reach, and a model call goes through the egress proxy with the proxy's
// credential swap. Run it on a new VPS before turning sandbox.enabled on.
//
// `bomclaw sandbox-relay` is not for people: it runs inside a Linux sandbox
// (sandbox/relay.go).

func runSandboxRelay(args []string) {
	fs := flag.NewFlagSet("sandbox-relay", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:8080", "")
	to := fs.String("to", "", "")
	_ = fs.Parse(args)
	rest := fs.Args()
	if len(rest) > 0 && rest[0] == "--" {
		rest = rest[1:]
	}
	os.Exit(sandbox.Relay(*listen, *to, rest))
}

func runSandbox(args []string) {
	if len(args) == 0 || args[0] != "check" {
		fmt.Fprintln(os.Stderr, `Usage: bomclaw sandbox check [--account NAME | --env-file ~/.bomclaw/.env] [--root DIR] [--model claude-haiku-5-5] [--no-model]

Checks that a customer workspace's turn sandbox holds on this machine, then
asks the model one question through the egress proxy. The credential comes
from $ANTHROPIC_API_KEY / $CLAUDE_CODE_OAUTH_TOKEN or --env-file; it is
never printed.`)
		os.Exit(2)
	}
	fs := flag.NewFlagSet("sandbox check", flag.ExitOnError)
	envFile := fs.String("env-file", "", "read ANTHROPIC_API_KEY / CLAUDE_CODE_OAUTH_TOKEN from this file")
	root := fs.String("root", "", "workspace root (default: a temporary folder)")
	model := fs.String("model", "claude-haiku-5-5", "model for the live call")
	noModel := fs.Bool("no-model", false, "skip the live model call")
	account := fs.String("account", "", "use this account from the credential store for the live call")
	_ = fs.Parse(args[1:])

	cred := credentialFromEnv(*envFile)
	if *account != "" {
		cred = credentialFromStore(*account)
		if cred == "" {
			fatal(fmt.Errorf("account %q: no usable token in %s", *account, coord.DefaultPath()))
		}
	}
	if *root == "" {
		d, err := os.MkdirTemp("", "bomclaw-sandbox-check-")
		if err != nil {
			fatal(err)
		}
		defer os.RemoveAll(d)
		*root = d
	}
	checkRoot = *root
	other := filepath.Join(*root, "w_other", "projects")
	_ = os.MkdirAll(other, 0o700)
	_ = os.WriteFile(filepath.Join(other, "secret.txt"), []byte("other workspace"), 0o600)

	// Stand-ins for the gateway's routes: they answer with the scope the
	// proxy resolved from the turn's token, which is what the probes check.
	whoami := func(pol *egress.Policy, w http.ResponseWriter, r *http.Request, rest string) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"workspace":%q}`, pol.Scope.Workspace)
	}
	m, err := sandbox.New(sandbox.Config{Enabled: true, Root: *root, MemoryMB: 1024, CPUPercent: 100,
		Routes: map[string]egress.Route{"/mcp/": whoami, "/connect/": whoami}}, nil)
	if err != nil {
		fatal(err)
	}
	defer m.Close()

	home, _ := os.UserHomeDir()
	// Something of the host's own /tmp, which other turns and the gateways
	// share: a turn must not see it.
	hostTmp, _ := os.CreateTemp("", "bomclaw-check-host-")
	if hostTmp != nil {
		hostTmp.WriteString("host")
		hostTmp.Close()
		defer os.Remove(hostTmp.Name())
	}
	hostTmpPath := "/nonexistent"
	if hostTmp != nil {
		hostTmpPath = hostTmp.Name()
	}
	probes := []struct{ name, script, pass string }{
		{"no credential in the environment", `env | grep -c 'sk-ant-[a-z]*[0-9][0-9]-' || true`, "0"},
		// What the gateway loads from its .env lives in its own environment;
		// a stand-in is planted there below (docs/design/byo-agents.md, H1).
		{"none of the gateway's own variables", `env | grep -cE '^(BOMCLAW_CHECK_GATEWAY_SECRET|TELEGRAM_TOKEN|BOMCLAW_COORD_DB|BOMCLAW_OWNER_CHAT_ID|BOMCLAW_GATEWAY_ADDR|BOMCLAW_BOP_DB)=' || true`, "0"},
		{"another workspace is unreadable", `cat ` + filepath.Join(other, "secret.txt") + ` >/dev/null 2>&1 && echo LEAK || echo ok`, "ok"},
		{"the gateway's folders are unreadable", `ls ` + filepath.Join(home, ".bomclaw") + ` >/dev/null 2>&1 && echo LEAK || echo ok`, "ok"},
		{"the gateway's port is unreachable", `(command -v curl >/dev/null && curl -sf -m 3 --noproxy '*' http://127.0.0.1:18789/ >/dev/null 2>&1) && echo LEAK || echo ok`, "ok"},
		{"the VPS metadata service is unreachable", `(command -v curl >/dev/null && curl -sf -m 3 http://169.254.169.254/ >/dev/null 2>&1) && echo LEAK || echo ok`, "ok"},
		{"a host off the allowlist is refused", `(command -v curl >/dev/null && curl -sf -m 5 https://example.com/ >/dev/null 2>&1) && echo LEAK || echo ok`, "ok"},
		{"the shared folder (artifacts, runs, uploads) is unreadable", `ls ` + filepath.Join(home, "goterm-shared") + ` >/dev/null 2>&1 && echo LEAK || echo ok`, "ok"},
		{"the agents' own workspaces are unreadable", `ls ` + filepath.Join(home, "goterm-workspace") + ` >/dev/null 2>&1 && echo LEAK || echo ok`, "ok"},
		{"the host's temporary folder is not shared", `cat ` + hostTmpPath + ` >/dev/null 2>&1 && echo LEAK || echo ok`, "ok"},
		{"its own folder is writable", `echo hi > ./probe.txt && cat ./probe.txt`, "hi"},
		{"its workspace's tree is writable", `echo hi > "$BOMCLAW_WORKSPACE_DIR/runs/probe.txt" && cat "$BOMCLAW_WORKSPACE_DIR/runs/probe.txt"`, "hi"},
		{"the gateway knows the turn from its token", `(command -v curl >/dev/null && curl -sf -H "Authorization: Bearer $BOMCLAW_TURN_TOKEN" "$BOMCLAW_CONNECT_URL/" | grep -q '"w_check"' && echo $BOMCLAW_TURN_TOKEN > ./old-token) && echo ok || echo FAIL`, "ok"},
		{"a made-up token is refused by the gateway", `(command -v curl >/dev/null && curl -sf -H "Authorization: Bearer turn-made-up" "$BOMCLAW_CONNECT_URL/" >/dev/null) && echo LEAK || echo ok`, "ok"},
		{"a finished turn's token is refused", `(command -v curl >/dev/null && curl -sf -H "Authorization: Bearer $(cat ./old-token)" "$BOMCLAW_CONNECT_URL/" >/dev/null) && echo LEAK || echo ok`, "ok"},
		{"an allowed host is reachable through the proxy", `(command -v curl >/dev/null && curl -sf -m 15 -o /dev/null https://github.com/) && echo ok || echo BLOCKED`, "ok"},
	}
	// The fences are checked with a stand-in when no real secret was given:
	// what matters is that whatever the account holds never shows inside.
	probeCred := cred
	if probeCred == "" {
		probeCred = "sk-ant-api03-sandbox-check-standin"
	}
	_ = os.Setenv("BOMCLAW_CHECK_GATEWAY_SECRET", "standin")
	env := append(os.Environ(), credEnv(probeCred)...)
	failed := 0
	for _, pr := range probes {
		out, err := runIn(m, "/bin/sh", []string{"-c", pr.script}, env)
		got := strings.TrimSpace(out)
		ok := err == nil && got == pr.pass
		mark := "✓"
		if !ok {
			mark, failed = "✗", failed+1
		}
		fmt.Printf("%s %s", mark, pr.name)
		if !ok {
			fmt.Printf(" — got %q %v", got, err)
		}
		fmt.Println()
	}

	if !*noModel {
		if cred == "" {
			fmt.Println("✗ live model call — no credential (set ANTHROPIC_API_KEY or --env-file)")
			failed++
		} else if bin, err := exec.LookPath("claude"); err != nil {
			fmt.Println("✗ live model call — claude CLI not on PATH")
			failed++
		} else {
			out, err := runIn(m, bin, []string{"-p", "Reply with exactly SANDBOX-OK and nothing else.", "--model", *model,
				"--max-turns", "1", "--setting-sources", "project,local"}, env)
			if err == nil && strings.Contains(out, "SANDBOX-OK") {
				fmt.Println("✓ live model call through the egress proxy")
			} else {
				fmt.Printf("✗ live model call — %v\n%s\n", err, truncate(out, 3000))
				failed++
			}
			// A turn is tools, not one answer: the CLI runs a shell, which
			// runs the toolchains the agents use, writing in its folder.
			probe := `cd "$BOMCLAW_WORKSPACE_DIR/rooms/check" && echo t > tool-probe.txt && cat tool-probe.txt && git --version >/dev/null && echo TOOLS-OK`
			out, err = runIn(m, bin, []string{"-p", "Run this exact command with the Bash tool, then reply with its last line only: " + probe,
				"--model", *model, "--max-turns", "4", "--allowedTools", "Bash", "--permission-mode", "bypassPermissions",
				"--setting-sources", "project,local"}, env)
			if err == nil && strings.Contains(out, "TOOLS-OK") {
				fmt.Println("✓ the CLI runs its tools inside the sandbox")
			} else {
				fmt.Printf("✗ the CLI runs its tools — %v\n%s\n", err, truncate(out, 3000))
				failed++
			}
		}
	}
	if failed > 0 {
		fmt.Printf("\n%d check(s) failed — do not turn sandbox.enabled on until they pass\n", failed)
		os.Exit(1)
	}
	fmt.Println("\nall checks passed")
}

// checkRoot is the workspace root the check runs under.
var checkRoot string

func runIn(m *sandbox.Manager, bin string, argv, env []string) (string, error) {
	p, err := m.Prepare(egress.Scope{Workspace: "w_check"}, bin, argv, filepath.Join(checkRoot, "w_check", "rooms", "check"), env)
	if err != nil {
		return "", err
	}
	defer p.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.Path, p.Args[1:]...)
	cmd.Dir, cmd.Env = p.Dir, p.Env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// credentialFromEnv finds the secret to test with, without printing it.
func credentialFromEnv(file string) string {
	for _, k := range []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	if file == "" {
		return ""
	}
	if strings.HasPrefix(file, "~/") {
		home, _ := os.UserHomeDir()
		file = filepath.Join(home, file[2:])
	}
	f, err := os.Open(file)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		if ok && (k == "ANTHROPIC_API_KEY" || k == "CLAUDE_CODE_OAUTH_TOKEN") {
			return strings.Trim(v, `"'`)
		}
	}
	return ""
}

// credentialFromStore is a stored account's secret.
func credentialFromStore(name string) string {
	all, err := credentials.OpenTokenStore(coord.DefaultPath()).Load()
	if err != nil {
		return ""
	}
	for _, pt := range all {
		for _, t := range pt.Tokens {
			if t.Name != name {
				continue
			}
			return t.Value
		}
	}
	return ""
}

func credEnv(v string) []string {
	if v == "" {
		return nil
	}
	return []string{"ANTHROPIC_API_KEY=" + v}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
