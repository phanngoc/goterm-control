#!/usr/bin/env bash
# Set up a Linux VPS (Ubuntu 24.04 LTS) to run bomclaw with customer
# workspaces sandboxed. Run as root on a fresh machine:
#
#   sudo ./deploy/linux/install.sh /path/to/bomclaw-linux-amd64
#   (with bomclaw-runtime-linux-amd64 beside it: go build ./cmd/bomclaw-runtime)
#
# What it does, and nothing else:
#   - installs bubblewrap, curl, git, sqlite3, lsof, Node 22, litestream;
#   - lets bwrap create user namespaces under Ubuntu's AppArmor restriction;
#   - creates the 'bomclaw' system user and /opt/bomclaw, /srv/bomclaw/ws;
#   - installs the binary, the systemd units and the litestream config;
#   - enables unattended security upgrades (the sandbox shares the kernel).
# It does not copy configs, tokens or databases: those come from the old
# machine by hand (docs/sandbox.md, "Moving from the Mac").
set -euo pipefail

BIN="${1:-}"
if [[ $EUID -ne 0 ]]; then echo "run as root" >&2; exit 1; fi
if [[ -z "$BIN" || ! -x "$BIN" ]]; then echo "usage: $0 /path/to/bomclaw-linux-amd64" >&2; exit 2; fi
HERE="$(cd "$(dirname "$0")" && pwd)"

apt-get update -q
apt-get install -y -q bubblewrap curl git sqlite3 ca-certificates unattended-upgrades lsof

# Node 22+: the claude CLI refuses older engines, and Ubuntu 24.04's own
# nodejs package is 18. NodeSource's repo for the 22.x line, once.
node_major=$(node -v 2>/dev/null | sed -E 's/^v([0-9]+).*/\1/')
if [[ -z "$node_major" || "$node_major" -lt 22 ]]; then
  curl -fsSL https://deb.nodesource.com/setup_22.x -o /tmp/nodesource_setup.sh
  bash /tmp/nodesource_setup.sh && rm -f /tmp/nodesource_setup.sh
  apt-get install -y -q nodejs
fi

# Litestream: continuous SQLite replication to S3-compatible storage.
if ! command -v litestream >/dev/null; then
  LS_VER=0.3.13
  # amd64 or arm64: a VPS is either, and the wrong .deb fails the install.
  LS_ARCH=$(dpkg --print-architecture)
  curl -fsSL -o /tmp/litestream.deb "https://github.com/benbjohnson/litestream/releases/download/v${LS_VER}/litestream-v${LS_VER}-linux-${LS_ARCH}.deb"
  apt-get install -y -q /tmp/litestream.deb && rm -f /tmp/litestream.deb
fi

# Ubuntu 24.04 restricts unprivileged user namespaces through AppArmor; bwrap
# needs one. Allow it for bwrap only.
if [[ -f /proc/sys/kernel/apparmor_restrict_unprivileged_userns ]] && [[ ! -f /etc/apparmor.d/bwrap ]]; then
  install -m 0644 "$HERE/apparmor-bwrap" /etc/apparmor.d/bwrap
  apparmor_parser -r /etc/apparmor.d/bwrap
fi

id bomclaw >/dev/null 2>&1 || useradd --system --create-home --home-dir /home/bomclaw --shell /usr/sbin/nologin bomclaw
install -d -o bomclaw -g bomclaw -m 0750 /opt/bomclaw /opt/bomclaw/data /opt/bomclaw/logs
install -d -o bomclaw -g bomclaw -m 0711 /srv/bomclaw /srv/bomclaw/ws
install -o root -g root -m 0755 "$BIN" /opt/bomclaw/bomclaw
# The runtime supervisor's own small binary (7 MB RSS against the full
# binary's ~40), built beside bomclaw: go build ./cmd/bomclaw-runtime.
RT="$(dirname "$BIN")/bomclaw-runtime"
[[ -x "$RT" ]] || RT="${BIN%bomclaw*}bomclaw-runtime${BIN##*bomclaw}"
if [[ -x "$RT" ]]; then install -o root -g root -m 0755 "$RT" /opt/bomclaw/bomclaw-runtime
else echo "warning: no bomclaw-runtime beside $BIN; bomclaw-runtime.service will not start" >&2; fi

# The CLI the agents run.
command -v claude >/dev/null || npm install -g @anthropic-ai/claude-code

install -m 0644 "$HERE/bomclaw-gateway@.service" /etc/systemd/system/
install -m 0644 "$HERE/bomclaw-dashboard.service" /etc/systemd/system/
install -m 0644 "$HERE/bomclaw-runtime.service" /etc/systemd/system/
install -m 0644 "$HERE/litestream.service" /etc/systemd/system/
[[ -f /etc/litestream.yml ]] || install -m 0640 "$HERE/litestream.yml" /etc/litestream.yml
# User-mode systemd for the bomclaw user, so per-turn cgroup scopes
# (systemd-run --user --scope) work without root.
loginctl enable-linger bomclaw

dpkg-reconfigure -f noninteractive unattended-upgrades
systemctl daemon-reload
echo
echo "Installed. Next:"
echo "  1. copy config.yaml + .env for each agent to /opt/bomclaw/agent<N>/ (chmod 600 .env)"
echo "  2. copy coord.db / tokens.yaml to /opt/bomclaw/data/ (gateways stopped on the Mac first)"
echo "  3. fill /etc/litestream.yml (bucket, keys) and: systemctl enable --now litestream"
echo "  4. sudo -u bomclaw /opt/bomclaw/bomclaw sandbox check --account <name>   # must pass"
echo "  5. set sandbox.enabled: true, then: systemctl enable --now bomclaw-gateway@1 bomclaw-dashboard bomclaw-runtime"
