---
allowed-tools: Bash(go build *), Bash(git *), Bash(launchctl *), Bash(pgrep *), Bash(pkill *), Bash(kill *), Bash(curl *), Bash(sleep *), Bash(tail *), Bash(cat *), Bash(cp *), Bash(codesign *), Bash(npm *), Read
description: "Checkout main, pull latest, build bomclaw, install artifacts to ~/.bomclaw, and reload the macOS gateway service"
---

# /deploy — Pull, Build, Install to ~/.bomclaw & Reload Gateway

The gateway service **runs from `~/.bomclaw/`, NOT from the repo**. macOS TCC
blocks launchd jobs from reading `~/Documents/**` (the binary hangs forever in
`dyld → open()` with no logs), so deploy = build in the repo, then copy the
artifacts into `~/.bomclaw/` and restart.

**`scripts/deploy.sh` does all of this** (`dashboard` or `all`), and is what an
agent should run: it builds from a worktree of origin/main, verifies the
signature before swapping, and detaches the gateway restart so it survives the
caller's own turn being killed. The steps below are what it does, for a deploy
by hand.

## Steps

1. **Checkout main & pull latest** (fetch + ff-only survives dirty docs files):
   ```bash
   cd /Users/ngocp/Documents/projects/meClaw/goterm-control
   git checkout main
   git fetch origin && git merge --ff-only origin/main
   ```

2. **Build** the binary (and dashboard if `dashboard/src` changed):
   ```bash
   go build -o bomclaw ./cmd/bomclaw/
   # only if dashboard/src changed:
   cd dashboard && npm run build && cd ..
   ```

3. **Install artifacts to ~/.bomclaw** and re-sign (launchd refuses unsigned
   swaps). Sign with the "BomClaw Code Signing" keychain identity — it keeps
   the TCC identity stable across deploys so Documents/Desktop grants survive
   binary swaps. Ad-hoc (`-s -`) is the fallback, but every ad-hoc rebuild is
   a NEW TCC identity and macOS re-asks for folder permissions.

   **The keychain dialog comes back, and nothing here prevents it.** On
   2026-09-13 `-s "BomClaw Code Signing"` hung three times running; the same
   identity by SHA-1 (`-s 5364738D592D096F5F186640C4A41A0AD43D35B6`) then
   signed instantly four times, and hung on the fifth. So the hash is worth
   trying first — it has been faster more often — but treat it as a habit, not
   a fix. What actually clears it is clicking **Always Allow** on the dialog
   macOS is showing, which only the person at the machine can do.
   `security find-identity -v -p codesigning` confirms the hash is current.

   Whatever you sign with, the rule below does not change: verify before
   restarting. A hang leaves the binary ad-hoc and exits 124.

   **Verify the signature landed BEFORE restarting.** `codesign` can hang on a
   keychain "allow access" dialog; a `timeout` kills it, and the file is left
   with Go's linker ad-hoc signature (`Identifier=a.out`). launchd then kills
   the new process at exec with `OS_REASON_CODESIGNING` — both gateways went
   down for four minutes this way (2026-09-06). Never pipe `codesign` into
   `tail` inside an `if`: the `if` tests `tail`'s exit code, not codesign's.
   ```bash
   cp bomclaw ~/.bomclaw/bomclaw
   timeout 30 codesign -f -s 5364738D592D096F5F186640C4A41A0AD43D35B6 --identifier com.bomclaw.gateway ~/.bomclaw/bomclaw
   echo "codesign exit=$?"       # 124 = hung on the keychain dialog, see below
   codesign -dv ~/.bomclaw/bomclaw 2>&1 | grep Identifier
   # MUST print Identifier=com.bomclaw.gateway. If it prints Identifier=a.out,
   # do NOT restart. Nothing is broken yet at that point — the running
   # gateways still hold the old binary — so there is time to fix it properly.
   # Retry by hash first; only then click "Always Allow" on the keychain
   # dialog; ad-hoc is the last resort to restore service, at the cost of a
   # new TCC identity:
   #   codesign -f -s - --identifier com.bomclaw.gateway ~/.bomclaw/bomclaw
   rm -rf ~/.bomclaw/dashboard/dist && cp -R dashboard/dist ~/.bomclaw/dashboard/dist
   # Do NOT copy config.yaml / .env over the live ones. ~/.bomclaw/config.yaml
   # and ~/.bomclaw2/config.yaml have diverged from the repo template
   # (agent name, auto_claim, system prompt edits). Diff and merge by hand:
   #   diff ~/.bomclaw/config.yaml config.yaml
   # Agents call `bomclaw task/note/msg` from their own shell, and the launchd
   # PATH does not include ~/.bomclaw. The symlink target is stable, so this
   # only has to be created once — but check it, a wiped ~/.local/bin breaks
   # every coordination command the agents run.
   ln -sf ~/.bomclaw/bomclaw ~/.local/bin/bomclaw
   ```

4. **Stop** the gateways — all three of them — and kill stale processes (orphaned `claude -p --resume`
   subprocesses hold Telegram's getUpdates poll and cause Conflict errors).

   The pattern MUST be `claude -p .*--resume`, not `claude.*--resume`. The
   broad one also matches your own interactive Claude Code sessions — which
   resume too — and has killed one mid-deploy. The gateway always spawns with
   `-p` immediately after the binary (`internal/claude/client.go` `buildArgs`),
   and interactive Claude Code never does, so `-p` is what separates them.
   Check before you kill: `pgrep -lf "claude -p .*--resume"`.
   ```bash
   for l in com.bomclaw.gateway com.bomclaw2.gateway com.bomclaw3.gateway; do
     launchctl stop $l
   done
   sleep 1
   pkill -f "bomclaw gateway" 2>/dev/null || true
   pkill -f "claude -p .*--resume" 2>/dev/null || true
   sleep 1
   ```

5. **Start** (KeepAlive usually respawns on its own — start is idempotent):
   ```bash
   for l in com.bomclaw.gateway com.bomclaw2.gateway com.bomclaw3.gateway; do
     launchctl start $l
   done
   sleep 5
   pgrep -lf "bomclaw gateway"   # expect three lines
   ```
   The process command line must show `/Users/ngocp/.bomclaw/bomclaw`.

5b. **Dashboard** (`com.bomclaw.dashboard`, :18780 — the port the tunnel
   serves). It is its own process so steps 4-5 never take the page down; leave
   it alone unless the change touches it. New `dashboard/dist` files are served
   as soon as they are copied — no restart. Restart it only when Go code it runs
   changed (`internal/gateway/relay.go`, `settings.go`, `admin.go`, `channels.go`,
   `schedules.go`, `skills.go`, `internal/auth`, `cmd/bomclaw/dashboard.go`), and
   it is a one-second blip:
   ```bash
   launchctl kickstart -k gui/$(id -u)/com.bomclaw.dashboard
   ```
   Step 4's `pkill -f "bomclaw gateway"` does not match it, on purpose.

6. **Health check**:
   ```bash
   for p in 18780 18789 18790 18791; do printf "%s: " $p; curl -s "http://127.0.0.1:$p/health"; echo; done
   ```
   Note: `bomclaw status` reports "offline" when dashboard auth is enabled
   (it dials /ws unauthenticated) — the health endpoint is the source of truth.

7. **If health fails**, check logs and the dyld-stall signature:
   ```bash
   tail -20 ~/.goterm/logs/gateway.err.log
   ```
   - No startup lines at all + process alive + no TCP sockets → dyld stall.
     Verify the process runs from `~/.bomclaw` (NOT the repo path). Diagnose
     with: `launchctl submit -l t -o /tmp/t.out -- <binary> help` — if a repo
     path stalls but a `~/.bomclaw` copy prints usage, it's the TCC block.
   - Process gone, `launchctl print gui/$(id -u)/com.bomclaw.gateway` shows
     `last exit reason = OS_REASON_CODESIGNING` → the binary's signature is
     not the identity's (step 3 verification skipped). Re-sign, verify the
     Identifier, `launchctl kickstart -k gui/$(id -u)/com.bomclaw.gateway`.
   - `Conflict: terminated by other getUpdates` → redo step 4, then
     `curl "https://api.telegram.org/bot${TOKEN}/deleteWebhook?drop_pending_updates=true"`

## Expected output

Report:
- Git: branch, commit hash, pull result
- Build status (Go + dashboard if built)
- Artifacts copied + codesign status
- New PID (must be under ~/.bomclaw)
- Health check result

## Notes

- Service label: `com.bomclaw.gateway` (plist: `~/Library/LaunchAgents/com.bomclaw.gateway.plist`)
- Dashboard: `com.bomclaw.dashboard` on :18780, logs `~/.goterm/logs/dashboard{,.err}.log`.
  It answers coord-backed pages itself and relays chat/sessions/status to agent 1,
  so it stays up through any agent restart. Install once:
  `~/.bomclaw/bomclaw dashboard install --config ~/.bomclaw/config.yaml --env ~/.bomclaw/.env`,
  then point `bot.bomclaw.org` in `~/.cloudflared/config.yml` at `http://127.0.0.1:18780`
- Runtime layout: `~/.bomclaw/{bomclaw,config.yaml,.env,dashboard/dist}`
- Data/logs stay in `~/.goterm/`; workspace in `~/goterm-workspace` — all outside TCC paths
- Other agents: `com.bomclaw2.gateway` (config `~/.bomclaw2/`, data `~/.goterm2/`,
  port 18790) and `com.bomclaw3.gateway` (`~/.bomclaw3/`, `~/.goterm3/`, 18791) —
  all three **share one binary**, so every deploy restarts all three
- Coordination (traces, tasks, notes, messages) is shared at `~/.goterm-shared/data/coord.db`;
  `agent.id` must differ per gateway or they overwrite each other's registration
- NEVER point the LaunchAgent at a binary/config inside `~/Documents` — TCC
  blocks launchd reads there (Apple-signed tools get EPERM; ad-hoc binaries
  hang in dyld with zero logs)
- Re-install from scratch if the plist is missing:
  `cd ~/.bomclaw && ./bomclaw gateway install --config ~/.bomclaw/config.yaml --env ~/.bomclaw/.env`
