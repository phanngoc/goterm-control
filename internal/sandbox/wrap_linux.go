package sandbox

import (
	"errors"
	"fmt"
	"log"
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
	env = setEnv(env, "BOMCLAW_WORKSPACE_DIR", t.base())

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
		// The workspace's whole tree at its own path — projects, rooms, runs,
		// artifacts, uploads — so a path one agent names is the same path for
		// the next (coord/layout.go). Its home is mounted again as $HOME.
		"--bind", t.base(), t.base(),
	)
	// The agents' folders are each agent's own: an empty one over all of
	// them, then this agent's alone (or none, for any other turn).
	bw = append(bw, "--tmpfs", t.agents())
	if t.agentRoot != "" {
		bw = append(bw, "--bind", t.agentRoot, t.agentRoot)
	}
	bw = append(bw,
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
		m.capSlice(t.ws)
		pre := []string{sr, "--scope", "--quiet", "--collect",
			"--slice=" + sliceName(t.ws),
			"-p", fmt.Sprintf("MemoryMax=%dM", orInt(m.cfg.MemoryMB, 1024)),
			"-p", "MemorySwapMax=0",
			"-p", fmt.Sprintf("CPUQuota=%d%%", orInt(m.cfg.CPUPercent, 100)),
			"-p", "TasksMax=512",
		}
		if os.Geteuid() != 0 {
			pre = append(pre, "--user")
			// systemd-run reaches the user manager over its bus, found
			// through XDG_RUNTIME_DIR — which the turn's environment no
			// longer inherits (env.go). Give it back to systemd-run only:
			// bwrap unsets both before the CLI starts.
			env = userBusEnv(env)
			bw = append([]string{bw[0], "--unsetenv", "XDG_RUNTIME_DIR", "--unsetenv", "DBUS_SESSION_BUS_ADDRESS"}, bw[1:]...)
		} else if uid := m.uid(t.ws); uid < 0 {
			cleanup()
			return nil, fmt.Errorf("sandbox: no uid of its own for workspace %s", t.ws)
		} else if uid > 0 {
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

// capSlice puts a ceiling on a workspace's slice, over all its turns at once.
// The per-turn caps below bound one turn; without this, one workspace running
// many turns at once took every core and all the memory the machine had, and
// the other workspaces' turns waited (docs/design/byo-agents.md, M5). Twice a
// turn's share: two turns at full tilt, or several lighter ones.
func (m *Manager) capSlice(ws string) {
	sc, err := exec.LookPath("systemctl")
	if err != nil {
		return
	}
	args := []string{}
	if os.Geteuid() != 0 {
		args = append(args, "--user")
	}
	args = append(args, "set-property", "--runtime", sliceName(ws),
		fmt.Sprintf("MemoryMax=%dM", 2*orInt(m.cfg.MemoryMB, 1024)),
		"MemorySwapMax=0",
		fmt.Sprintf("CPUQuota=%d%%", 2*orInt(m.cfg.CPUPercent, 100)),
		"TasksMax=1024")
	if out, err := exec.Command(sc, args...).CombinedOutput(); err != nil {
		log.Printf("sandbox: cap slice of %s: %v %s", ws, err, strings.TrimSpace(string(out)))
	}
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

// userBusEnv adds what `systemd-run --user` needs to reach this user's
// systemd: the gateway's own XDG_RUNTIME_DIR and bus address, or the
// standard /run/user/<uid> when the gateway was started without them.
func userBusEnv(env []string) []string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	env = setEnv(env, "XDG_RUNTIME_DIR", dir)
	bus := os.Getenv("DBUS_SESSION_BUS_ADDRESS")
	if bus == "" {
		if _, err := os.Stat(filepath.Join(dir, "bus")); err == nil {
			bus = "unix:path=" + filepath.Join(dir, "bus")
		}
	}
	if bus != "" {
		env = setEnv(env, "DBUS_SESSION_BUS_ADDRESS", bus)
	}
	return env
}
