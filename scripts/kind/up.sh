#!/usr/bin/env bash
# Create the kind cluster used for testing. Works the same on a workstation,
# in a GitHub runner, and inside a Docker sandbox (sbx).
set -euo pipefail

cluster=${KIND_CLUSTER_NAME:-rcodezero}
config="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/cluster.yaml"

if kind get clusters 2>/dev/null | grep -qx "$cluster"; then
  echo "kind cluster '$cluster' already exists"
else
  # The kubelet refuses to start without /dev/kmsg, which some container
  # runtimes (sbx among them) do not provide. Give the node an empty one.
  if [[ ! -e /dev/kmsg ]]; then
    patched=$(mktemp)
    trap 'rm -f "$patched"' EXIT
    cat "$config" - >"$patched" <<'YAML'
    extraMounts:
      - hostPath: /dev/null
        containerPath: /dev/kmsg
YAML
    config=$patched
  fi
  kind create cluster --name "$cluster" --config "$config" --wait 120s
fi

# Inside sbx all egress goes through a TLS-intercepting proxy. kind forwards the
# proxy env vars to its nodes on its own, but containerd in the node also has to
# trust the proxy CA, otherwise every image pull fails with an x509 error.
if [[ -n "${PROXY_CA_CERT_B64:-}" ]]; then
  for node in $(kind get nodes --name "$cluster"); do
    echo "installing sandbox proxy CA in $node"
    printf '%s' "$PROXY_CA_CERT_B64" | base64 -d |
      docker exec -i "$node" sh -c 'cat > /usr/local/share/ca-certificates/sbx-proxy-ca.crt'
    docker exec "$node" sh -c 'update-ca-certificates >/dev/null && systemctl restart containerd'
  done
  kubectl --context "kind-$cluster" wait --for=condition=Ready nodes --all --timeout=120s
fi

kubectl --context "kind-$cluster" get nodes
