#!/usr/bin/env bash
# Installs or upgrades daybook (server monitor) on a Linux server. Run as root from the unpacked deploy dir, which holds
# this script, the unit files, the helper scripts, the example files and the Linux binary ./daybook, e.g.
#   bash /root/daybook-deploy/install-daybook.sh
#   --dry-run   print the actions, change nothing (no root needed)
#   --flags-conf FILE     installed as /etc/daybook/daybook-flags.conf only when that file is absent (else the generic
#                         ./daybook-flags.conf: no storage checks, no sender, journal only)
#   --conf FILE           installed as /etc/daybook/daybook.conf only when that file is absent (else the generic
#                         ./daybook.conf.example, every key commented, so no optional probe runs); an existing conf is kept
#   --dropin UNIT=FILE    installed as /etc/systemd/system/UNIT.d/<its name> (UNIT is one of the units below; repeatable;
#                         e.g. an OnFailure= line for an alert template of your own)
#   --flags-dropin FILE   the same as --dropin daybook-flags.service=FILE
# Timers: daybook-names.timer is enabled only when `docker` is installed, daybook-space.timer only when the conf in use
# (the installed one, else the one that would be installed) sets a non-empty space_remote.
# Idempotent: unchanged files are left alone, /etc/daybook/daybook.conf, daybook-flags.conf and /etc/daybook/credentials are
# never overwritten. Any source text file containing a CR byte is refused before anything changes. An sshd block that fails
# `sshd -t` is taken back out before any reload. The key line is installed only if ./authorized_keys.daybook exists.
# Env: NO_SYSTEMD=1 skips every systemctl call (container tests); DAYBOOK_CONF_DST replaces /etc/daybook/daybook.conf in a --dry-run only (tests).
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
DRY=0
FLAGS_CONF=""; CONF_FILE=""; DROPINS=()  # DROPINS: UNIT=FILE pairs
CONF_DST=/etc/daybook/daybook.conf
usage() { echo "usage: install-daybook.sh [--dry-run] [--conf FILE] [--flags-conf FILE] [--dropin UNIT=FILE]... [--flags-dropin FILE]" >&2; exit 2; }
while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) DRY=1 ;;
    --flags-conf) [ $# -ge 2 ] || usage; FLAGS_CONF=$2; shift ;;
    --conf) [ $# -ge 2 ] || usage; CONF_FILE=$2; shift ;;
    --dropin) [ $# -ge 2 ] && [[ $2 == ?*=?* ]] || usage; DROPINS+=("$2"); shift ;;
    --flags-dropin) [ $# -ge 2 ] || usage; DROPINS+=("daybook-flags.service=$2"); shift ;;
    *) usage ;;
  esac
  shift
done
[ "$DRY" = 1 ] && CONF_DST=${DAYBOOK_CONF_DST:-$CONF_DST}  # test seam, dry runs only: a real run never writes elsewhere
[ "$DRY" = 1 ] || [ "$(id -u)" = 0 ] || { echo "install-daybook.sh: must run as root (or use --dry-run)" >&2; exit 1; }

BIN=/usr/local/bin/daybook
SSHD_CONF=/etc/ssh/sshd_config.d/52-daybook.conf
KEY_DST=/etc/ssh/authorized_keys.d/daybook
UNITS=(daybook.service daybook-names.service daybook-names.timer daybook-space.service daybook-space.timer
       daybook-flags.service daybook-flags.timer)
HELPERS=(daybook-names daybook-space daybook-flags)
TEXT=("${UNITS[@]}" "${HELPERS[@]}" 52-daybook.conf daybook.conf.example credentials.example daybook-flags.conf)
[ -f "$HERE/authorized_keys.daybook" ] && TEXT+=(authorized_keys.daybook)
FLAGS_SRC="$HERE/daybook-flags.conf"
[ -z "$FLAGS_CONF" ] || FLAGS_SRC=$FLAGS_CONF
CONF_SRC="$HERE/daybook.conf.example"
[ -z "$CONF_FILE" ] || CONF_SRC=$CONF_FILE
for d in ${DROPINS[@]+"${DROPINS[@]}"}; do  # the unit must be one this script installs
  case " ${UNITS[*]} " in *" ${d%%=*} "*) ;; *) echo "install-daybook.sh: --dropin ${d%%=*} is not one of: ${UNITS[*]}" >&2; exit 2 ;; esac
done

# ---- pre-flight: every source exists and has no CR; the binary exists (refuse before changing anything)
bad=0
for f in "${TEXT[@]}" daybook; do
  [ -f "$HERE/$f" ] || { echo "install-daybook.sh: missing source $HERE/$f" >&2; bad=1; continue; }
  [ "$f" = daybook ] && continue
  if grep -qU $'\r' "$HERE/$f"; then  # -U: Git Bash's grep strips CRs without it
    echo "install-daybook.sh: REFUSED $f contains CR (\\r) bytes; fix line endings (git checkout with .gitattributes eol=lf, or sed -i 's/\\r\$//')" >&2
    bad=1
  fi
done
for f in "$FLAGS_CONF" "$CONF_FILE" ${DROPINS[@]+"${DROPINS[@]#*=}"}; do  # the optional files named on the command line get the same checks
  [ -n "$f" ] || continue
  [ -f "$f" ] || { echo "install-daybook.sh: missing source $f" >&2; bad=1; continue; }
  if grep -qU $'\r' "$f"; then echo "install-daybook.sh: REFUSED $f contains CR (\\r) bytes" >&2; bad=1; fi
done
# the key file must be exactly one restricted line: an extra line without from= would accept a key from any address
KEY_RE='^restrict,from="[0-9A-Fa-f:.]+(/[0-9]+)?(,[0-9A-Fa-f:.]+(/[0-9]+)?)*",command="/usr/local/bin/daybook stream" ssh-ed25519 [A-Za-z0-9+/=]+( .*)?$'
if [ -f "$HERE/authorized_keys.daybook" ] && { [ "$(wc -l < "$HERE/authorized_keys.daybook")" != 1 ] ||
     grep -qvE "$KEY_RE" "$HERE/authorized_keys.daybook"; }; then
  echo "install-daybook.sh: REFUSED authorized_keys.daybook is not one line in the format of authorized_keys.daybook.example" >&2
  bad=1
fi
[ "$bad" = 0 ] || { echo "install-daybook.sh: nothing installed" >&2; exit 1; }

run() { if [ "$DRY" = 1 ]; then echo "would: $*"; else "$@"; fi; }
sysd() { if [ "${NO_SYSTEMD:-}" = 1 ]; then echo "NO_SYSTEMD=1: skipped systemctl $*"; else run systemctl "$@"; fi; }
# sshd's unit: ssh on Debian and Ubuntu, sshd on Fedora, RHEL and Arch
ssh_unit() { if ! systemctl cat ssh.service >/dev/null 2>&1 && systemctl cat sshd.service >/dev/null 2>&1; then echo sshd; else echo ssh; fi; }
# samebytes <src> <dst>: dst is a regular file (not a link) with this content
samebytes() { [ ! -L "$2" ] && [ -f "$2" ] && cmp -s "$1" "$2"; }
# fixmode <dst> <mode>: same content already there; only owner/mode are put right, in place
fixmode() {
  if [ "$(stat -c '%a %U:%G' "$1")" = "$2 root:root" ]; then echo "unchanged: $1"; return 0; fi
  run chown root:root "$1"; run chmod "0$2" "$1"
  [ "$DRY" = 1 ] || echo "fixed: $1 (owner/mode only)"
}
# put <src> <dst> <mode>: install unless the content is already there
put() {
  if samebytes "$1" "$2"; then fixmode "$2" "$3"; return 0; fi
  run install -m "0$3" -o root -g root "$1" "$2"
  [ "$DRY" = 1 ] || echo "installed: $2"
}
# keep <src> <dst> <mode>: install only if dst is missing (operator-edited files); always enforce owner and mode
keep() {
  if [ -e "$2" ]; then
    echo "kept: $2 (never overwritten)"
    run chown root:root "$2"; run chmod "0$3" "$2"
  else
    run install -m "0$3" -o root -g root "$1" "$2"
    [ "$DRY" = 1 ] || echo "installed: $2 (from $(basename "$1"))"
  fi
}

# ---- service user (no home dir of its own; /var/empty/daybook is root's and empty)
if id daybook >/dev/null 2>&1; then echo "unchanged: user daybook"
else run useradd --system --home-dir /var/empty/daybook --no-create-home --shell /bin/sh daybook; fi
[ -d /var/empty ] || run install -d -m 0755 -o root -g root /var/empty  # an existing /var/empty keeps its mode
run install -d -m 0755 -o root -g root /var/empty/daybook

# ---- /etc/daybook: 0750 root:daybook so the daybook user can read daybook.conf (the service and the SSH relay both
# load it); credentials stay root 0600 and reach the service only through LoadCredential=.
run install -d -m 0750 -o root -g daybook /etc/daybook
keep "$CONF_SRC" "$CONF_DST" 644
keep "$HERE/credentials.example" /etc/daybook/credentials 600
keep "$FLAGS_SRC" /etc/daybook/daybook-flags.conf 644  # root runs daybook-flags; the settings are never overwritten

# ---- binary: daybook.new, keep the current one as daybook.prev, then an atomic mv (never a moment without $BIN);
# the same binary with a wrong owner/mode is fixed in place and .prev is left alone
if samebytes "$HERE/daybook" "$BIN"; then fixmode "$BIN" 755
else
  run install -m 0755 -o root -g root "$HERE/daybook" "$BIN.new"
  [ -f "$BIN" ] && run cp -p "$BIN" "$BIN.prev"
  run mv -f "$BIN.new" "$BIN"
  [ "$DRY" = 1 ] || echo "installed: $BIN (previous kept as $BIN.prev)"
fi

# ---- helper scripts and units
for h in "${HELPERS[@]}"; do put "$HERE/$h" "/usr/local/sbin/$h" 755; done
for u in "${UNITS[@]}"; do put "$HERE/$u" "/etc/systemd/system/$u" 644; done
for d in ${DROPINS[@]+"${DROPINS[@]}"}; do
  run install -d -m 0755 -o root -g root "/etc/systemd/system/${d%%=*}.d"
  put "${d#*=}" "/etc/systemd/system/${d%%=*}.d/$(basename "${d#*=}")" 644
done
# the flags' sender: a set ALERT_CMD that is not an executable file makes every alert fail (the installed conf, or in a dry
# run the one that would be installed); the last ALERT_CMD line wins and quotes are stripped, as daybook-flags reads it
fc=/etc/daybook/daybook-flags.conf; [ -r "$fc" ] || fc=$FLAGS_SRC
acmd=$(sed -n 's/^[[:space:]]*ALERT_CMD[[:space:]]*=[[:space:]]*//p' "$fc" | tail -n 1 |
       sed -e 's/[[:space:]]*$//' -e 's/^"\(.*\)"$/\1/' -e "s/^'\(.*\)'\$/\1/" || true)
[ -z "$acmd" ] || [ -x "$acmd" ] ||
  echo "WARNING: ALERT_CMD=$acmd in $fc is not an executable file, so daybook-flags alerts fail (install the sender there or fix ALERT_CMD in $fc)"

# ---- sshd block: validate before any reload; a failing block is taken back out (or the previous one restored)
if samebytes "$HERE/52-daybook.conf" "$SSHD_CONF"; then fixmode "$SSHD_CONF" 644
elif [ "$DRY" = 1 ]; then
  echo "would: install -m 0644 -o root -g root $HERE/52-daybook.conf $SSHD_CONF"
  echo "would: sshd -t   (on failure: put the previous $SSHD_CONF back or remove it, exit 1, no reload)"
  echo "would: systemctl reload $(ssh_unit)"
else
  old=""
  if [ -f "$SSHD_CONF" ]; then old=$(mktemp); cp -p "$SSHD_CONF" "$old"; fi
  install -m 0644 -o root -g root "$HERE/52-daybook.conf" "$SSHD_CONF"
  if ! /usr/sbin/sshd -t; then
    if [ -n "$old" ]; then mv -f "$old" "$SSHD_CONF"; else rm -f "$SSHD_CONF"; fi
    echo "install-daybook.sh: sshd -t FAILED with the new $SSHD_CONF; it was taken back out and sshd was NOT reloaded" >&2
    exit 1
  fi
  [ -n "$old" ] && rm -f "$old"
  echo "installed: $SSHD_CONF (sshd -t OK)"
  sysd reload "$(ssh_unit)"
fi

# ---- the window's key (only when provided; root-owned so the account cannot change it)
if [ -f "$HERE/authorized_keys.daybook" ]; then
  run install -d -m 0755 -o root -g root /etc/ssh/authorized_keys.d
  put "$HERE/authorized_keys.daybook" "$KEY_DST" 644
elif [ -e "$KEY_DST" ]; then echo "kept: $KEY_DST (no ./authorized_keys.daybook given)"
else echo "skipped: $KEY_DST (no ./authorized_keys.daybook given; see next steps)"; fi

# ---- systemd: timers first so names/space exist when daybook starts; a failing oneshot does not stop the install
sysd daemon-reload
# names needs docker; space needs a space_remote in the conf in use (the installed one, else the one just installed or, in a dry run, that would be)
TIMERS=()
if command -v docker >/dev/null; then TIMERS+=(daybook-names.timer); else echo "skipped: daybook-names.timer (docker is not installed)"; fi
cf=$CONF_DST; [ -r "$cf" ] || cf=$CONF_SRC
if grep -Eq '^[[:space:]]*space_remote[[:space:]]*=[[:space:]]*[^[:space:]]' "$cf"; then TIMERS+=(daybook-space.timer)
else echo "skipped: daybook-space.timer (space_remote is not set in $cf)"; fi
if [ "${#TIMERS[@]}" -gt 0 ]; then
  sysd enable --now "${TIMERS[@]}"
  for t in "${TIMERS[@]}"; do
    s=${t%.timer}.service
    sysd start "$s" || echo "WARNING: $s failed; see: journalctl -u $s -n 20 --no-pager"
  done
fi
if [ "${NO_SYSTEMD:-}" != 1 ] && command -v systemctl >/dev/null && systemctl is-active --quiet daybook; then
  sysd enable daybook
  sysd restart daybook
else
  sysd enable --now daybook
fi
# the flags timer last: it fires at once, and its first run must read the restarted collector (not the old one's memory peak)
sysd enable --now daybook-flags.timer

if [ "$DRY" = 0 ]; then "$BIN" --version; fi
cat <<EOF
next steps (run as root on the server, bash):
  1. media accounts, then fill the values:   nano /etc/daybook/credentials   (README.md "Media-app accounts"; stays root:root 0600)
     then:                                    systemctl restart daybook
  2. if not done yet, the window key:        put the watching computer's public key line into $HERE/authorized_keys.daybook
                                              (format: $HERE/authorized_keys.daybook.example), then re-run:
                                              bash $HERE/install-daybook.sh
  3. check:                                   systemctl status daybook --no-pager; journalctl -u daybook -n 20 --no-pager
                                              cat /var/lib/daybook/health.json   (rewritten every 10 s)
EOF
if [ "$DRY" = 1 ]; then echo "install-daybook.sh: done (dry run, nothing changed)"; else echo "install-daybook.sh: done"; fi
