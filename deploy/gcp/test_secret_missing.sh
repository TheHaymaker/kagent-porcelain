#!/usr/bin/env bash
# Tests up.sh's secret_missing guard (finding H13) with a stand-in kubectl:
# a lost state file must never be regenerated over a live Secret.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin"
# The stand-in prints what FAKE_LIVE says (the go-template's output) and
# exits with FAKE_RC, as kubectl get --ignore-not-found would.
cat > "$tmp/bin/kubectl" <<'K'
#!/usr/bin/env bash
printf '%s' "${FAKE_LIVE:-}"; exit "${FAKE_RC:-0}"
K
chmod +x "$tmp/bin/kubectl"
PATH="$tmp/bin:$PATH"
# up.sh's die exits 1; here it exits 2 so a stop is told apart from a keep.
die() { printf 'die: %s\n' "$*" >&2; exit 2; }
eval "$(sed -n '/^# BEGIN secret_missing$/,/^# END secret_missing$/p' "$here/up.sh")"
declare -F secret_missing >/dev/null || { echo "secret_missing not found in up.sh" >&2; exit 1; }

fails=0
check() { # check NAME WANT(make|keep|stop) [ENV...]
  local name=$1 want=$2 got; shift 2
  local rc=0
  (export "$@"; secret_missing "$tmp/f" kagent workbench-secrets internal-key) 2>/dev/null || rc=$?
  case $rc in 0) got=make ;; 1) got=keep ;; *) got=stop ;; esac
  if [[ $got == "$want" ]]; then echo "ok   $name"; else echo "FAIL $name: want $want, got $got"; fails=1; fi
}

rm -f "$tmp/f"
check "first deploy, nothing live: make it" make FAKE_LIVE= FAKE_RC=0
check "state lost, key live: stop" stop FAKE_LIVE=live FAKE_RC=0
check "state lost, key live, on purpose: make it" make FAKE_LIVE=live FAKE_RC=0 WORKBENCH_NEW_SECRETS=1
check "cluster unreadable: stop" stop FAKE_LIVE= FAKE_RC=1
echo value > "$tmp/f"
check "state present: keep it" keep FAKE_LIVE=live FAKE_RC=0
exit "$fails"
