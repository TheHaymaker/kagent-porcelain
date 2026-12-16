#!/usr/bin/env bash
# Tests that up.sh's render_agent prints only the manifest on stdout. Its
# output is piped into kubectl apply -f -, so a stray log line there breaks
# the builder phase ("error validating STDIN"). Runs skills_pin for real, so
# it needs the full history (actions/checkout fetch-depth: 0).
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$here/../.." && pwd)
NAMESPACE=kagent
die() { printf 'die: %s\n' "$*" >&2; exit 2; }
eval "$(sed -n '/^# BEGIN render_agent$/,/^# END render_agent$/p' "$here/up.sh")"
declare -F render_agent >/dev/null || { echo "render_agent not found in up.sh" >&2; exit 1; }

fails=0
for tmpl in "$ROOT"/deploy/agents/*.yaml.tmpl; do
  # A fresh shell each time, as in up.sh's pipelines: skills_pin runs again.
  out=$(unset SKILLS_COMMIT; render_agent "$tmpl" 2>/dev/null)
  if printf '%s' "$out" | python3 -c '
import sys, yaml
docs = [d for d in yaml.safe_load_all(sys.stdin) if d is not None]
assert docs, "no objects"
for d in docs:
    assert isinstance(d, dict) and d.get("apiVersion") and d.get("kind"), "not a Kubernetes object: %r" % (d,)
'; then
    echo "ok   $(basename "$tmpl")"
  else
    echo "FAIL $(basename "$tmpl"): stdout is not only Kubernetes objects"; fails=1
  fi
done
exit "$fails"
