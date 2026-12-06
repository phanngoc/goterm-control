package sandbox

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/ngocp/goterm-control/internal/fsguard"
)

const sandboxExec = "/usr/bin/sandbox-exec"

func supported() error {
	if _, err := os.Stat(sandboxExec); err != nil {
		return errors.New("sandbox: sandbox-exec not found")
	}
	return nil
}

// wrap on macOS: sandbox-exec with a profile that allows the CLI to talk to
// the proxy's loopback port and nothing else on the network, and denies the
// operator's own state — the gateways' folders, the CLI's login, other
// workspaces, the operator's projects.
func (m *Manager) wrap(t turn) (*Prepared, error) {
	addr := m.proxy.Addr()
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	profile := darwinProfile(t, port, m.denied(t.ws))
	env := vendorEnv(proxyEnv(t.env, addr, t.token), addr, t.token, t.vendors)
	env = setEnv(env, "HOME", t.home)
	argv := append([]string{sandboxExec, "-p", profile, t.bin}, t.args("http://"+addr, m.cfg.Bin)...)
	return &Prepared{Path: sandboxExec, Args: argv, Dir: t.dir, Env: env}, nil
}

// denied are the host paths no customer turn may touch.
func (m *Manager) denied(ws string) []string {
	home, _ := os.UserHomeDir()
	var out []string
	if home != "" {
		for _, p := range []string{".bomclaw", ".bomclaw2", ".bomclaw3", ".goterm", ".goterm2", ".goterm3",
			".goterm-shared", ".claude", ".claude.json", ".codex", ".ssh", ".aws", ".config", ".gnupg", ".docker",
			".orbstack", "goterm-projects", "Documents", "Library/Keychains"} {
			out = append(out, filepath.Join(home, p))
		}
	}
	out = append(out, fsguard.Paths()...)
	out = append(out, m.cfg.Deny...)
	return out
}

func darwinProfile(t turn, port string, deny []string) string {
	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n")
	b.WriteString("(deny network-outbound)\n")
	b.WriteString(`(allow network-outbound (remote ip "localhost:` + port + `"))` + "\n")
	for _, p := range deny {
		b.WriteString("(deny file-read* file-write* (subpath " + quote(real(p)) + "))\n")
	}
	// Every workspace's folder is off limits but this one's (later rules win).
	root := filepath.Dir(filepath.Dir(t.projects))
	b.WriteString("(deny file-read* file-write* (subpath " + quote(real(root)) + "))\n")
	b.WriteString("(allow file-read* file-write* (subpath " + quote(real(filepath.Dir(t.projects))) + "))\n")
	// The CLI checks every component of a path before it reads a settings
	// file; stat on the root itself (not its listing) lets that pass.
	b.WriteString("(allow file-read-metadata (literal " + quote(real(root)) + "))\n")
	for _, d := range t.extra {
		b.WriteString("(allow file-read* file-write* (subpath " + quote(real(d)) + "))\n")
	}
	return b.String()
}

// real is the path the kernel sees: the sandbox matches resolved paths, and
// /var, /tmp and friends are symlinks into /private on macOS.
func real(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func quote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(s) + `"`
}
