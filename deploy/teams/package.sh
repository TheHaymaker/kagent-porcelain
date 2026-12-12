#!/usr/bin/env bash
# Builds the Teams app package (a zip of manifest.json and two icons) from
# the template beside this script. See deploy/teams/README.md.
#
#   TEAMS_APP_ID=<new GUID> BOT_APP_ID=<Azure Bot app id> PUBLIC_HOST=wb.example.com \
#   ORGANISATION="Acme" deploy/teams/package.sh out/workbench-teams.zip
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
out="${1:?usage: package.sh <output.zip>}"
for v in TEAMS_APP_ID BOT_APP_ID PUBLIC_HOST ORGANISATION; do
  [[ -n "${!v:-}" ]] || { echo "set $v" >&2; exit 1; }
done
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
# Only these four variables are substituted; nothing else in the template is.
python3 - "$here/manifest.json" "$work/manifest.json" <<'PY'
import json, os, sys
text = open(sys.argv[1]).read()
for v in ("TEAMS_APP_ID", "BOT_APP_ID", "PUBLIC_HOST", "ORGANISATION"):
    text = text.replace("${" + v + "}", json.dumps(os.environ[v])[1:-1])
json.loads(text)  # still valid JSON
open(sys.argv[2], "w").write(text)
PY
python3 "$here/icons.py" "$work"
mkdir -p "$(dirname "$out")"
(cd "$work" && zip -q -X "$OLDPWD/$out" manifest.json color.png outline.png)
echo "wrote $out"
