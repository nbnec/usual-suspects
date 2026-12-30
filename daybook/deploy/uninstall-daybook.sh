#!/usr/bin/env bash
# Removes daybook (server monitor) from a Linux server, history included. Run as root:
#   bash /root/daybook-deploy/uninstall-daybook.sh
#   --dry-run   list every item it would stop or remove, change nothing (no root needed)
#   --backup-list FILE   (repeatable) every path is first looked up in these files; if any is referenced there, nothing
#                        is changed. A FILE that does not exist refuses before anything changes.
# With no --backup-list, nothing is looked up. Steps that need a person (media-app accounts, the window key) are printed.
# Env: NO_SYSTEMD=1 skips every systemctl call (container tests).
set -euo pipefail
DRY=0
LISTS=()
usage() { echo "usage: uninstall-daybook.sh [--dry-run] [--backup-list FILE]..." >&2; exit 2; }
while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) DRY=1 ;;
    --backup-list) [ $# -ge 2 ] || usage; LISTS+=("$2"); shift ;;
    *) usage ;;
  esac
  shift
done
[ "$DRY" = 1 ] || [ "$(id -u)" = 0 ] || { echo "uninstall-daybook.sh: must run as root (or use --dry-run)" >&2; exit 1; }

TIMERS=(daybook-names.timer daybook-space.timer daybook-flags.timer)
SERVICES=(daybook.service daybook-names.service daybook-space.service daybook-flags.service)
SSHD_CONF=/etc/ssh/sshd_config.d/52-daybook.conf
FILES=(/etc/systemd/system/daybook.service /etc/systemd/system/daybook-names.service
       /etc/systemd/system/daybook-names.timer /etc/systemd/system/daybook-space.service
       /etc/systemd/system/daybook-space.timer /usr/local/sbin/daybook-names /usr/local/sbin/daybook-space
       /etc/systemd/system/daybook-flags.service /etc/systemd/system/daybook-flags.timer /usr/local/sbin/daybook-flags
       /etc/ssh/authorized_keys.d/daybook /usr/local/bin/daybook /usr/local/bin/daybook.prev /usr/local/bin/daybook.new)
DIRS=(/var/lib/daybook /etc/daybook /var/empty/daybook /var/lib/daybook-flags /etc/systemd/system/daybook-flags.service.d)

# ---- pre-flight: no path may be referenced by the backup lists given (checked before anything changes). A list that
# is named but missing refuses: the uninstaller deletes history, so a typo must not pass as "no references".
for list in "${LISTS[@]+"${LISTS[@]}"}"; do
  [ -f "$list" ] || { echo "uninstall-daybook.sh: $list not found; nothing changed" >&2; exit 1; }
done
[ "${#LISTS[@]}" -gt 0 ] || echo "note: no --backup-list given, nothing to check"
hits=0
for list in "${LISTS[@]+"${LISTS[@]}"}"; do
  for p in "${FILES[@]}" "$SSHD_CONF" "${DIRS[@]}"; do
    if grep -nF -- "$p" "$list"; then echo "REFERENCED: $p in $list" >&2; hits=$((hits + 1)); fi
  done
done
[ "$hits" = 0 ] || { echo "uninstall-daybook.sh: $hits backup-list reference(s); edit the list(s) first. Nothing changed." >&2; exit 1; }
[ "${#LISTS[@]}" = 0 ] || echo "checked: no path is referenced in: ${LISTS[*]}"

run() { if [ "$DRY" = 1 ]; then echo "would: $*"; else "$@"; fi; }
sysd() { if [ "${NO_SYSTEMD:-}" = 1 ]; then echo "NO_SYSTEMD=1: skipped systemctl $*"; else run systemctl "$@"; fi; }
# sshd's unit: ssh on Debian and Ubuntu, sshd on Fedora, RHEL and Arch
ssh_unit() { if ! systemctl cat ssh.service >/dev/null 2>&1 && systemctl cat sshd.service >/dev/null 2>&1; then echo sshd; else echo ssh; fi; }

# ---- stop and disable (a unit that is not installed is fine)
sysd disable --now "${TIMERS[@]}" "${SERVICES[@]}" || true

# ---- sshd block first, validated before the reload; if sshd -t fails without it, it is put back
if [ -e "$SSHD_CONF" ]; then
  if [ "$DRY" = 1 ]; then
    echo "would: rm $SSHD_CONF, then sshd -t (on failure: put it back, exit 1, no reload), then systemctl reload $(ssh_unit)"
  else
    held=$(mktemp)
    mv -f "$SSHD_CONF" "$held"
    if ! /usr/sbin/sshd -t; then
      mv -f "$held" "$SSHD_CONF"
      echo "uninstall-daybook.sh: sshd -t FAILED without $SSHD_CONF; it was put back and sshd was NOT reloaded. Fix sshd_config, then re-run." >&2
      exit 1
    fi
    rm -f "$held"
    echo "removed: $SSHD_CONF (sshd -t OK)"
    sysd reload "$(ssh_unit)"
  fi
else echo "absent: $SSHD_CONF"; fi

# ---- files, then directories (history in /var/lib/daybook goes too)
for f in "${FILES[@]}"; do
  if [ -e "$f" ] || [ -L "$f" ]; then run rm -f -- "$f"; [ "$DRY" = 1 ] || echo "removed: $f"
  else echo "absent: $f"; fi
done
for d in "${DIRS[@]}"; do
  if [ -d "$d" ]; then run rm -r --one-file-system -- "$d"; [ "$DRY" = 1 ] || echo "removed: $d"
  else echo "absent: $d"; fi
done
sysd daemon-reload
sysd reset-failed "${SERVICES[@]}" || true

# ---- the user (live `daybook stream` SSH sessions would block userdel, so end them first)
if id daybook >/dev/null 2>&1; then
  run pkill -u daybook || true
  run userdel daybook
  [ "$DRY" = 1 ] || echo "removed: user daybook"
else echo "absent: user daybook"; fi

cat <<'EOF'
manual steps (not scriptable here):
  1. Jellyfin: Dashboard -> API Keys -> revoke the key named "daybook".
  2. Navidrome: Settings -> Users -> delete user "daybook".
  3. gonic: Admin page -> delete user "daybook".
  4. Audiobookshelf: Settings -> Users -> delete user "daybook" (this also invalidates its API token).
  5. On the computer that runs the window, in PowerShell (not elevated), delete the window's key pair:
       Remove-Item -LiteralPath "$HOME\.ssh\daybook_stream", "$HOME\.ssh\daybook_stream.pub"
EOF
if [ "$DRY" = 1 ]; then echo "uninstall-daybook.sh: done (dry run, nothing changed)"; else echo "uninstall-daybook.sh: done"; fi
