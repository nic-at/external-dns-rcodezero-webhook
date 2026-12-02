# external-dns-rcodezero-webhook

A [webhook provider](https://kubernetes-sigs.github.io/external-dns/latest/docs/tutorials/webhook-provider/)
that lets [external-dns](https://github.com/kubernetes-sigs/external-dns) manage
DNS records in [RcodeZero DNS](https://www.rcodezero.at/) through the
[RcodeZero API v2](https://my.rcodezero.at/openapi/).

It runs as a sidecar container next to external-dns. Tested with external-dns
v0.24.0 (Helm chart 1.24.0).

## Features

- All record types external-dns supports: `A`, `AAAA`, `CNAME`, `TXT`, `MX`,
  `SRV`, `NS`, `PTR`, `NAPTR`, `DNAME` and `TLSA`.
- A `CNAME` on the zone apex is stored as `ALIAS`.
- All changes to a zone are applied in one atomic request.
- Domain filters, dry run, Prometheus metrics.

Only `MASTER` zones are managed. The `SOA` and `NS` records of the zone itself
belong to RcodeZero and are never changed.

## Deployment

The webhook runs as a sidecar of external-dns, installed with the
[external-dns Helm chart](https://kubernetes-sigs.github.io/external-dns/latest/charts/external-dns/).

1. Create an API token in the RcodeZero web interface (*Settings → API*) and
   store it in a secret:

   ```shell
   kubectl create namespace external-dns
   kubectl -n external-dns create secret generic rcodezero --from-literal=api-token=<token>
   ```

2. Take [`deploy/helm/values.yaml`](deploy/helm/values.yaml) as a starting
   point. It adds the webhook as provider and sets the defaults this webhook
   needs. Check them, and adjust the remaining
   [values of the external-dns chart](https://kubernetes-sigs.github.io/external-dns/latest/charts/external-dns/#values)
   to your needs.

3. Install the chart with these values:

   ```shell
   helm upgrade --install external-dns external-dns \
     --repo https://kubernetes-sigs.github.io/external-dns/ \
     --namespace external-dns \
     --values deploy/helm/values.yaml
   ```

4. The values start the webhook with `DRY_RUN=true`: it logs the changes
   external-dns wants to make and applies none of them. Check that they are
   the ones you expect, records to delete in particular:

   ```shell
   kubectl -n external-dns logs deploy/external-dns -c webhook | grep "applying change"
   ```

5. Remove `DRY_RUN` from the values and install the chart again. Only now are
   records changed.

Everything in the values file apart from the `provider` block is plain
external-dns configuration. These settings matter for RcodeZero:

| Setting | Why |
| --- | --- |
| `txtPrefix` | Keep a prefix. Without one, records on the zone apex are created but never updated or deleted again. |
| `DRY_RUN` | Set in the example, so that nothing is changed before you have seen what would be. Remove it after the check. |
| `DOMAIN_FILTER` | Set it to your zones. Without it, the webhook manages every zone of the account. |
| `txt-wildcard-replacement` | Keep it. Without it, one wildcard record makes RcodeZero reject all changes to the zone. A record named like the replacement would be taken over, so do not use a name records have. |
| `txtOwnerId` | Give every external-dns that writes to the same RcodeZero account an ID of its own, or they delete each other's records. |
| `policy` | `sync` lets external-dns delete records, `upsert-only` does not. |
| `managedRecordTypes` | external-dns only manages `A`, `AAAA` and `CNAME` unless more types are listed. |

Good to know:

- If the cluster already runs external-dns with another provider, install a
  second release, for example `external-dns-rcodezero`. One external-dns
  serves one provider.
- Records created by hand are never taken over or overwritten. Leave
  `--provider-cache-time` and `--txt-cache-interval` of external-dns unset, so
  that it always works with the current records.
- For several clusters writing to one zone, see the external-dns guide on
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

- TTLs below 60 seconds are raised to 60.
- `TXT` values may be given with or without quotes. Long values are split,
  non-ASCII bytes are escaped.
- Host names in record data are stored fully qualified and in lower case.
- An `ALIAS` below the zone apex, which external-dns never creates, is shown
  to it as a `CNAME` of someone else, so that it leaves the name alone.
- Disabled records in record sets external-dns owns are enabled again if they
  are wanted and removed if not. Those of others are left alone.

> [!WARNING]
> Do not let the webhook manage a zone together with a zone below it, like
> `example.com` and `sub.example.com` in the same account. Changes to a name
> go to the lowest zone that contains it. If the upper zone still has records
> for names at or below the lower zone, with ownership records of
> external-dns, external-dns takes the records of the same name and type in
> the lower zone for its own and overwrites or deletes them, also those made
> by hand. Before adding a zone below a managed one, remove these records from
> the upper zone, or keep the lower zone out with `EXCLUDE_DOMAINS`. Limiting
> `DOMAIN_FILTER` to the lower zone does not help: the upper zone is still
> read for names below it.

## Metrics

`/metrics` on the health port exposes the Go runtime metrics and

- `rcodezero_api_requests_total{method,code}`
- `rcodezero_api_request_duration_seconds{method}`

## Development

See [CONTRIBUTING.md](CONTRIBUTING.md) for building, testing and releasing.

## License

Licensed under the Apache License, Version 2.0. See [LICENCE](LICENCE).