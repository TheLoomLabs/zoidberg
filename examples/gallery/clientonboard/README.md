# clientonboard: set up what a new client needs, from one template

`clientonboard client account onboard` makes a new client's resources: a PostgreSQL role and database, a
folder on the file server and a DNS name. It then waits for a person to merge the client's entry in the
config repository, and ends with the welcome, which only a person can send.

```sh
clientonboard --target staging client account onboard --client acme-corp --dry-run
clientonboard --target prod client account onboard --client acme-corp
```

The diagram and the steps are in [DOCS.md](DOCS.md); the targets are in [targets.json](targets.json)
(`.invalid` names, the tokens and the password are references). Every resource's name comes from
`--client` by one function, `namesFor`: `acme-corp` gives the role and database `client_acme_corp`, the
folder `<clients-dir>/acme-corp`, the DNS name `acme-corp` and the config file `acme-corp.yaml`. Change
that function to change the template.

## What each step reads

| Step | Done when | What it can't see |
|---|---|---|
| `check-names` | (only checks, before any question) each of the role, the database, the folder and the DNS name is missing or is this client's; otherwise the run fails here | see "What is marked" below |
| `confirm-onboarding` | a person says yes (asked on every run, in every environment) | |
| `create-role` | the role exists and its comment is `client:<client>` | |
| `grant-role-to-admin` | `admin-user` can `SET ROLE` to the client's role (`pg_auth_members.set_option`) | |
| `create-database` | the database exists and the client's role owns it | |
| `create-folder` | the folder exists on the file server and its `.client` file says `client:<client>` (read with `sudo -n`) | the folder's owner and mode after someone changed them |
| `create-dns-record` | the record exists and points at `address`; one that points elsewhere is an error | other record types for the name |
| `add-to-config-repo` | (a person's step) the config repository serves `<client>.yaml`: skipped when it does. Otherwise a person opens the pull request and merges it, and answers yes | what the file says |
| `welcome-the-client` | never: a person is asked on every run | whether you did it |

## What is marked

Each resource this process makes says it is this client's, so a rerun finds its own and passes, and a
role, database or folder that is there and isn't this client's (another client's, or made by hand or by another
tool under the same name) is refused instead of quietly handing the new client someone else's database and folder.
`--client` can't hold `_`, so two client names never come out the same, but the names the process derives can
meet things it didn't make:

- the role carries a comment, `client:acme-corp`, written in the same statement that creates it;
- the database is owned by that role, and the owner is the mark;
- the folder holds a file `.client` with the same text: it is built beside the folder, mark included, and moved into place in one command, so a failed write leaves no folder without its mark (`mv -T` is GNU: adapt it on another system);
- **a DNS record can't carry a mark.** `check-names` accepts a record that points at the address and refuses
  one that points elsewhere; two clients on one address can't be told apart, and the README for your
  provider is where a naming rule has to be written down.

The role can't log in: nobody can sign in as it. Grant it to the client's users with the
PostgreSQL example, or create them as you do now.

## What you need

- A PostgreSQL 16 or later user (`admin-user`) with `CREATEROLE` and `CREATEDB`, whose password is a reference.
  Since PostgreSQL 16 a `CREATEROLE` user gets only `ADMIN` on a role it creates, and `CREATE DATABASE ... OWNER`
  needs the right to `SET ROLE` to the owner, so `grant-role-to-admin` runs `GRANT <role> TO CURRENT_USER WITH INHERIT FALSE, SET TRUE`.
  **It leaves the admin a member of every client role it onboards**, with the right to become it (`SET ROLE`) but
  not to use its privileges without doing so (`INHERIT FALSE`: PostgreSQL's default would let the admin read every
  client's tables). Revoke it (`REVOKE <role> FROM <admin>`) when you don't want even that, after the database exists.
- An ssh user (`user`) on the file server that can run `sudo -n` for `test`, `sh` and `cat` (and `mktemp`, `chmod`, `chgrp`, `mv` and `rm` in the folder's command).
- A DNS provider and a config repository of the shape in the action file, each with a token.

## Copy it into your tool

1. Copy `client_account_onboard_action.go` and `client_account_onboard_action_test.go` into your tool's folder.
2. In your tool's folder run `zoidberg new client account onboard`: it registers the action file that is
   already there in `registry.go`.
3. Merge the targets of `targets.json` into your targets file, with your hosts, zone and references, and
   keep `"confirm": true` on prod.
4. `go mod tidy && go run . docs > DOCS.md && go test ./... && go run . lint`: the docs first, because
   your tool's own `TestDocs` holds `DOCS.md` to the steps. `targets_test.go` stays here: it holds this
   folder's `targets.json` to the action.

The action imports `sqlexec`, which brings the PostgreSQL driver into your tool. Change `namesFor` and
the steps to your template: a storage bucket in place of the folder, another record type, a ticket in
place of the config repository. The tests run the action's own steps against a simulated server, file
server, DNS provider and repository, so they keep working after you change it, and they fail if a step's
check or apply is made to do nothing. The simulator doesn't run the shell text of the folder command: a
test asserts its text, and a real host is for you to try on staging first (`--dry-run` runs only the
checks).

## What is not proved

Everything ran against fakes: no real PostgreSQL (the `shobj_description` and ownership queries are
read from the catalog), file server, DNS provider or repository.
