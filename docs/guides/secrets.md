# Secrets

A process never holds a secret in its code, config, parameters, outputs or state. It holds a
**reference** that names where the secret lives, and a step resolves it when it needs the
value:

| Reference | Where the secret lives |
|---|---|
| `env:GUIDE_UPLOAD_TOKEN` | the environment variable `GUIDE_UPLOAD_TOKEN` |
| `keychain:pgops/admin` | the macOS Keychain item with service `pgops`, account `admin` |
| `op://Ops/pg-admin/password` | a 1Password item, read with the `op` CLI |
| `vault:secret/pgops/admin#password` | the field `password` of the HashiCorp Vault secret at `secret/pgops/admin`, read with the `vault` CLI |

- **Resolve in `Check` or `Apply`**, never when the action is registered or built, so `docs`,
  `--help` and `config show` never ask for Keychain, 1Password or Vault access.
- **Resolve only when you need the value.** The PostgreSQL example's `createUser` step reads the
  new user's password in `Apply` only, so a dry run, or a resume past it, doesn't need one.
- **Keep the value out of everything the run records.** A reference may appear in errors,
  output and state; the value must not. The executors take references, not values, and redact
  them: script steps take `Secrets`, HTTP steps `SecretHeaders`, `SecretRefs` and `OAuth2`,
  SSH clients a `PassphraseRef`. A Go step that resolves a secret itself must keep it out of
  its errors and output.
- **`secret.Local`** resolves all four kinds and is what steps use when you don't set a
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
with `vault kv delete` is reported as deleted. Other engines (database, AWS, transit) aren't covered, only KV.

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
