#!/usr/bin/env bash
# Tests how up.sh's network-policy phase reads the cluster (np_state): it
# must change nothing on Autopilot, Dataplane V2 or an enforced cluster, and
# tell an enabled add-on ({}) from a disabled one ({disabled: true}).
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
eval "$(sed -n '/^# BEGIN np_state$/,/^# END np_state$/p' "$here/up.sh")"
declare -F np_state np_nodes_done >/dev/null || { echo "np_state or np_nodes_done not found in up.sh" >&2; exit 1; }
eval "$(sed -n '/^# BEGIN setup_browser_cluster_ranges$/,/^# END setup_browser_cluster_ranges$/p' "$here/up.sh")"
declare -F setup_browser_cluster_ranges >/dev/null || { echo "setup_browser_cluster_ranges not found in up.sh" >&2; exit 1; }
eval "$(sed -n '/^# BEGIN setup_browser_dns_address$/,/^# END setup_browser_dns_address$/p' "$here/up.sh")"
declare -F setup_browser_dns_address >/dev/null || { echo "setup_browser_dns_address not found in up.sh" >&2; exit 1; }

fails=0
check() { # check NAME WANT JSON
  local got
  got=$(np_state <<<"$3")
  if [[ $got == "$2" ]]; then echo "ok   $1"; else echo "FAIL $1: want $2, got $got"; fails=1; fi
}
check "new Standard cluster, nothing set" off '{"addonsConfig": {"httpLoadBalancing": {}}}'
check "add-on disabled" off '{"addonsConfig": {"networkPolicyConfig": {"disabled": true}}}'
check "add-on on, nodes not yet" addon-only '{"addonsConfig": {"networkPolicyConfig": {}}}'
check "add-on and enforcement on" enforced '{"addonsConfig": {"networkPolicyConfig": {}}, "networkPolicy": {"enabled": true, "provider": "CALICO"}}'
check "enforcement without add-on" nodes-only '{"addonsConfig": {"networkPolicyConfig": {"disabled": true}}, "networkPolicy": {"enabled": true}}'
check "Dataplane V2" dataplane-v2 '{"networkConfig": {"datapathProvider": "ADVANCED_DATAPATH"}, "addonsConfig": {"networkPolicyConfig": {"disabled": true}}}'
check "legacy datapath named" off '{"networkConfig": {"datapathProvider": "LEGACY_DATAPATH"}}'
check "Autopilot" autopilot '{"autopilot": {"enabled": true}, "networkConfig": {"datapathProvider": "ADVANCED_DATAPATH"}}'

done_check() { # done_check NAME WANT(done|wait) ARGS...
  local name=$1 want=$2 got=wait; shift 2
  np_nodes_done "$@" && got=done
  if [[ $got == "$want" ]]; then echo "ok   $name"; else echo "FAIL $name: want $want, got $got"; fails=1; fi
}
done_check "every node runs Calico" done yes 3 3
done_check "one node left" wait yes 3 2
done_check "no nodes listed" wait yes 0 0
done_check "Calico gone from every node" done no 3 0
done_check "Calico still on one node" wait no 3 1

# The setup egress proxy's extra blocked ranges: the API server's addresses
# (public too) and the pod and service ranges, IPv4, each once.
ranges_check() { # ranges_check NAME WANT JSON
  local got
  got=$(setup_browser_cluster_ranges <<<"$3" 2>/dev/null) || got=error
  if [[ $got == "$2" ]]; then echo "ok   $1"; else echo "FAIL $1: want $2, got $got"; fails=1; fi
}
ranges_check "public endpoint and default ranges" '"34.70.1.2/32","10.84.0.0/14","34.118.224.0/20"' \
  '{"endpoint": "34.70.1.2", "clusterIpv4Cidr": "10.84.0.0/14", "servicesIpv4Cidr": "34.118.224.0/20", "ipAllocationPolicy": {"clusterIpv4CidrBlock": "10.84.0.0/14", "servicesIpv4CidrBlock": "34.118.224.0/20"}}'
ranges_check "private cluster with both endpoints" '"172.16.0.2/32","35.1.2.3/32","10.0.0.0/14","172.16.0.0/28"' \
  '{"endpoint": "172.16.0.2", "privateClusterConfig": {"privateEndpoint": "172.16.0.2", "publicEndpoint": "35.1.2.3", "masterIpv4CidrBlock": "172.16.0.0/28"}, "clusterIpv4Cidr": "10.0.0.0/14"}'
ranges_check "newer endpoint settings" '"10.1.0.5/32","34.9.9.9/32"' \
  '{"controlPlaneEndpointsConfig": {"ipEndpointsConfig": {"publicEndpoint": "34.9.9.9", "privateEndpoint": "10.1.0.5"}}}'
ranges_check "no API server address" error '{"clusterIpv4Cidr": "10.0.0.0/14"}'

# kube-dns's Service IP for the egress proxy's DNS rule (NodeLocal DNSCache
# answers on it with no DNAT to the kube-dns pods).
dns_check() { # dns_check NAME WANT INPUT
  local got
  got=$(setup_browser_dns_address <<<"$3" 2>/dev/null) || got=error
  if [[ $got == "$2" ]]; then echo "ok   $1"; else echo "FAIL $1: want $2, got $got"; fails=1; fi
}
dns_check "GKE default service range" '"34.118.224.10/32"' '34.118.224.10'
dns_check "trailing newline" '"10.96.0.10/32"' $'10.96.0.10\n'
dns_check "no Service IP" error ''
dns_check "headless" error 'None'
dns_check "IPv6" error 'fd00::a'
exit "$fails"
