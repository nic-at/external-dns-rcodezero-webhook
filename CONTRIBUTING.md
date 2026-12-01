# Contributing

## Requirements

Go 1.27, plus Docker, kind, kubectl and Helm for the e2e tests.

## Building and testing

```shell
make help    # list all targets
make lint    # gofmt and go vet
make test    # unit and provider tests
make e2e     # external-dns with the webhook in a kind cluster
make image   # container image for the local architecture
```

The tests run against the RcodeZero test system
`https://my-test.rcodezero.at`; there is no mock of the API. They need a token
for that system, in the environment or in an `.env` file in the repository
root:

```shell
RCODEZERO_API_TOKEN=<token>
```

Without the token these tests are skipped. In GitHub Actions it comes from the
repository secret `RCODEZERO_API_TOKEN`.

Every test creates a zone of its own, named `extdns-test-<random>.example`,
and deletes it when it is done. Test zones older than two hours are leftovers
of aborted runs and are removed by the next run.

`make e2e` runs both installation paths: external-dns with the webhook on its
own, and next to an external-dns with another provider. See
[`test/e2e`](test/e2e) and [`scripts/e2e/run.sh`](scripts/e2e/run.sh).

## Docker sandbox

The repository can be developed inside a
[Docker sandbox](https://docs.docker.com/ai/sandboxes/) (`sbxenv.yaml`,
`.sbx/`). There all traffic to the outside goes through a TLS-intercepting
proxy, so `make kind-up` installs the CA of that proxy in the kind node and
`make e2e` hands it to the webhook together with the proxy address.

This is only needed and only done inside the sandbox, which the scripts
recognise by `IS_SANDBOX=1` and `PROXY_CA_CERT_B64` (see
[`scripts/sbx.sh`](scripts/sbx.sh)). On a workstation and in GitHub Actions no
CA is installed, and the webhook image itself never contains one.

## Releases

Pushing a tag `vX.Y.Z` builds the multi-arch image
`ghcr.io/nic-at/external-dns-rcodezero-webhook:vX.Y.Z`.
