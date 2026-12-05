#!/usr/bin/env bash
# Nightly snapshot of every workspace's folders (litestream covers the
# databases, not files). Cron: 30 2 * * * /opt/bomclaw/backup-workspaces.sh
set -euo pipefail
DEST="${BACKUP_DIR:-/opt/bomclaw/backups}"
mkdir -p "$DEST"
STAMP=$(date +%Y%m%d)
tar --exclude='*/node_modules' --exclude='*/.cache' -czf "$DEST/ws-$STAMP.tgz" -C /srv/bomclaw ws
find "$DEST" -name 'ws-*.tgz' -mtime +7 -delete
