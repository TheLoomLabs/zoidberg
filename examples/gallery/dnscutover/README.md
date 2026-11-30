# dnscutover: point a DNS record at a new address without a window of the old one

`dnscutover dns record cutover` moves one record to a new IPv4 address the careful way: it lowers the
record's TTL, waits until every cache has the low one, asks you to confirm, changes the record,
checks public resolvers until each answers with the new address, and sets the TTL back.

```sh
dnscutover --target staging-www dns record cutover --new-value 192.0.2.20 --dry-run
dnscutover --target prod-www dns record cutover --new-value 192.0.2.20
```

The run waits as long as the record's normal TTL (an hour by default), so run it where it can stay
open, or stop it and `--resume` it later. The diagram and the steps are in [DOCS.md](DOCS.md); the
targets are in [targets.json](targets.json) (`.invalid` names, the token is a reference).

## The provider is a shape, not a vendor

The action talks to a REST API of one common shape, and says so at the top of
`dns_record_cutover_action.go`:

```
GET   {api}/zones/{zone}/records/{name}  ->  {"value": "192.0.2.10", "ttl": 3600, "modified_at": "..."}
PATCH {api}/zones/{zone}/records/{name}  <-  {"ttl": 60}  or  {"value": "192.0.2.20"}
```

with `Authorization: Bearer <token>`. Yours will differ: change `recordURL`, the `record` type and the
two request bodies, and the tests follow, because their fake provider is a few lines. The token is
a secret reference such as `env:DNS_TOKEN` or `op://vault/item/field`, never the token: the check
refuses a value that isn't a reference, and the run never prints it.

## What each step reads

| Step | Done when | What it can't see |
|---|---|---|
| `check-record` | (only checks, before any question) the record can be read, `--low-ttl` is below `--ttl`, and the record's TTL is not longer than `--ttl`, because the wait is `--ttl` and a record whose caches hold the old address longer would be waited on too briefly and then put back at the shorter TTL: pass `--ttl` as the record's TTL | that the TTL the provider reports is the one resolvers see |
| `confirm-cutover` | a person says yes (asked on every run, in every environment) | |
| `lower-ttl` | the record's TTL is the low one or lower, or the record already has the new value. | a provider that rounds or ignores the TTL it is given |
| `wait-old-ttl` | (only checks, polled) the record's `modified_at` is at least the normal TTL ago, or the record already has the new value | that `modified_at` is the provider's word; a resolver that ignores TTLs and holds an old answer longer |
| `confirm-switch` | a person says yes: this is the moment of the change | |
| `change-record` | the record has the new value | other records for the name (a second A record, an AAAA record) |
| `verify-<resolver>` | (only checks, polled) `dig @resolver +short name A` prints the new address; a CNAME line is not an address | what your users' own resolvers hold; one public resolver per anycast node |
| `raise-ttl` | the record's TTL is the normal one or higher | |

The first two steps count as done once the record has the new value. That is what makes a rerun of a
finished cutover change nothing, and a run resumed after the change not wait a TTL again for nothing.

`ttl` is the record's normal TTL (60 to 86400) and `low-ttl` the one during the cutover (30 to 3600).
The wait is bounded by `ttl` plus fifteen minutes, and each resolver check by two low TTLs plus a
minute, so a stuck cutover fails with a message instead of waiting forever. `resolvers` are IPv4
addresses; the dig is run through the `shell` executor, with each value as its own argument.

## Copy it into your tool

1. Copy `dns_record_cutover_action.go` and `dns_record_cutover_action_test.go` into your tool's folder.
2. In your tool's folder run `zoidberg new dns record cutover`: it registers the action file that is
   already there in `registry.go`.
3. Merge the targets of `targets.json` into your targets file, with your provider's address, zones and
   token reference, and keep `"confirm": true` on prod.
4. Adapt the provider's shape (above), then `go mod tidy && go run . docs > DOCS.md && go test ./... && go run . lint` (the docs first, because your tool's own `TestDocs` holds `DOCS.md` to the steps). `targets_test.go` stays here: it holds this folder's `targets.json` to the action.

The tests run the action's own steps against a simulated provider and resolvers with a clock of their
own, so they keep working after you change it, and they fail if a step's check or apply is made to
do nothing. `dig` must be installed where the tool runs.
