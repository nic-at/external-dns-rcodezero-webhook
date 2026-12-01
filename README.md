# external-dns-rcodezero-webhook

A [webhook provider](https://kubernetes-sigs.github.io/external-dns/latest/docs/tutorials/webhook-provider/)
that lets [external-dns](https://github.com/kubernetes-sigs/external-dns) manage
DNS records in [RcodeZero DNS](https://www.rcodezero.at/) through the
[RcodeZero API v2](https://my.rcodezero.at/openapi/).

It runs as a sidecar container next to external-dns. Tested with external-dns
v0.24.0 (Helm chart 1.24.0).

## Features

- Manages every record type external-dns supports: `A`, `AAAA`, `CNAME`, `TXT`,
  `MX`, `SRV`, `NS`, `PTR`, `NAPTR`, `DNAME` and `TLSA`. Other types RcodeZero
  accepts (for example `CAA`) are passed through unchanged.
- `ALIAS` records: a `CNAME` on a zone apex is stored as `ALIAS`. RcodeZero
  only allows `ALIAS` on the zone apex, so everywhere else a `CNAME` stays a
  `CNAME`, also with the annotation `external-dns.kubernetes.io/alias: "true"`.
- All changes to a zone are sent in one request, which RcodeZero applies
  atomically.
- Domain filters, dry run, Prometheus metrics.

Only `MASTER` zones are managed. Secondary zones are ignored, and so are the
`SOA` and `NS` records of the zone itself, which RcodeZero maintains: the
webhook never changes or deletes them, and skips such changes with a warning.
`NS` records for subdomains (delegations) are managed as usual.

## Deployment

The webhook is deployed with the
[external-dns Helm chart](https://kubernetes-sigs.github.io/external-dns/latest/charts/external-dns/):
external-dns gets `webhook` as its provider and runs this webhook as a sidecar
container. There is no separate chart for the webhook.

1. Create an API token in the RcodeZero web interface (*Settings → API*).

2. Store the token in a secret in the namespace of external-dns:

   ```shell
   kubectl create namespace external-dns
   kubectl -n external-dns create secret generic rcodezero --from-literal=api-token=<token>
   ```

3. Configure the
   [values of the external-dns chart](https://kubernetes-sigs.github.io/external-dns/latest/charts/external-dns/#values)
   to your needs and add the webhook as provider. The same values, with comments and resource
   limits for the webhook, are in
   [`deploy/helm/values.yaml`](deploy/helm/values.yaml).

   ```yaml
   # values.yaml
   provider:
     name: webhook
     webhook:
       image:
         repository: ghcr.io/nic-at/external-dns-rcodezero-webhook
         tag: v0.1.0
       env:
         - name: RCODEZERO_API_TOKEN
           valueFrom:
             secretKeyRef:
               name: rcodezero
               key: api-token

   policy: sync
   txtPrefix: "%{record_type}._extdns."
   ```

4. Install the chart:

   ```shell
   helm upgrade --install external-dns external-dns \
     --repo https://kubernetes-sigs.github.io/external-dns/ \
     --namespace external-dns \
     --values values.yaml
   ```

Everything apart from the `provider` block is plain external-dns
configuration, described in the
[chart documentation](https://kubernetes-sigs.github.io/external-dns/latest/charts/external-dns/).
The following points matter for this webhook.

**One provider per external-dns.** One external-dns instance serves exactly one
provider. If the cluster already runs external-dns with another provider, the
webhook cannot be added to it: install a second external-dns release under a
name of its own, for example `external-dns-rcodezero`.

**`policy`.** The chart requires one. `sync` lets external-dns delete records,
`upsert-only` does not.

**`txtPrefix`.** With `%{record_type}._extdns.`, external-dns keeps its
ownership record for `www.example.com` (`A`) at `a._extdns.www.example.com`.

> [!WARNING]
> Do not remove the prefix if you have records on the zone apex. With the
> default naming of external-dns, the ownership record of an apex record lies
> outside the zone and is not stored. external-dns then no longer treats the
> apex record as its own and never updates or deletes it. This is why the
> values set a prefix by default. If you change it, keep the form the
> [TXT registry documentation](https://kubernetes-sigs.github.io/external-dns/latest/docs/registry/txt/)
> asks for: with `%{record_type}` and ending in a dot.

**Wildcard records.** Set `txt-wildcard-replacement`. Otherwise external-dns
puts the `*` into the name of the ownership record, which RcodeZero rejects
together with all other changes to the zone:

```yaml
extraArgs:
  txt-wildcard-replacement: wildcard
```

**Record types.** external-dns only manages `A`, `AAAA` and `CNAME` records
unless `managedRecordTypes` lists more, for example
`[A, AAAA, CNAME, TXT, MX, SRV, NS]`.

**Owner ID.** external-dns only updates and deletes records whose ownership
record carries its `txtOwnerId`. The example values set it to `default`, what
external-dns uses when it is not set. If several external-dns instances write
to the same RcodeZero account, give each one an ID of its own, for example the
name of its cluster. Otherwise they take over and delete each other's records.

**Records created by hand.** Every run of external-dns reads the current
records from RcodeZero; neither the webhook nor external-dns caches them. A
record created by hand is therefore never taken over: external-dns skips names
that have records it does not own. If someone creates a record set between
external-dns reading the records and applying its changes, RcodeZero rejects
the creation together with the other changes of that run (the webhook logs
`Failed to apply changes`), and the next run applies them without that
record set. Leave `--provider-cache-time` and `--txt-cache-interval` of external-dns
unset (the default): with a cache external-dns works with records up to that
old, and the window grows accordingly.

**Several clusters on one zone.** If several external-dns instances write to
the same zone, see the external-dns guide on
[multi-cluster shared DNS records](https://kubernetes-sigs.github.io/external-dns/latest/docs/advanced/multi-cluster-shared-records/).

## Configuration

The webhook is configured with environment variables.

| Variable | Default | Description |
| --- | --- | --- |
| `RCODEZERO_API_TOKEN` | | API token. Required, unless `RCODEZERO_API_TOKEN_FILE` is set. |
| `RCODEZERO_API_TOKEN_FILE` | | File to read the API token from. |
| `RCODEZERO_BASE_URL` | `https://my.rcodezero.at` | Base URL of the API. The test system is `https://my-test.rcodezero.at`. |
| `RCODEZERO_API_TIMEOUT` | `30s` | Timeout of one API request. |
| `DOMAIN_FILTER` | | Comma separated list of domains to manage. Empty: all zones. |
| `EXCLUDE_DOMAINS` | | Comma separated list of domains to leave alone. |
| `REGEX_DOMAIN_FILTER` | | Regular expression for names to manage. Replaces `DOMAIN_FILTER`. |
| `REGEX_DOMAIN_FILTER_EXCLUSION` | | Regular expression for names to leave alone. |
| `DEFAULT_TTL` | `300` | TTL in seconds for records without one. |
| `DRY_RUN` | `false` | Log changes instead of applying them. |
| `WEBHOOK_LISTEN_ADDRESS` | `localhost:8888` | Address of the webhook API. It has no authentication, so keep it on localhost. |
| `HEALTH_LISTEN_ADDRESS` | `:8080` | Address serving `/healthz`, `/readyz` and `/metrics`. |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warning` or `error`. |
| `LOG_FORMAT` | `text` | `text` or `json`. |

The domain filter is handed to external-dns, so `domainFilters` of the Helm
chart does not have to repeat it.

## RcodeZero specifics

- The smallest TTL is 60 seconds. Lower TTLs are raised to 60.
- `TXT` values may be given with or without quotes. Values longer than 255
  bytes are split into several strings, non-ASCII bytes are escaped.
- Host names in `CNAME`, `MX`, `NS`, `SRV` and similar records are stored
  fully qualified and in lower case.
- Disabled records are reported to external-dns with the provider specific
  property `rcodezero/disabled`. In record sets of others they are left alone.
  In record sets external-dns owns, the next run enables them again if they
  are wanted and removes them if not.

## Metrics

`/metrics` on the health port exposes the Go runtime metrics and

- `rcodezero_api_requests_total{method,code}`
- `rcodezero_api_request_duration_seconds{method}`

## Development

Go 1.27 is needed, plus Docker, kind, kubectl and Helm for the e2e tests.

```shell
make help    # list all targets
make test    # unit and provider tests
make e2e     # kind cluster + external-dns + webhook, both installation paths, see test/e2e
make image   # container image for the local architecture
```

All tests that touch DNS run against the RcodeZero test system
`https://my-test.rcodezero.at`; there is no mock of the API. They need a token
for that system, in the environment or in an `.env` file in the repository
root:

```shell
RCODEZERO_API_TOKEN=<token>
```

Every test creates a zone of its own, named `extdns-test-<random>.example`,
and deletes it when it is done. Test zones older than two hours are leftovers
of aborted runs and are removed by the next run. Without the token these tests
are skipped.

In GitHub Actions the token comes from the repository secret
`RCODEZERO_API_TOKEN`.

### Releases

Pushing a tag `vX.Y.Z` builds the multi-arch image
`ghcr.io/nic-at/external-dns-rcodezero-webhook:vX.Y.Z`.

## License

Licensed under the Apache License, Version 2.0. See [LICENSE](LICENSE).