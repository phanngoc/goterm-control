#!/bin/sh
# Deploy origin/main to ~/.bomclaw — the same steps as .claude/commands/deploy.md,
# as one script an agent can run from inside its own turn.
#
#   ~/.bomclaw/deploy.sh is this file as of the last deploy; run either.
#
#   scripts/deploy.sh dashboard            UI + dashboard process only; gateways keep running
#   scripts/deploy.sh all                  also restart the three gateways
#   scripts/deploy.sh all --force          even if other agent turns are running
#   scripts/deploy.sh ... --report <room>  post the outcome in that room (default $BOMCLAW_PROJECT)
#   scripts/deploy.sh ... --ref <ref>      build that commit or branch instead of origin/main
#
# Why a script: the steps have rules that cost an outage when one is skipped —
# a signature that did not land kills the gateways at exec (2026-09-06), a
# broad pkill pattern killed the operator's own Claude Code session — and an
# agent retyping them from a document will eventually skip one.
#
# Why "all" detaches: restarting the gateways kills every CLI they spawned,
# this script's caller included, and the script with it if it stayed in the
# caller's process group. Everything that can fail is done first, in the
# foreground, where the caller sees it: build, sign, verify. Only the restart
# runs in a session of its own, and it reports to the room when it is done,
# because the turn that started it will not be there to.
#
# It builds from a worktree of origin/main at ~/.bomclaw/build, never from the
# checkout an agent is working in: switching that to main under someone's
# branch is how work gets lost.
set -eu

MODE=${1:-}
shift 2>/dev/null || true
FORCE=0
DETACHED=0
REPORT=${BOMCLAW_PROJECT:-}
REF=origin/main
while [ $# -gt 0 ]; do
  case "$1" in
    --force) FORCE=1 ;;
    --detached) DETACHED=1 ;;
    --report) REPORT=$2; shift ;;
    --ref) REF=$2; shift ;;
    *) echo "deploy: unknown flag $1" >&2; exit 2 ;;
  esac
  shift
done
case "$MODE" in dashboard|all) ;; *)
  sed -n '2,12p' "$0" >&2; exit 2 ;;
esac

LIVE=$HOME/.bomclaw
BIN=$LIVE/bomclaw
WT=$LIVE/build
SIGN_ID=5364738D592D096F5F186640C4A41A0AD43D35B6
GATEWAYS="com.bomclaw.gateway com.bomclaw2.gateway com.bomclaw3.gateway"
PORTS="18789 18790 18791 18780"
LOGDIR=$LIVE/logs
mkdir -p "$LOGDIR"

# timeout is GNU coreutils; Homebrew may name it gtimeout, and a bare macOS
# has neither — then codesign runs unguarded rather than not at all.
if command -v timeout >/dev/null 2>&1; then TO="timeout 30"
elif command -v gtimeout >/dev/null 2>&1; then TO="gtimeout 30"
else TO=""; fi

say() { printf '%s deploy: %s\n' "$(date +%H:%M:%S)" "$*"; }

report() {
  [ -n "$REPORT" ] || return 0
  "$BIN" ch post "$REPORT" --agent "${BOMCLAW_AGENT_ID:-bomclaw}" "$1" >/dev/null 2>&1 || true
}

health() {
  ok=0
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    ok=0
    for p in $PORTS; do curl -sf -o /dev/null "http://127.0.0.1:$p/health" && ok=$((ok + 1)); done
    [ "$ok" -eq 4 ] && break
    sleep 3
  done
  echo "$ok"
}

# --- phase 2: the restart, in its own session -------------------------------
if [ "$DETACHED" -eq 1 ]; then
  COMMIT=$(cat "$LIVE/.deploying" 2>/dev/null || echo "?")
  say "restarting gateways for $COMMIT"
  for g in $GATEWAYS; do launchctl stop "$g" || true; done
  # -p right after the binary: the gateway's own CLIs. Never "claude.*--resume",
  # which also matches the operator's interactive Claude Code sessions.
  pkill -f "claude -p .*--resume" || true
  for g in $GATEWAYS; do launchctl start "$g" || true; done
  launchctl kickstart -k "gui/$(id -u)/com.bomclaw.dashboard" || true
  # The runtime supervisor, if installed: its apps keep running through
  # this and are adopted by the new one (internal/supervisor).
  launchctl kickstart -k "gui/$(id -u)/com.bomclaw.runtime" 2>/dev/null || true
  ok=$(health)
  rm -f "$LIVE/.deploying"
  if [ "$ok" -eq 4 ]; then
    say "done: $COMMIT, health 4/4"
    report "🚀 Deploy xong: \`$COMMIT\` · gateway + dashboard health 4/4."
  else
    say "health $ok/4 after restart — rollback: cp \$(ls -t $LIVE/bomclaw.bak-* | head -1) $BIN, then restart the gateways"
    report "⚠️ Deploy \`$COMMIT\`: sau khi restart chỉ $ok/4 cổng trả lời health. Bản trước: \`$(ls -t "$LIVE"/bomclaw.bak-* 2>/dev/null | head -1)\`."
    exit 1
  fi
  exit 0
fi

# --- phase 1: everything that can fail, in the foreground --------------------
if [ -e "$LIVE/.deploying" ]; then
  echo "deploy: another deploy is restarting the gateways ($(cat "$LIVE/.deploying")); wait for it" >&2
  exit 3
fi

if [ "$MODE" = all ] && [ "$FORCE" -eq 0 ]; then
  # Restarting kills every turn in flight. The caller's own turn is one of
  # them; anything beyond that is somebody else's work.
  runs=0
  for p in 18789 18790 18791; do
    n=$(curl -s "http://127.0.0.1:$p/api/status" | python3 -c 'import json,sys
try: print(len(json.load(sys.stdin).get("runs") or []))
except Exception: print(0)')
    runs=$((runs + n))
  done
  if [ "$runs" -gt 1 ]; then
    echo "deploy: $runs agent turns are running; a gateway restart would kill all of them." >&2
    echo "deploy: wait for them, deploy 'dashboard' only, or pass --force." >&2
    exit 3
  fi
fi

if [ -d "$WT" ]; then
  git -C "$WT" fetch -q origin main
  git -C "$WT" checkout -q --detach "$REF"
else
  # The first deploy makes the worktree, from whichever checkout this script
  # was run in. Not from one under ~/Documents: launchd's agents cannot read it.
  REPO=$(cd "$(dirname "$0")/.." && pwd)
  git -C "$REPO" fetch -q origin main
  git -C "$REPO" worktree add -q --detach "$WT" "$REF"
fi
COMMIT=$(git -C "$WT" log --oneline -1 | cut -c1-80)
say "building $COMMIT"

(cd "$WT" && go build -o "$WT/bomclaw.out" ./cmd/bomclaw/ && go build -o "$WT/bomclaw-runtime.out" ./cmd/bomclaw-runtime/)
(
  cd "$WT/dashboard"
  # node_modules stays in the worktree; reinstall only when the lockfile moved.
  sum=$(shasum package-lock.json | cut -d' ' -f1)
  if [ ! -d node_modules ] || [ "$(cat node_modules/.lock-sum 2>/dev/null)" != "$sum" ]; then
    npm ci --no-audit --no-fund >/dev/null
    echo "$sum" > node_modules/.lock-sum
  fi
  npm run build >/dev/null
)

# Sign a copy beside the live binary, and only swap it in once the signature
# is the right one. A codesign that hangs on the keychain dialog leaves Go's
# ad-hoc signature, and launchd kills a binary like that at exec.
cp "$WT/bomclaw.out" "$BIN.new"
if ! $TO codesign -f -s "$SIGN_ID" --identifier com.bomclaw.gateway "$BIN.new" >/dev/null 2>&1; then
  rm -f "$BIN.new"
  echo "deploy: codesign failed or hung (keychain dialog?). Nothing was replaced; the running gateways are untouched." >&2
  exit 4
fi
if ! codesign -dv "$BIN.new" 2>&1 | grep -q '^Identifier=com.bomclaw.gateway$'; then
  rm -f "$BIN.new"
  echo "deploy: the signature did not land. Nothing was replaced." >&2
  exit 4
fi

# The runtime supervisor's small binary: signed like the main one, swapped
# the same way. Its service is restarted in phase 2 (apps keep running).
cp "$WT/bomclaw-runtime.out" "$LIVE/bomclaw-runtime.new"
if $TO codesign -f -s "$SIGN_ID" --identifier com.bomclaw.runtime "$LIVE/bomclaw-runtime.new" >/dev/null 2>&1 &&
  codesign -dv "$LIVE/bomclaw-runtime.new" 2>&1 | grep -q '^Identifier=com.bomclaw.runtime$'; then
  mv "$LIVE/bomclaw-runtime.new" "$LIVE/bomclaw-runtime"
else
  rm -f "$LIVE/bomclaw-runtime.new"
  echo "deploy: bomclaw-runtime not signed; the old one stays" >&2
fi

cp "$BIN" "$BIN.bak-$(date +%Y%m%d-%H%M%S)"
# shellcheck disable=SC2012
ls -t "$BIN".bak-* 2>/dev/null | tail -n +6 | xargs rm -f 2>/dev/null || true
mv "$BIN.new" "$BIN"

rm -rf "$LIVE/dashboard/dist.new" "$LIVE/dashboard/dist.old"
cp -R "$WT/dashboard/dist" "$LIVE/dashboard/dist.new"
[ -d "$LIVE/dashboard/dist" ] && mv "$LIVE/dashboard/dist" "$LIVE/dashboard/dist.old"
mv "$LIVE/dashboard/dist.new" "$LIVE/dashboard/dist"
rm -rf "$LIVE/dashboard/dist.old"
# The script itself, at a fixed place: an agent on a branch may not have it in
# its checkout. A new file moved into place, so a copy running from there now
# keeps reading the one it started with.
cp "$WT/scripts/deploy.sh" "$LIVE/deploy.sh.new" && chmod +x "$LIVE/deploy.sh.new" && mv "$LIVE/deploy.sh.new" "$LIVE/deploy.sh"
# config.yaml and .env are never copied: the live ones have diverged from the
# repo's template on purpose.

if [ "$MODE" = dashboard ]; then
  launchctl kickstart -k "gui/$(id -u)/com.bomclaw.dashboard"
  launchctl kickstart -k "gui/$(id -u)/com.bomclaw.runtime" 2>/dev/null || true
  sleep 2
  if curl -sf -o /dev/null http://127.0.0.1:18780/health; then
    say "dashboard deployed: $COMMIT (the gateways run the new binary from their next restart)"
    report "🚀 Dashboard deploy xong: \`$COMMIT\`."
  else
    say "dashboard did not come back on :18780"
    exit 1
  fi
  exit 0
fi

echo "$COMMIT" > "$LIVE/.deploying"
LOG=$LOGDIR/deploy-$(date +%Y%m%d-%H%M%S).log
# A session of its own: the gateways' shutdown signals the process group of
# every CLI they spawned, and this script's caller is one of those.
nohup python3 -c 'import os, sys; os.setsid(); os.execv("/bin/sh", ["/bin/sh"] + sys.argv[1:])' \
  "$0" all --detached ${REPORT:+--report "$REPORT"} >"$LOG" 2>&1 &
say "built and signed $COMMIT; the gateways restart in a moment (log: $LOG)."
say "this turn ends with that restart; the outcome is posted to ${REPORT:-the log only}."
