# billing-stub

A deployable stand-in for the M360 billing API, driven by a deterministic scenario file. It serves the
same reads as `internal/testing/billingstub` over HTTPS with a self-signed CA, so a lab or demo
deployment can run the real M360 adapter against scripted wallet states without a provider, credentials
or a live tenant. It serves reads only: every write is rejected with `405` and recorded.

## Build and run

```sh
go build -o billing-stub ./cmd/billing-stub
./billing-stub -listen 0.0.0.0:8443 -host billing-stub.example.com \
  -scenario cmd/billing-stub/testdata/scenario.json
```

| Flag        | Default       | Meaning                                                              |
|-------------|---------------|----------------------------------------------------------------------|
| `-listen`   | `0.0.0.0:8443`| Address to serve on.                                                  |
| `-host`     | `localhost`   | DNS name or IP the TLS certificate names, as the client sees it.      |
| `-scenario` | —             | Path to a scenario JSON file. Required.                               |
| `-cert`     | —             | PEM server certificate to serve with, with `-key`. When given, the    |
|             |               | stub does not generate its own CA, so a restart cannot rotate the CA  |
|             |               | its callers trust.                                                    |
| `-key`      | —             | PEM private key of `-cert`.                                           |

Without `-cert`/`-key` the process prints the CA in PEM, the served URL and the environment the
fulfillment-service gRPC server needs, then blocks until `SIGINT`/`SIGTERM`. Save the CA to the
file named by `OSAC_BILLING_CA_FILE`; the credential file may hold any non-empty bearer token.
With `-cert`/`-key` the caller already holds the matching CA.

## Scenario

The file is the JSON form of `billingfake.Scenario` (`internal/testing/billingfake`). Unknown fields are
rejected, so a typo fails at startup instead of silently scripting nothing.

```json
{
  "accounts": [
    {
      "id": "acc-funded",
      "name": "Funded tenant",
      "state": "ACTIVE",
      "rawStatus": "Active",
      "approvalStatus": "Approved",
      "wallet": {
        "id": "wal-funded",
        "fundingMode": "PREPAID_WALLET",
        "balance": "1250.00",
        "currency": "USD",
        "state": "FUNDED"
      }
    }
  ]
}
```

`wallet` scripts one account's spend status. An account without one has no wallet and a spend-status
read fails `NOT_FOUND`. `balance` and `ceiling` are decimal text; `percentage` is the provider-reported
remaining percentage and may be empty; `state` is `FUNDED`, `LOW`, `DEPLETED` or `UNKNOWN`.
`testdata/scenario.json` covers all four states and one service with a rate card.

### Unsupported provider

`spendStatusUnsupported` scripts a provider without wallet reads: the capability is absent and
`GetSpendStatus` yields `UNSUPPORTED`, never a balance.

```json
{
  "spendStatusUnsupported": true,
  "accounts": []
}
```

### Scripted failures

`failures` scripts a classified failure per adapter method name, for example
`{"GetSpendStatus": {"reason": "UNAVAILABLE", "times": 2}}`. `times` counts HTTP attempts at the
stub, not adapter calls: the M360 client retries a retryable failure, so one scripted failure is
absorbed and never surfaces through the adapter. Script `times` above the client's retry count, or
a non-retryable reason such as `UNAUTHORIZED`, to surface a single failure. `0` means every
attempt fails.

## Limits of the M360 wire shape

The stub serves M360's documented wallet object, which is prepaid and carries `Balance`,
`AvailableBalance`, `Classification` and a currency name. It therefore cannot express a postpaid
budget, a ceiling or a provider percentage: a wallet scripted as `POSTPAID_BUDGET` is served as a
prepaid wallet, and `ceiling`/`percentage` are ignored. Use the in-process `billingfake` for those
fields. The wallet shape itself is unverified until the gated live-tenant contract test in
`internal/billing/m360/wallet_test.go` runs against a real M360 tenant.
