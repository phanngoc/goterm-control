package sandbox

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// innerProxy is where the relay listens inside the sandbox's own network
// namespace, which has nothing else in it.
const innerProxy = "127.0.0.1:8080"

const innerBomclaw = "/opt/bomclaw/sandbox/bomclaw"

func supported() error {
	if _, err := exec.LookPath("bwrap"); err != nil {
		return errors.New("sandbox: bubblewrap (bwrap) is not installed — see deploy/linux/install.sh")
	}
	return nil
}

// wrap on Linux: [systemd-run --scope (cgroup, uid)] bwrap (namespaces) →
// bomclaw sandbox-relay (loopback → the turn's proxy socket) → the CLI.
func (m *Manager) wrap(t turn) (*Prepared, error) {
	sockDir, err := os.MkdirTemp("", "bomclaw-turn-")
	if err != nil {
		return nil, err
	}
	cleanup := func() { _ = os.RemoveAll(sockDir) }
	if err := os.Chmod(sockDir, 0o711); err != nil {
		cleanup()
		return nil, err
	}
	sock := filepath.Join(sockDir, "proxy.sock")
	if err := m.proxy.ServeUnix(t.token, sock); err != nil {
		cleanup()
		return nil, err
	}
	bin, err := filepath.EvalSymlinks(t.bin)
	if err != nil {
		bin = t.bin
	}
	self, err := filepath.EvalSymlinks(m.cfg.Bin)
	if err != nil {
		self = m.cfg.Bin
	}
	env := vendorEnv(proxyEnv(t.env, innerProxy, t.token), innerProxy, t.token, t.vendors)
	env = setEnv(env, "HOME", "/home/agent")
	env = setEnv(env, "TMPDIR", "/tmp")

	bw := []string{"bwrap", "--die-with-parent", "--new-session", "--unshare-all", "--cap-drop", "ALL",
		"--ro-bind", "/usr", "/usr",
		"--ro-bind-try", "/bin", "/bin", "--ro-bind-try", "/sbin", "/sbin",
		"--ro-bind-try", "/lib", "/lib", "--ro-bind-try", "/lib64", "/lib64", "--ro-bind-try", "/lib32", "/lib32",
		"--ro-bind-try", "/etc/ssl", "/etc/ssl", "--ro-bind-try", "/etc/ca-certificates", "/etc/ca-certificates",
		"--ro-bind-try", "/etc/pki", "/etc/pki", "--ro-bind-try", "/etc/alternatives", "/etc/alternatives",
		"--ro-bind-try", "/etc/passwd", "/etc/passwd", "--ro-bind-try", "/etc/group", "/etc/group",
		"--ro-bind-try", "/etc/nsswitch.conf", "/etc/nsswitch.conf", "--ro-bind-try", "/etc/hosts", "/etc/hosts",
		"--ro-bind-try", "/etc/localtime", "/etc/localtime", "--ro-bind-try", "/etc/gitconfig", "/etc/gitconfig",
	}
	// The CLI's own install, when it lives outside /usr.
	if dir := filepath.Dir(bin); !strings.HasPrefix(dir, "/usr/") {
		root := installRoot(bin)
		bw = append(bw, "--ro-bind", root, root)
	}
	// The fresh /tmp, /proc and /dev first: bubblewrap applies mounts in
	// order, and a workspace root under /tmp would otherwise be covered.
	bw = append(bw,
		"--tmpfs", "/tmp", "--proc", "/proc", "--dev", "/dev",
		"--ro-bind", self, innerBomclaw,
		"--bind", t.projects, t.projects,
		"--bind", t.home, "/home/agent",
		"--bind", sockDir, "/run/turn",
	)
	for _, d := range t.extra {
		bw = append(bw, "--bind", d, d)
	}
	bw = append(bw,
		"--chdir", t.dir,
		"--", innerBomclaw, "sandbox-relay", "--listen", innerProxy, "--to", "/run/turn/proxy.sock", "--", bin)
	bw = append(bw, t.args("http://"+innerProxy, m.cfg.Bin)...)

	argv := bw
	if sr, err := exec.LookPath("systemd-run"); err == nil {
		pre := []string{sr, "--scope", "--quiet", "--collect",
			"--slice=" + sliceName(t.ws),
			"-p", fmt.Sprintf("MemoryMax=%dM", orInt(m.cfg.MemoryMB, 1024)),
			"-p", "MemorySwapMax=0",
			"-p", fmt.Sprintf("CPUQuota=%d%%", orInt(m.cfg.CPUPercent, 100)),
			"-p", "TasksMax=512",
		}
		if os.Geteuid() != 0 {
			pre = append(pre, "--user")
		} else if uid := m.uid(t.ws); uid > 0 {
			pre = append(pre, fmt.Sprintf("--uid=%d", uid), fmt.Sprintf("--gid=%d", uid))
		}
		argv = append(append(pre, "--"), bw...)
	}
	path, err := exec.LookPath(argv[0])
	if err != nil {
		cleanup()
		return nil, err
	}
	return &Prepared{Path: path, Args: argv, Dir: t.dir, Env: env, Close: cleanup}, nil
}

// installRoot is the folder to mount for a CLI installed under a home or
// /opt: the directory two levels above a versioned binary
// (~/.local/share/claude/versions/X → ~/.local/share/claude), else its own.
func installRoot(bin string) string {
	dir := filepath.Dir(bin)
	if filepath.Base(dir) == "versions" || filepath.Base(filepath.Dir(dir)) == "versions" {
		for filepath.Base(dir) != "versions" && dir != "/" {
			dir = filepath.Dir(dir)
		}
		return filepath.Dir(dir)
	}
	return dir
}

func sliceName(ws string) string {
	clean := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, ws)
	return "bomclaw-ws-" + clean + ".slice"
}

func orInt(v, d int) int {
	if v > 0 {
		return v
	}
	return d
}
