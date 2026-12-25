#!/usr/bin/env bash
# Linux gate: builds daybook's Linux test binaries on Windows and runs them under WSL (Ubuntu), so the Linux-only tests
# (config defaults, deploy example, Linux paths) actually run. Run from Git Bash, from any folder:
#   bash daybook/tools/linux-gate.sh
# WSL distro: Ubuntu-24.04, or the one named in USUALSUSPECTS_WSL_DISTRO. The repository folder is found from this script's own
# location, and its WSL path is asked from WSL (wslpath), so no path is written here.
# Packages that do not exist (yet) are skipped.
# Each package's full test output goes to daybook/bin/linuxtest/log_<pkg>.txt (overwritten every run).
# A package fails on: nonzero test exit, a "--- FAIL", "panic:" or "FAIL" line, or no "PASS" line in its log. No retries.
set -u
export GOTOOLCHAIN=local GOPROXY=off GOFLAGS=-mod=mod
M=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
T=$M/bin/linuxtest
WSL=${SYSTEMROOT:+$(cygpath -u "$SYSTEMROOT")/System32/wsl.exe}
WSL=${WSL:-wsl.exe}
DISTRO=${USUALSUSPECTS_WSL_DISTRO:-Ubuntu-24.04}
WM=$(MSYS_NO_PATHCONV=1 "$WSL" -d "$DISTRO" -- wslpath -a "$(cygpath -m "$M")" 2>/dev/null | tr -d '\0\r')
[ -n "$WM" ] || { echo "WSL path of $M not found: is WSL distro $DISTRO installed? (set USUALSUSPECTS_WSL_DISTRO to use another)"; exit 2; }
W=$WM/bin/linuxtest
mkdir -p "$T"
fail=0
pkgs=". ./sample ./store ./stream ./flight ./mask ./capctl ./cmd/whodunit"
for p in $pkgs; do
  d=${p#./}; [ "$d" = "." ] && d=""
  [ -d "$M/$d" ] || continue
  n=$(echo "$p" | tr -d './'); n=${n:-main}
  GOOS=linux GOARCH=amd64 go -C "$M" test -c -o "$T/t_$n.test" "$p" || { echo "BUILD FAIL $p"; fail=1; }
done
# WSL side runs a script file: passing the commands as a bash -c string through Git Bash lost $? (always 0).
script="$T/run_wsl.sh"
: > "$script"
for p in $pkgs; do
  n=$(echo "$p" | tr -d './'); n=${n:-main}; d=${p#./}; [ "$d" = "." ] && d=""
  [ -d "$M/$d" ] || continue
  rm -f "$T/log_$n.txt"
  echo "cd $WM/$d && echo \"== $n\" && $W/t_$n.test > $W/log_$n.txt 2>&1; echo \"RC $n \$?\"" >> "$script"
done
out=$(MSYS_NO_PATHCONV=1 "$WSL" -d "$DISTRO" -- bash "$W/run_wsl.sh" 2>&1 | tr -d '\0')
for p in $pkgs; do
  n=$(echo "$p" | tr -d './'); n=${n:-main}; d=${p#./}; [ "$d" = "." ] && d=""
  [ -d "$M/$d" ] || continue
  log="$T/log_$n.txt"
  echo "== $n"
  echo "$out" | grep -qx -- "RC $n 0" || { echo "TEST EXIT NOT 0: $n ($(echo "$out" | grep "^RC $n " || echo 'no RC line'))"; fail=1; }
  [ -f "$log" ] || { echo "NO LOG: $log"; fail=1; continue; }
  bad=$(grep -- '--- FAIL\|panic:\|^FAIL' "$log")
  if [ -n "$bad" ]; then echo "$bad" | sed "s/^/  [$n] /"; fail=1; fi
  # A passing test binary always ends with a PASS line; go's testing package can exit 0 mid-run (os.Exit inside a test).
  grep -qx -- 'PASS' "$log" || { echo "  [$n] NO PASS LINE: test binary did not finish"; fail=1; }
  tail -2 "$log"
done
[ $fail = 0 ] && echo "LINUX GATE: PASS" || echo "LINUX GATE: FAIL"
exit $fail
