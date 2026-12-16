#!/usr/bin/env bash
# Tests up.sh's render_agent: its stdout is piped into kubectl apply -f -, so
# it must print only the manifest (a stray log line broke the builder phase
# with "error validating STDIN"), and every skill must come from the skills
# image pinned by digest. Runs skills_pin for real, so it needs the full
# history (actions/checkout fetch-depth: 0); gcloud is a stand-in that says
# the image for this skills commit exists.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$here/../.." && pwd)
NAMESPACE=kagent
REGISTRY=us-central1-docker.pkg.dev/test-project/workbench
REGION=us-central1
fake_digest=sha256:$(printf 'skills' | sha256sum | cut -d' ' -f1)
die() { printf 'die: %s\n' "$*" >&2; exit 2; }
gc() {
  [[ $1 == artifacts && $3 == images && $4 == describe ]] || { echo "unexpected gcloud call: $*" >&2; return 1; }
  echo "described $5" >&2
  echo "$fake_digest"
}
eval "$(sed -n '/^# BEGIN render_agent$/,/^# END render_agent$/p' "$here/up.sh")"
declare -F render_agent >/dev/null || { echo "render_agent not found in up.sh" >&2; exit 1; }

fails=0
err=$(mktemp); trap 'rm -f "$err"' EXIT
for tmpl in "$ROOT"/deploy/agents/*.yaml.tmpl; do
  # A fresh shell each time with nothing looked up yet: the worst case.
  out=$(unset SKILLS_COMMIT SKILLS_IMAGE; render_agent "$tmpl" 2>"$err") || { echo "FAIL $(basename "$tmpl"): render_agent stopped"; cat "$err"; fails=1; continue; }
  if printf '%s' "$out" | WANT="$REGISTRY/workbench-skills@$fake_digest" python3 -c '
import os, sys, yaml
docs = [d for d in yaml.safe_load_all(sys.stdin) if d is not None]
assert docs, "no objects"
for d in docs:
    assert isinstance(d, dict) and d.get("apiVersion") and d.get("kind"), "not a Kubernetes object: %r" % (d,)
    for s in (d.get("spec") or {}).get("skills") or []:
        src = s["source"]
        assert set(src) == {"oci", "path"}, "skill %s: source %r" % (s["name"], src)
        assert src["oci"] == os.environ["WANT"], "skill %s: image %s" % (s["name"], src["oci"])
        assert src["path"] == "skills/" + s["name"], "skill %s: path %s" % (s["name"], src["path"])
'; then
    echo "ok   $(basename "$tmpl")"
  else
    echo "FAIL $(basename "$tmpl"): stdout is not only Kubernetes objects with skills from the image"; fails=1
  fi
done
exit "$fails"
