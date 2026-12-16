#!/usr/bin/env bash
# Renders Substrate's substrate-atelet chart, at the version up.sh installs,
# with deploy/gcp/atelet-values.yaml, and checks that atelet gets GKE's
# registry sign-in helper and runs as the service account up.sh grants read
# access to. Needs helm and network access to ghcr.io, or ATELET_CHART set
# to a local copy of the chart at that version.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
version=$(sed -n 's/^SUBSTRATE_CHART_VERSION=//p' "$here/up.sh")
ksa=$(sed -n 's/^ATELET_KSA=//p' "$here/up.sh")
ns=$(sed -n 's/^ATELET_NAMESPACE=//p' "$here/up.sh")
[[ -n $version && -n $ksa && -n $ns ]] || { echo "FAIL: could not read the Substrate version or atelet's account from up.sh"; exit 1; }
out=$(mktemp); trap 'rm -f "$out"' EXIT
if [[ -n ${ATELET_CHART:-} ]]; then chart=("$ATELET_CHART"); else
  chart=(oci://ghcr.io/kagent-dev/substrate/helm/substrate-atelet --version "$version"); fi
helm template substrate-atelet "${chart[@]}" -n "$ns" -f "$here/atelet-values.yaml" > "$out"
KSA=$ksa python3 - "$out" <<'PY'
import os, sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
ds = [d for d in docs if d["kind"] == "DaemonSet" and d["metadata"]["name"] == "atelet"]
assert len(ds) == 1, "no atelet DaemonSet"
spec = ds[0]["spec"]["template"]["spec"]
assert spec["serviceAccountName"] == os.environ["KSA"], spec["serviceAccountName"]
assert not spec.get("hostNetwork"), "atelet on the host network would sign in as the node, not its own account"
args = [a for c in spec["containers"] for a in c.get("args", [])]
assert any(a.startswith("--image-credential-provider-config=") for a in args), args
paths = {v["name"]: v["hostPath"]["path"] for v in spec["volumes"] if "hostPath" in v}
assert paths.get("image-credential-provider-config") == "/etc/srv/kubernetes/cri_auth_config.yaml", paths
assert paths.get("image-credential-provider-bin") == "/home/kubernetes/bin", paths
mounts = {m["name"]: m for c in spec["containers"] for m in c.get("volumeMounts", [])}
for n in ("image-credential-provider-config", "image-credential-provider-bin"):
    assert mounts[n].get("readOnly"), n + " is not mounted read-only"
print("ok: atelet signs in to private registries as", os.environ["KSA"])
PY
