#!/bin/sh
# Deploy origin/main to ~/.bomclaw — the same steps as .claude/commands/deploy.md,
# as one script an agent can run from inside its own turn.
#
#   ~/.bomclaw/deploy.sh is this file as of the last deploy; run either.
#
#   scripts/deploy.sh dashboard            UI + dashboard process only; gateways keep running
#   scripts/deploy.sh all                  also restart the three gateways, once their turns are done
#   scripts/deploy.sh all --force          restart at once, whatever is running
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
# runs in a session of its own. The turn that started it ends; when the
# gateways answer again, the outcome is handed back to that same session —
# a room turn in its thread, a task run as a follow-up in its task session
# (`bomclaw deploy resume`, internal/gateway/deployresume.go) — which checks
# the change on the live site and reports. Until 2026-12-25 the outcome was
# one line in the room and that session never heard back.
#
# Why it waits instead of refusing: until 2026-12-23 "all" refused while any
# other turn was running. With three agents at work one always was, so agents
# filed tasks whose only job was to try again — seven of them in six days, and
# the gateways were still on the binary of the 18th. Now the restart waits for
# the running turns, up to DEPLOY_WAIT seconds, and then goes ahead: a task run
# it cuts goes back to the queue and resumes. A second deploy that arrives
# while the first is waiting swaps its newer build in and shares the restart.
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
  sed -n '2,13p' "$0" >&2; exit 2 ;;
esac

LIVE=$HOME/.bomclaw
BIN=$LIVE/bomclaw
WT=$LIVE/build
SIGN_ID=5364738D592D096F5F186640C4A41A0AD43D35B6
GATEWAYS="com.bomclaw.gateway com.bomclaw2.gateway com.bomclaw3.gateway"
PORTS="18789 18790 18791 18780"
LOGDIR=$LIVE/logs
DEPLOY_WAIT=${DEPLOY_WAIT:-600}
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

# running is how many agent turns the gateways are on right now. A room turn
# is listed twice by its gateway (its chat session and its channel run), so
# turns are counted by session, per gateway.
running() {
  for p in 18789 18790 18791; do
    curl -s -m 5 "http://127.0.0.1:$p/api/status" | python3 -c 'import json,sys
try:
  for r in json.load(sys.stdin).get("runs") or []:
    print(sys.argv[1], r.get("session_id") or r.get("task") or "?")
except Exception: pass' "$p"
  done | sort -u | grep -c . || true
}

# handback gives the outcome to every session that ran this deploy, in that
# session itself, and to the room when none of them was in it. An older
# binary (after a rollback) has no `deploy resume`: then the room line only.
handback() {
  # shellcheck disable=SC2086
  if "$BIN" deploy resume --agent "${BOMCLAW_AGENT_ID:-bomclaw}" --sessions "$SESSIONS" \
    --text "$1" --log "${DEPLOY_LOG:-}" ${REPORT:+--report "$REPORT"} $2; then
    rm -f "$SESSIONS"
  else
    report "$1"
  fi
}

# $LIVE/.deploying: line 1 the commit, line 2 "waiting" or "restarting",
# line 3 the pid of the restart that will ship it.
pending() { sed -n "$1p" "$LIVE/.deploying" 2>/dev/null || true; }
mark() { printf '%s\n%s\n%s\n' "$1" "$2" "$3" >"$LIVE/.deploying.new" && mv "$LIVE/.deploying.new" "$LIVE/.deploying"; }
alive() { [ -n "$1" ] && kill -0 "$1" 2>/dev/null; }

gwpid() { launchctl print "gui/$(id -u)/$1" 2>/dev/null | awk '/^[[:space:]]*pid = /{print $3; exit}'; }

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
  mark "$(pending 1)" waiting $$
  waited=0
  if [ "$FORCE" -eq 0 ]; then
    n=$(running)
    [ "$n" -eq 0 ] || say "waiting for $n agent turns, at most ${DEPLOY_WAIT}s"
    while [ "$n" -gt 0 ] && [ "$waited" -lt "$DEPLOY_WAIT" ]; do
      sleep 5
      waited=$((waited + 5))
      n=$(running)
    done
    [ "$n" -eq 0 ] || say "$n turns still running after ${waited}s; restarting anyway"
  fi
  # Read after the wait: a deploy that joined it may have shipped a newer one.
  COMMIT=$(pending 1)
  mark "$COMMIT" restarting $$
  # The sessions that ran this deploy, and those that joined it, taken now:
  # one that runs deploy.sh from here on gets a restart of its own.
  SESSIONS=$LIVE/.deploy-sessions.$$
  mv "$LIVE/.deploy-sessions" "$SESSIONS" 2>/dev/null || true
  say "restarting gateways for $COMMIT"
  before=""
  for g in $GATEWAYS; do p=$(gwpid "$g"); before="$before ${p:--}"; done
  # kickstart -k: launchd sends the running gateway SIGTERM and starts the new
  # binary. SIGTERM is the graceful stop: the gateway cancels its turns, leaves
  # each room turn's line unread and its record working, kills the CLIs it
  # spawned, and the next gateway resumes them in the same session
  # (internal/gateway/resume.go, coord.ReleaseInterruptedRuns).
  #
  # Until 2026-12-25 this was `launchctl stop`, then `pkill -f "claude -p
  # .*--resume"`, then `launchctl start`. From an agent's sandbox stop and
  # start answer "Not privileged" — every deploy an agent ran — so the pkill
  # landed on CLIs whose gateways were still up: each turn still running
  # ended as a failure, its half answer posted and its line marked read, and
  # the restart that followed found nothing to resume.
  for g in $GATEWAYS; do launchctl kickstart -k "gui/$(id -u)/$g" || true; done
  sleep 3
  # On 2026-12-18 launchctl answered "Not privileged", the old processes
  # stayed up, and health said 4/4. The pid is what tells.
  # shellcheck disable=SC2086
  set -- $before
  for g in $GATEWAYS; do
    now=$(gwpid "$g")
    if [ -z "$now" ] || [ "$now" = "$1" ]; then
      say "$g did not restart (pid ${now:-none})"
    fi
    shift
  done
  # A CLI whose gateway died without its cleanup (a SIGKILL) is reparented to
  # launchd and may hold a Telegram poll: only those (-P 1) are killed. -p
  # right after the binary is the gateway's own CLIs; never "claude.*--resume",
  # which also matches the operator's interactive Claude Code sessions. Not
  # `ps -o ppid=`: an agent's sandbox refuses to exec /bin/ps, and the sweep
  # then silently matched nothing.
  pkill -P 1 -f "claude -p .*--resume" 2>/dev/null || true
  launchctl kickstart -k "gui/$(id -u)/com.bomclaw.dashboard" || true
  # The runtime supervisor, if installed: its apps keep running through
  # this and are adopted by the new one (internal/supervisor).
  launchctl kickstart -k "gui/$(id -u)/com.bomclaw.runtime" 2>/dev/null || true
  ok=$(health)
  rm -f "$LIVE/.deploying"
  if [ "$ok" -eq 4 ]; then
    say "done: $COMMIT, health 4/4"
    handback "🚀 Deploy xong: \`$COMMIT\` · gateway + dashboard health 4/4." --ok
  else
    say "health $ok/4 after restart — rollback: cp \$(ls -t $LIVE/bomclaw.bak-* | head -1) $BIN, then restart the gateways"
    handback "⚠️ Deploy \`$COMMIT\`: sau khi restart chỉ $ok/4 cổng trả lời health. Bản trước: \`$(ls -t "$LIVE"/bomclaw.bak-* 2>/dev/null | head -1)\`." ""
    exit 1
  fi
  exit 0
fi

# --- phase 1: everything that can fail, in the foreground --------------------
if [ -e "$LIVE/.deploying" ]; then
  if ! alive "$(pending 3)"; then
    rm -f "$LIVE/.deploying" # its restart died with a reboot or a kill
  elif [ "$(pending 2)" = restarting ]; then
    echo "deploy: the gateways are restarting now ($(pending 1)); run this again in a minute" >&2
    exit 3
  fi
fi

# One build at a time: they share the worktree and the live files.
LOCK=$LIVE/.building
if ! mkdir "$LOCK" 2>/dev/null; then
  if alive "$(cat "$LOCK/pid" 2>/dev/null)"; then
    echo "deploy: another deploy is building; run this again when it is done" >&2
    exit 3
  fi
fi
echo $$ >"$LOCK/pid"
trap 'rm -rf "$LOCK"' EXIT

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

# The commit is stamped in, so each process can say which one it runs
# (internal/selfinfo): after a dashboard-only deploy they differ.
(cd "$WT" && go build -ldflags "-X github.com/ngocp/goterm-control/internal/selfinfo.Commit=$(git rev-parse HEAD)" -o "$WT/bomclaw.out" ./cmd/bomclaw/ && go build -o "$WT/bomclaw-runtime.out" ./cmd/bomclaw-runtime/)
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

# Who ran this deploy, so the restart can hand the outcome back to this very
# session: a room turn ($BOMCLAW_MENTION_ID) in its thread, a task run
# ($BOMCLAW_TASK_ID) as a follow-up in its task session. A deploy that joins
# a waiting restart adds itself to the same list. From a terminal there is
# nobody to go back to.
if [ -n "${BOMCLAW_TASK_ID:-}${BOMCLAW_MENTION_ID:-}" ]; then
  printf '%s\t%s\t%s\n' "${BOMCLAW_AGENT_ID:-}" "${BOMCLAW_TASK_ID:-}" "${BOMCLAW_MENTION_ID:-}" >>"$LIVE/.deploy-sessions"
  BACK="when the gateways answer again this same session is resumed with the outcome: check the change on bot.bomclaw.org then, and report"
else
  BACK="the outcome is posted to ${REPORT:-the log only}"
fi

if [ "$(pending 2)" = waiting ] && alive "$(pending 3)" && [ "$FORCE" -eq 0 ]; then
  mark "$COMMIT" waiting "$(pending 3)"
  say "built and signed $COMMIT; it ships with the restart already waiting."
  say "finish this turn now — do not wait and do not open a task for it; $BACK."
  exit 0
fi

LOG=$LOGDIR/deploy-$(date +%Y%m%d-%H%M%S).log
FLAG=""
if [ "$FORCE" -eq 1 ]; then
  FLAG=--force
  if alive "$(pending 3)"; then kill "$(pending 3)"; fi # one restart, not two
fi
# Marked before it starts: the restart puts its own pid here first thing.
mark "$COMMIT" waiting $$
# A session of its own: the gateways' shutdown signals the process group of
# every CLI they spawned, and this script's caller is one of those.
DEPLOY_LOG=$LOG nohup python3 -c 'import os, sys; os.setsid(); os.execv("/bin/sh", ["/bin/sh"] + sys.argv[1:])' \
  "$0" all --detached $FLAG ${REPORT:+--report "$REPORT"} >"$LOG" 2>&1 &
say "built and signed $COMMIT; the gateways restart when the running turns end, within ${DEPLOY_WAIT}s (log: $LOG)."
say "finish this turn now — do not wait and do not open a task for it; $BACK."
