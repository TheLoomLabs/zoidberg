# Secrets

A process never holds a secret in its code, config, parameters, outputs or state. It holds a
**reference** that names where the secret lives, and a step resolves it when it needs the
value.

[Secret references](../reference/secret-references.md) lists the forms: `env:GUIDE_UPLOAD_TOKEN` (an
environment variable), `keychain:pgops/admin` (the macOS Keychain, service `pgops`, account `admin`),
`op://Ops/pg-admin/password` (a 1Password item, read with the `op` CLI) and
`vault:secret/pgops/admin#password` (the field `password` of the HashiCorp Vault secret at
`secret/pgops/admin`, read with the `vault` CLI), and `vault-lease:database/creds/app#password`, a
credential that Vault makes for one run ([below](#credentials-made-for-a-run)).

- **Resolve in `Check` or `Apply`**, never when the action is registered or built, so `docs`,
  `--help` and `config show` never ask for Keychain, 1Password or Vault access.
- **Resolve only when you need the value.** The PostgreSQL example's `createUser` step reads the
  new user's password in `Apply` only, so a dry run, or a resume past it, doesn't need one.
- **Keep the value out of everything the run records.** A reference may appear in errors,
  output and state; the value must not. The executors take references, not values, and redact
  them: script steps take `Secrets`, HTTP steps `SecretHeaders`, `SecretRefs` and `OAuth2`,
  SSH clients a `PassphraseRef`, and shell steps `Secrets` and a `Resolver` (`&secret.Local{}`;
  the step gets each as an environment variable of its command, never an argument). A Go step
  that resolves a secret itself must keep it out of its errors and output.
- **A parameter that takes a secret gives a reference, and says so.** Give it
  `Validate: secret.RequireRef`: a value that is not a reference is refused (exit 2, `--dsn: use a
  secret reference ... not the value itself`) and is never shown, so a secret typed into a flag, which
  would be in the shell's history, the run's header, `runs`, the audit log and the run's state,
  never gets there. The reference is what is recorded, and it names the run as any value does. Pass
  it on to the step: `Secrets: map[string]string{"DB_PASS": v["db-pass"]}`.
- **`secret.Local`** resolves all of them and is what steps use when you don't set a
  resolver. Tests pass a `secret.Fake` instead, a map from reference to value (see [Testing a
  process](testing.md#testing-a-process)).
- `Config` on a system is shown by `config show`: put only non-secret settings there.

## Secrets in Vault

A `vault:` reference is `vault:mount/path#field`: the path as `vault kv get` takes it, then `#`
and the name of one field. `vault:secret/pgops/admin#password` is what
`vault kv get -field=password secret/pgops/admin` prints. It works for a KV version 2 mount
(`secret/` in a dev server) and for version 1; write the path without `data/`, which the CLI adds
for version 2. A path that starts with `-` or `/`, ends with `/`, has `//` or a space in it, or a control
character anywhere is refused. Writing the path with `data/` after the mount (the API form, which
policies use) finds no secret; the error says to leave it out. The field must hold a string or a
number: a field that holds an object, a list, `true`, `false` or `null` is refused, not used as
the secret in whatever form the CLI prints it. A secret deleted
with `vault kv delete` is reported as deleted. A `vault:` reference reads a standing secret from KV. For a credential that Vault makes for
the run, such as a database login, see [Credentials made for a run](#credentials-made-for-a-run).

zoidberg runs the `vault` CLI and adds nothing of its own, so Vault's own settings apply:
`VAULT_ADDR`, `VAULT_NAMESPACE`, the TLS variables, and the login, whether from `vault login`
(the token helper's file, `~/.vault-token`) or `VAULT_TOKEN`. The call asks for JSON itself
(`vault kv get -format=json`), so a `VAULT_FORMAT` in your shell changes nothing, and the value is
taken from the JSON exactly, with no newline added or removed and control characters kept.
`VAULT_WRAP_TTL` makes a read fail, because the CLI then returns a wrapping token, not the secret. Like every secret it is kept out of
errors, output, the audit log and plans. The errors that name Vault's answer say so in plain
words: no CLI (`the Vault CLI (vault) is not installed`), a path with no secret, a secret with no
such field, a login Vault doesn't accept (expired or wrong), and access denied. Vault answers a
missing login and a path the policy forbids in the same words, so that error names both.

A dry run or a plan resolves `vault:` references when a step's check needs them, as it does for
`op://` and `keychain:`, so an operator who plans needs a login that can read them.

To set it up for a team, give the people who run the tool one policy that lets them read only the
paths the tool needs, and have each of them log in as usual. For `secret/pgops/*` on a KV version 2
mount that is:

```hcl
path "secret/data/pgops/*" {
  capabilities = ["read"]
}
```

(The policy names the API path, with `data/`; the reference doesn't.) Keep one path per
environment, such as `secret/pgops/prod` and `secret/pgops/staging`, and give each target its
own reference in the targets file, so a policy per path decides who can reach prod.

## Credentials made for a run

A standing password, such as `vault:secret/pgops/admin#password`, lives for months, is shared by everyone who runs
the tool, and is lost for good if it leaks once. Vault can make a credential for one run instead: a database login
that exists only while the run does. A `vault-lease:` reference asks for one:

```text
vault-lease:database/creds/app#username
vault-lease:database/creds/app#password
vault-lease:aws/creds/deploy?ttl=15m#access_key
```

The path is the one `vault read` takes, and what follows `?` are parameters for the request, as `key=value` pairs
joined by `&`, with a value that doesn't start with `@` or is `-` (the `vault` command reads a file or standard input for those) (`?ttl=15m` for an engine that takes a TTL, `?ip=127.0.0.1` for SSH, `?common_name=db.example.com` for PKI). `#`
names one field of the credential. It goes anywhere a `vault:` reference goes: a step's reference, or `secrets` in
the targets file, so prod can name `database/creds/app-prod` and staging `database/creds/app-staging`, and a policy per
role decides who can get which.

What happens:

- **Made when a step first needs it.** A run that never resolves the reference makes no credential. Every reference to the same
  path and parameters in a run is served from that one credential, so `#username` and `#password` are a pair. Another run, or
  the same action run twice, gets its own: two runs at the same time never share one. A composed process, whose
  steps run as one, shares the set of the run that uses it.
- **Revoked when the run ends,** whatever the outcome: it succeeded, failed, a step was declined, a step panicked, or you
  pressed Ctrl-C or sent SIGTERM. The tool runs `vault lease revoke -sync` and waits for Vault, so when the run is over
  the login is gone from the database too. The revoke is not cut short by the signal that stopped the run, and has 30 seconds.
- **Ended by its TTL when the tool dies first.** SIGKILL, a power cut or a closed laptop can't be caught. The lease ends
  at the TTL, and the next run of the same action on the same target **with the same values** finds a note of it and revokes it (below). A run with other values keeps its state in another place and doesn't see the note, so the credential then lives until its TTL: set the TTL with that in mind. Ctrl-\\ (SIGQUIT) is not handled either, and ends the run the same way.
- **A failed revoke is a warning, not a failure.** The run keeps its result and its exit code. The warning names the
  credential, its lease, when it ends by itself, and what Vault said; `runs show` shows `credential-not-revoked`, and the next
  run of the action tries again. A revoke that fails because the credential already ended counts as revoked.

A run that makes a credential says so, and the audit log, `runs show` and the change record say who had what and for
how long: the lease ID, the path and when it ends, never the values. The audit log has the results `credential-made`,
`credential-revoked`, `credential-not-revoked` and `credential-expired` ([Audit log](../reference/audit-log.md)),
and `--output json` has a `credential` event ([JSON events](../reference/json-events.md)). The state file keeps a note
of each live credential (`id`, `path` and `expires`) from before the first step can use it until it is revoked, so
that the next run can find one a crash left. A lease ID lets whoever may revoke it do that, and nothing more; it is not
the credential. The values are kept in memory for the run and are redacted like any secret.

### What the token needs

Two things, and the usual grant has only the first:

```hcl
path "database/creds/app" {
  capabilities = ["read"]
}
path "sys/leases/revoke/database/creds/app/*" {
  capabilities = ["update"]
}
```

A write-style engine (SSH, PKI) needs `update`, not `read`, on the first path; the tool tries the write when the read is refused or answers 405, but only after Vault says the mount is an SSH or PKI one (`vault read sys/internal/ui/mounts/<path>`, which any token may do) and the path is the engine's credentials endpoint with one role: `creds/<role>` on SSH, `issue/<role>` on PKI. Any other path of those mounts, such as `pki/root/generate/internal` or `pki/tidy`, changes the engine, so the reference is refused in plain words. A write to any other path could replace what is stored there, such as a KV secret named by mistake, so for every other mount a refused read is just the error, in plain words. Without the second, Vault answers
403 to the revoke and the credential lives until its TTL. The tool checks this when it makes the credential, with
`vault token capabilities`, and says so before any step uses it, with the line to add. The same warning follows if
the revoke is denied later.

### The database engine

The `database` engine makes a role and drops it when the lease is revoked. Two things about Postgres roles
decide whether the revoke works:

- A role that holds privileges (a `GRANT` in the role's `creation_statements`) or owns an object can't be dropped:
  Vault's own revocation fails with `role ... cannot be dropped because some objects depend on it`. Give the Vault
  role `revocation_statements` that hand the objects on and drop what the role holds:

  ```sh
  vault write database/roles/app db_name=pg default_ttl=1h max_ttl=24h \
    creation_statements="CREATE ROLE \"{{name}}\" WITH LOGIN PASSWORD '{{password}}' VALID UNTIL '{{expiration}}'; GRANT CONNECT ON DATABASE app TO \"{{name}}\";" \
    revocation_statements="REASSIGN OWNED BY \"{{name}}\" TO app_owner; DROP OWNED BY \"{{name}}\"; DROP ROLE IF EXISTS \"{{name}}\";"
  ```

  Without it, a run whose role granted anything ends with `credential-not-revoked`, and the credential lives until its TTL.
- The TTL is the role's `default_ttl`: the database engine takes no `?ttl=` and Vault ignores one, even a malformed one, so set it on the role (`?ttl=` is for engines that take one, such as AWS). Set it a little above the longest run
  you expect. A step that waits for another person (`--confirm-wait`, 15 minutes by default) counts toward it.

### What it doesn't do

- **No renewal.** A run that outlives its lease fails at its next use of the credential, with Vault's own error. A longer
  TTL is the remedy.
- **Only `creds/<role>` of SSH and `issue/<role>` of PKI are written to.** Another engine whose credentials come from a write isn't covered.
- **A fresh run that can't read the earlier state** (a store error, a corrupt file) says so, because it can't then revoke a credential an earlier run left; that one ends at its TTL.
- **What a step says of its own failure or prints doesn't carry the credential's values.** The run takes every value of the credentials made for it out of a step's error (before the history, the events, the webhook and the screen) and out of what the step writes to the run's output, as `[redacted]`; a value split across two writes isn't found. A field whose name says it is a secret (`password`, `secret_key`, `security_token`, `private_key`, `key` and the like) is taken out whatever its length, because a short password is still a password. The fields that only describe a credential (a user name, an IP address, a port, a key type, a certificate), and the values of other fields shorter than 8 characters, are not, because they would be taken out of every text that holds them. A step that sends the password somewhere else, such as a file or a log of its own, is the step's to keep clean.
- **A resumed run makes a new credential.** The old one was revoked when its run ended, or is revoked by the next run
  as a leftover.
- **A dry run, `check` and `plan` can make a credential,** when a step's check resolves the reference, as they do for any
  secret. They revoke it at the end and keep no state, but write the credential's lines to the audit log, as a
  dry run (`dry_run` on its `start` line, `dry-run` as its `end` result), because it was real. A crash in one leaves only the TTL.
- **`--unlock` can break the lock of a run that is still going.** That run's credential is then revoked by the next run of
  the action, and the run that was still going fails at its next use of it.
- **`secret.Local` makes the credential,** through the `vault` CLI and nothing else, with Vault's own settings
  (`VAULT_ADDR`, the login, namespace and TLS variables). A custom `Resolver` that doesn't use it gets no credential.
  Only a `vault-lease:` reference in a run is made this way; outside a run, such as in a webhook's URL, it is refused
  with a message that says so.

### What was run

The database engine was run in the tests, not only described: a Vault 1.21.2 dev server whose PostgreSQL plugin makes
and drops roles on a real PostgreSQL server (embedded-postgres). A step connects as the role Vault made. The tests check
that the role is gone from `pg_roles` and the lease from Vault after a successful run, a failed step, a declined gate, a
cancelled run and a real SIGINT and SIGTERM sent to a running tool; that a role that owns a table gives a real
`not-revoked` and the next run revokes it once the table is gone; and that a killed tool's credential is found and revoked by
the next run. The SSH one-time-password engine and PKI with leases (both write-style, so the tool writes after a read
is refused) were run against a real Vault too, including a token that may make the credential and not revoke it. Not run:
Linux, and the AWS engine or any other against a real service; they use the same code.
