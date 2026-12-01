#!/usr/bin/env bash
# Deploy external-dns with the webhook built from this checkout into the kind
# cluster and run the e2e tests against the RcodeZero test system.
#
#   run.sh [scenario...]     default: all scenarios, one after the other
#
# Scenarios, one per installation path of the README:
#   single     external-dns with the webhook is the only external-dns
#   alongside  an external-dns with another provider is already installed, the
#              one with the webhook is a second release next to it. The other
#              provider has a zone of the same name and one of its own.
#
# Needs RCODEZERO_API_TOKEN in the environment or in .env. Every scenario uses
# a zone of its own, which the tests create and delete again.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
cd "$root"
if [[ -f .env ]]; then
  set -a; . ./.env; set +a
fi
: "${RCODEZERO_API_TOKEN:?must be set}"

cluster=${KIND_CLUSTER_NAME:-rcodezero}
context="kind-$cluster"
namespace=external-dns
chart_version=${EXTERNAL_DNS_CHART_VERSION:-1.24.0}
image=external-dns-rcodezero-webhook
tag=e2e-$(date +%s)
chart=(external-dns --repo https://kubernetes-sigs.github.io/external-dns/ --version "$chart_version")
# Release of the external-dns with another provider in the scenario "alongside".
other_release=external-dns
export E2E_KUBE_CONTEXT=$context
export E2E_NAMESPACE=$namespace

scenarios=("$@")
[[ ${#scenarios[@]} -gt 0 ]] || scenarios=(single alongside)
for scenario in "${scenarios[@]}"; do
  case $scenario in
    single|alongside) ;;
    *) echo "unknown scenario: $scenario (single, alongside)" >&2; exit 2 ;;
  esac
done

k() { kubectl --context "$context" "$@"; }

echo "==> building and loading $image:$tag"
make image IMAGE="$image:$tag"
kind load docker-image "$image:$tag" --name "$cluster"

k create namespace "$namespace" --dry-run=client -o yaml | k apply -f -
k -n "$namespace" create secret generic rcodezero \
  --from-literal=api-token="$RCODEZERO_API_TOKEN" --dry-run=client -o yaml | k apply -f -

overrides=$(mktemp)
trap 'rm -f "$overrides"' EXIT

# Inside a Docker sandbox (sbx) the webhook only reaches the API through the
# TLS-intercepting proxy, so it needs the proxy address and has to trust its CA.
if [[ -n "${PROXY_CA_CERT_B64:-}" ]]; then
  ca=$(mktemp)
  printf '%s' "$PROXY_CA_CERT_B64" | base64 -d >"$ca"
  k -n "$namespace" create configmap sbx-proxy-ca --from-file=ca.crt="$ca" --dry-run=client -o yaml | k apply -f -
  rm -f "$ca"
fi

# write_overrides writes what the e2e run changes in the values users are
# pointed to: the image of this checkout, the test system and the test zone.
write_overrides() {
  cat >"$overrides" <<YAML
provider:
  webhook:
    image:
      repository: $image
      tag: $tag
      pullPolicy: Never
    env:
      - name: RCODEZERO_API_TOKEN
        valueFrom:
          secretKeyRef:
            name: rcodezero
            key: api-token
      - name: RCODEZERO_BASE_URL
        value: https://my-test.rcodezero.at
      - name: DOMAIN_FILTER
        value: $E2E_DOMAIN
      - name: LOG_LEVEL
        value: debug
YAML
  if [[ -n "${PROXY_CA_CERT_B64:-}" ]]; then
    cat >>"$overrides" <<YAML
      - name: HTTPS_PROXY
        value: ${HTTPS_PROXY:-${https_proxy:-}}
      - name: SSL_CERT_FILE
        value: /etc/sbx-proxy-ca/ca.crt
    extraVolumeMounts:
      - name: sbx-proxy-ca
        mountPath: /etc/sbx-proxy-ca
        readOnly: true
extraVolumes:
  - name: sbx-proxy-ca
    configMap:
      name: sbx-proxy-ca
YAML
  fi
  cat >>"$overrides" <<YAML
interval: 5s
logLevel: debug
txtOwnerId: $E2E_OWNER
managedRecordTypes: [A, AAAA, CNAME, TXT, MX, SRV, NS]
sources: [service, crd]
# Without it external-dns puts a "*" into the ownership record of a wildcard.
extraArgs:
  txt-wildcard-replacement: wildcard
YAML
}

dump() {
  echo "==> e2e failed, state of the deployment:"
  k -n "$namespace" get pods -o wide || true
  k -n "$namespace" describe pods | tail -n 40 || true
  local deployment
  for deployment in $(k -n "$namespace" get deployments -o name); do
    echo "--- logs of $deployment"
    k -n "$namespace" logs "$deployment" --all-containers --tail=200 || true
  done
}

run_scenario() {
  local scenario=$1 release=external-dns run_id
  run_id=e2e-$(head -c 5 /dev/urandom | od -An -tx1 | tr -d ' \n')
  # The name has to match what internal/testzone accepts as a test zone.
  export E2E_DOMAIN="extdns-test-$run_id.example"
  # Not the default of external-dns, to see that the owner ID of the values is used.
  export E2E_OWNER="cluster-$run_id"
  unset E2E_OTHER_DEPLOYMENT E2E_OTHER_DOMAIN
  echo "==> scenario $scenario: deploying external-dns for $E2E_DOMAIN"

  # Start from a namespace without releases of an earlier scenario or run.
  helm uninstall external-dns external-dns-rcodezero --ignore-not-found --wait \
    --kube-context "$context" --namespace "$namespace"

  if [[ $scenario == alongside ]]; then
    # The external-dns that is "already there". Its provider needs no account
    # and has two zones: one named like the test zone, to see that the two
    # instances do not get into each other's way there, and one only it has.
    release=external-dns-rcodezero
    export E2E_OTHER_DEPLOYMENT=$other_release
    export E2E_OTHER_DOMAIN="other-$run_id.example"
    cat >"$overrides" <<YAML
provider:
  name: inmemory
policy: sync
interval: 5s
sources: [service, crd]
extraArgs:
  - --inmemory-zone=$E2E_DOMAIN
  - --inmemory-zone=$E2E_OTHER_DOMAIN
YAML
    helm upgrade --install "$other_release" "${chart[@]}" \
      --kube-context "$context" --namespace "$namespace" \
      --values "$overrides" \
      --wait --timeout 180s || { dump; exit 1; }
  fi

  # The example values users are pointed to are part of what is tested.
  write_overrides
  helm upgrade --install "$release" "${chart[@]}" \
    --kube-context "$context" --namespace "$namespace" \
    --values deploy/helm/values.yaml --values "$overrides" \
    --wait --timeout 180s || { dump; exit 1; }

  echo "==> scenario $scenario: running e2e tests"
  E2E_DEPLOYMENT=$release go test -tags e2e -count=1 -timeout 15m -v ./test/e2e/... || { dump; exit 1; }

  if [[ $scenario == alongside ]]; then
    echo "==> scenario $scenario: checking the other external-dns"
    k -n "$namespace" rollout status "deployment/$other_release" --timeout 60s || { dump; exit 1; }
    restarts=$(k -n "$namespace" get pods -l "app.kubernetes.io/instance=$other_release" \
      -o jsonpath='{.items[*].status.containerStatuses[*].restartCount}')
    if [[ $restarts != 0 ]]; then
      echo "the other external-dns restarted: $restarts" >&2
      dump; exit 1
    fi
  fi
}

for scenario in "${scenarios[@]}"; do
  run_scenario "$scenario"
done
