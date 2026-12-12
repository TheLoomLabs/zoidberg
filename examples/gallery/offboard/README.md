# offboard: take an employee's access away, in the order that matters

`offboard employee account offboard` looks the employee up at the identity provider and shows who the
account is, asks you to confirm (a second person, on prod), then suspends the account, ends its
sessions, deactivates their account in a SaaS app and removes them from a GitHub organization. A person
collects the laptop and hands over the files, which no API does.

```sh
offboard --target staging employee account offboard --employee jo.smith@example.invalid --github-login josmith --dry-run
offboard --target prod employee account offboard --employee jo.smith@example.invalid --github-login josmith
```

The diagram and the steps are in [DOCS.md](DOCS.md); the targets are in [targets.json](targets.json)
(`.invalid` names, the tokens are references). `--employee` is the user name at the identity provider,
and exactly one account may have it. `--github-login` is left out for someone with no GitHub login in the
organization.

## The providers are shapes, not vendors

The identity provider and the SaaS app are spoken to in SCIM 2.0 (RFC 7644), a standard that most of them
offer, so those two calls are the ones your provider documents. The two that are not SCIM are written as
the shapes they take, at the top of `employee_account_offboard_action.go`:

```
GET   {scim-url}/Users?filter=userName eq "jo.smith@example.invalid"   ->  {"totalResults": 1, "Resources": [{"id": ..., "active": true, ...}]}
PATCH {scim-url}/Users/{id}  <-  {"schemas": ["urn:ietf:params:scim:api:messages:2.0:PatchOp"], "Operations": [{"op": "replace", "path": "active", "value": false}]}

GET    {idp-api}/users/{id}/sessions  ->  {"sessions": [...]}      (the sessions)
DELETE {idp-api}/users/{id}/sessions  ->  204

GET    {github-api}/orgs/{org}/memberships/{login}  ->  {"state": "active" or "pending"}, 404 for none   (GitHub's REST API)
DELETE {github-api}/orgs/{org}/memberships/{login}  ->  204   (removes a member, or cancels an invitation)
```

each with `Authorization: Bearer <token>`, the token a secret reference such as `env:IDP_TOKEN`, never the
token: the check refuses a value that isn't a reference, and the run never prints it. **The sessions call
is the one to adapt**: Okta and Entra each have their own call for ending a person's sessions, and neither
can list them the way the shape does, so change `sessionsOf` and its two requests to your provider's, and
the tests follow, because their fake provider is a few lines.

## What each step reads

| Step | Done when | What it can't see |
|---|---|---|
| `find-employee` | (only checks, before any question) exactly one account at the identity provider has the user name, and the run shows its name, email, manager and status; none, several, or an answer that isn't for that user name fails the run here | whether it is the person you mean: only a person can say so, which is what the question is for |
| `confirm-offboarding` | a person says yes (asked on every run; on prod a second person, see below) | |
| `suspend-account` | the account's `active` is false | whether the provider also kept the account's sessions and tokens: the next step is for those |
| `end-sessions` | the provider lists no session of the account | a token that doesn't go through the provider (a personal access token, a long-lived app password) |
| `deactivate-saas-account` | the SaaS app has no account with the user name, or its account's `active` is false | accounts under another user name; a provider that deactivates and then provisions the account active again |
| `remove-from-github` | the login is neither a member of the organization nor invited to it (always, with no `--github-login`); any answer but 200 or 404, and any state but `active` or `pending`, fails the step | the person's personal access tokens and SSH keys, which stop working for the organization with the membership but stay on their account; repositories and forks they own |
| `hand-over-equipment-and-files` | never: a person is asked on every run | whether you did it |

After each change the step reads the same thing again, and a provider that answers "ok" and changes nothing fails the step (`reading it back shows it did not happen`) instead of being reported as applied, so nothing later is built on it.

A rerun of a finished offboarding changes nothing: the lookup shows the account as suspended, each step
finds its work done, and only the question and the person's step are asked again. A SaaS app that is
provisioned from the identity provider may have deactivated the account already when it was suspended; the
step then finds it done.

## The order, and what can be undone

Suspending comes first because nothing else holds while the person can sign in again; ending the sessions
comes next because a suspended account's open sessions would otherwise run until they expire. The accounts that
don't go through the identity provider come last. A step that fails stops the run, so a failed suspension
cuts nothing else, and `--resume` finishes the rest without doing anything twice.

- **Undone by `--revert`:** the suspension (`reactivate-account`) and the SaaS deactivation
  (`reactivate-saas-account`), for the wrong person caught early. That gives back the sign-in and the account,
  and nothing else.
- **Not undone, and the revert says so** (`not-undone`, exit code 1): ending the sessions, and removing the
  GitHub member. GitHub can invite the person again, but not give back their teams or the access they had.
  The process doesn't build an undo the provider can't honour.
- **A revert is not handed to a second person.** `--revert` doesn't hand steps off, so whoever runs it confirms
  it alone, and can reactivate the accounts of someone who has left. To limit who can, give prod a `run` rule
  for this action (see [a grant](../../../docs/reference/targets-file.md#a-grant)).
- **Not part of it:** deleting accounts or data, reclaiming licences and forwarding email.

## The second person

The prod target asks the person running the process first (`"confirm": true`), then hands the question to
someone else by a rule of the target:

```json
"rules": {"confirm": [
  {"actions": ["employee account offboard"], "steps": ["confirm-offboarding"], "groups": ["hr"], "other": true}
]}
```

so a person in the group `hr` who is not the person running it confirms it, from their own terminal, with
`runs confirm RUN confirm-offboarding` (see [A step another person confirms](../../../docs/guides/second-person.md)).
Staging has no rule, so one person can try the whole process. `targets_test.go` checks that the rule names a step
the action has: a misspelled step would hand nothing off.

**What the other person sees** is the question: the user name, and what will be done. The name, email and
manager the lookup shows are printed to the person running the process, and not recorded for the confirmer,
so the person running it says who it is, and the user name in the question is what is confirmed.

## What you need

- A token for the identity provider's SCIM service and for its sessions API, a SCIM token for the SaaS app,
  and a GitHub token that can remove members of the organization (an organization owner's), each a reference.
- A SaaS app that has SCIM 2.0 and the same user names as the identity provider.
- The group in the confirm rule, and its members, in the targets file's own terms (see [the targets file](../../../docs/reference/targets-file.md#a-confirm-rule)).

## Copy it into your tool

1. Copy `employee_account_offboard_action.go` and `employee_account_offboard_action_test.go` into your tool's folder.
2. In your tool's folder run `zoidberg new employee account offboard`: it registers the action file that is
   already there in `registry.go`.
3. Merge the targets of `targets.json` into your targets file (`$XDG_CONFIG_HOME/<tool>/targets.json`, or the file `--config` names; see [the targets file](../../../docs/reference/targets-file.md)), with your providers' addresses, organization and
   token references, and keep `"confirm": true` and the rule on prod.
4. `go mod tidy && go run . docs > DOCS.md && go test ./... && go run . lint`: the docs first, because
   your tool's own `TestDocs` holds `DOCS.md` to the steps. `targets_test.go` stays here: it holds this
   folder's `targets.json` to the action.

Change the steps to your providers: another SaaS app is another `deactivate-…` step with its own `--saas-url`, and
a person's step can become several. The tests run the action's own steps against a simulated identity
provider, SaaS app and GitHub, so they keep working after you change it, and they fail if a step's check or
apply is made to do nothing.

## What is not proved

Everything ran against fakes: no real identity provider, SaaS app or GitHub organization, and no real SCIM
service, whose filters and `active` handling differ in small ways between providers (the action refuses an
answer for another user name, and a user with no `active` flag, rather than guess). The sessions call is the
shape above and none provider's. The second person's confirmation was not run here, only the rule's shape
is checked; `runs confirm` is exercised by zoidberg's own tests.
What GitHub answers to a token that isn't an organization owner's, or to an organization name that doesn't exist, was not run: only a faked 403 is refused. A 404 reads as "no membership", so check the organization name and the token's owner before the first real run.
