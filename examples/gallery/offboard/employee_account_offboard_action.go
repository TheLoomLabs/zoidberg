package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/httpexec"
	"github.com/TheLoomLabs/zoidberg/secret"
)

// zoidberg:action employee account offboard

// The identity provider and the SaaS app speak SCIM 2.0 (RFC 7644), which is a
// standard, so those calls are the ones your providers document:
//
//	GET   {scim-url}/Users?filter=userName eq "jo.smith@example.invalid"  ->  {"totalResults": 1, "Resources": [{"id": "u-1", "userName": "...", "displayName": "...", "active": true, "emails": [...], "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User": {"manager": {"displayName": "..."}}}]}
//	PATCH {scim-url}/Users/{id}  <-  {"schemas": ["urn:ietf:params:scim:api:messages:2.0:PatchOp"], "Operations": [{"op": "replace", "path": "active", "value": false}]}
//
// Ending a person's sessions and removing a member from a GitHub organization
// are not SCIM. Ending sessions is of one common shape, which you adapt to
// your provider (Okta and Entra each have their own call for it):
//
//	GET    {idp-api}/users/{id}/sessions  ->  {"sessions": [{"id": "s-1"}]}
//	DELETE {idp-api}/users/{id}/sessions  ->  204
//
// and the GitHub organization is GitHub's REST API (api.github.com, or an
// enterprise server's /api/v3):
//
//	GET    {github-api}/orgs/{org}/memberships/{login}  ->  {"state": "active" or "pending"}, 404 for none
//	DELETE {github-api}/orgs/{org}/memberships/{login}  ->  204
//
// each with "Authorization: Bearer <token>", the token being a secret reference.

// The things a test replaces, and restores with t.Cleanup, so it runs this
// action's own steps with no network: the HTTP client (nil is the real one)
// and the secrets resolver.
var (
	httpClient httpexec.Executor

	secrets secret.Resolver = &secret.Local{}
)

const (
	scimPatchOp    = "urn:ietf:params:scim:api:messages:2.0:PatchOp"
	scimMedia      = "application/scim+json"
	scimEnterprise = "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"
)

// employeeAccountOffboard takes a person's access away, in the order that
// matters: the account that signs them in, then what that account already
// opened, then the accounts that don't sign in through it.
func employeeAccountOffboard() cli.Action {
	return cli.Action{
		Name:  "offboard",
		Short: "Look up an employee at the identity provider, and after a confirmation suspend the account, end its sessions, deactivate its SaaS account and remove it from the GitHub organization; a person collects the equipment and hands over the files",
		Params: []cli.Param{
			{Name: "employee", Usage: "the employee's user name at the identity provider, such as jo.smith@example.invalid; exactly one account must have it", Required: true, Validate: checkEmployee},
			{Name: "github-login", Usage: "the employee's GitHub login; leave it out when they have none in the organization", Validate: checkLogin},
			{Name: "scim-url", Usage: "the identity provider's SCIM 2.0 address, such as https://idp.example.invalid/scim/v2; from the target", Required: true, Validate: checkAPI},
			{Name: "idp-api", Usage: "the identity provider's API address for sessions, such as https://idp.example.invalid/api/v1; from the target", Required: true, Validate: checkAPI},
			{Name: "idp-token", Usage: "a secret reference to the identity provider's token, such as env:IDP_TOKEN; from the target", Required: true, Validate: secret.RequireRef},
			{Name: "saas-url", Usage: "the SaaS app's SCIM 2.0 address, such as https://chat.example.invalid/scim/v2; from the target", Required: true, Validate: checkAPI},
			{Name: "saas-token", Usage: "a secret reference to the SaaS app's SCIM token; from the target", Required: true, Validate: secret.RequireRef},
			{Name: "github-api", Usage: "the GitHub API address, such as https://github.example.invalid/api/v3; from the target", Required: true, Validate: checkAPI},
			{Name: "github-org", Usage: "the GitHub organization; from the target", Required: true, Validate: checkOrg},
			{Name: "github-token", Usage: "a secret reference to a GitHub token that can remove members of the organization; from the target", Required: true, Validate: secret.RequireRef},
		},
		Examples: []cli.Example{
			{Args: "--target staging --employee jo.smith@example.invalid --github-login josmith --dry-run", Text: "Look the employee up and see which steps would change something on staging, changing nothing"},
			{Args: "--target prod --employee jo.smith@example.invalid --github-login josmith", Text: "Offboard Jo Smith on prod: a second person from hr confirms, then access is cut"},
		},
		Build: func(v cli.Values) ([]engine.Step, error) {
			idp := scim{base: v["scim-url"], token: v["idp-token"]}
			saas := scim{base: v["saas-url"], token: v["saas-token"]}
			sessions := sessionsOf{api: v["idp-api"], token: v["idp-token"]}
			gh := githubMember{api: v["github-api"], org: v["github-org"], login: v["github-login"], token: v["github-token"]}
			who := v["employee"]

			// The account at the identity provider, read each time, so a step
			// sees what is there now and not what an earlier step saw.
			one := func(ctx context.Context) (scimUser, error) { return idp.theOne(ctx, who) }

			return []engine.Step{
				// Only a check, before any question or change. It shows who the
				// name is, so the person who confirms answers about a real,
				// named account, and refuses a name that matches nothing or
				// more than one.
				&funcStep{
					name: "find-employee",
					doc: "check: exactly one account at the identity provider has the user name " + who + "; it shows its name, email, manager and status\n" +
						"apply: none, the run fails when no account or several have it",
					check: func(ctx context.Context, env *engine.Env) (bool, error) {
						u, err := one(ctx)
						if err != nil {
							return false, err
						}
						say(env, u.describe())
						return true, nil
					},
				},
				// Before the first change, on every run and in every environment.
				// A target's confirm rule can hand it to a second person.
				&engine.Gate{
					StepName: "confirm-offboarding",
					Summary:  fmt.Sprintf("Offboard %s: suspend the account at the identity provider, end its sessions, deactivate its account in the SaaS app and remove its GitHub login%s from the organization %s.\nSuspending and deactivating can be undone with --revert; ending the sessions and removing the GitHub member can't.\nA person then collects the equipment and hands over the files.", who, inParens(v["github-login"]), v["github-org"]),
				},
				// Undone by reactivating: the wrong person, caught early. That
				// brings back the sign-in and nothing else.
				engine.Purpose(engine.Undo(&funcStep{
					name: "suspend-account",
					doc: "check: the account " + who + " at the identity provider is not active\n" +
						"apply: PATCH its active to false (SCIM)",
					check: func(ctx context.Context, _ *engine.Env) (bool, error) {
						u, err := one(ctx)
						return !u.Active, err
					},
					apply: func(ctx context.Context) error {
						u, err := one(ctx)
						if err != nil {
							return err
						}
						return idp.setActive(ctx, u.ID, false)
					},
				}, &funcStep{
					name: "reactivate-account",
					doc: "check: the account " + who + " at the identity provider is active\n" +
						"apply: PATCH its active to true (SCIM)",
					check: func(ctx context.Context, _ *engine.Env) (bool, error) {
						u, err := one(ctx)
						return u.Active, err
					},
					apply: func(ctx context.Context) error {
						u, err := one(ctx)
						if err != nil {
							return err
						}
						return idp.setActive(ctx, u.ID, true)
					},
				}), "stops new sign-ins: nothing else can be cut off while the person can sign in again"),
				// No undo: a session that ended can't be given back.
				engine.Purpose(&funcStep{
					name: "end-sessions",
					doc: "check: the identity provider lists no session of " + who + "\n" +
						"apply: DELETE the account's sessions",
					check: func(ctx context.Context, _ *engine.Env) (bool, error) {
						u, err := one(ctx)
						if err != nil {
							return false, err
						}
						n, err := sessions.count(ctx, u.ID)
						return n == 0, err
					},
					apply: func(ctx context.Context) error {
						u, err := one(ctx)
						if err != nil {
							return err
						}
						return sessions.end(ctx, u.ID)
					},
				}, "the suspended account's open sign-ins and tokens end now, not when they expire"),
				// The accounts that don't go through SSO. An app that has no
				// account for the person has nothing to do.
				engine.Purpose(engine.Undo(&funcStep{
					name: "deactivate-saas-account",
					doc: "check: the SaaS app has no account " + who + ", or its account is not active\n" +
						"apply: PATCH its active to false (SCIM)",
					check: func(ctx context.Context, _ *engine.Env) (bool, error) {
						u, n, err := saas.find(ctx, who)
						if err != nil || n == 0 {
							return n == 0 && err == nil, err
						}
						if n > 1 {
							return false, fmt.Errorf("the SaaS app has %d accounts with the user name %s: nothing was changed", n, who)
						}
						return !u.Active, nil
					},
					apply: func(ctx context.Context) error {
						u, err := saas.theOne(ctx, who)
						if err != nil {
							return err
						}
						return saas.setActive(ctx, u.ID, false)
					},
				}, &funcStep{
					name: "reactivate-saas-account",
					doc: "check: the SaaS app has an account " + who + " and it is active\n" +
						"apply: PATCH its active to true (SCIM)",
					check: func(ctx context.Context, _ *engine.Env) (bool, error) {
						u, err := saas.theOne(ctx, who)
						return u.Active, err
					},
					apply: func(ctx context.Context) error {
						u, err := saas.theOne(ctx, who)
						if err != nil {
							return err
						}
						return saas.setActive(ctx, u.ID, true)
					},
				}), "an account that doesn't sign in through the identity provider keeps working until it is deactivated"),
				// Not SCIM, and no undo: GitHub can invite the person again, but
				// not give back what the removal took (their teams, access to the
				// organization's private forks).
				engine.Purpose(&funcStep{
					name: "remove-from-github",
					doc: "check: the employee's GitHub login" + inParens(v["github-login"]) + " is neither a member of the organization " + v["github-org"] + " nor invited to it (always, when --github-login is left out)\n" +
						"apply: DELETE the membership, which also cancels an invitation",
					check: func(ctx context.Context, _ *engine.Env) (bool, error) {
						if gh.login == "" {
							return true, nil
						}
						member, err := gh.isMember(ctx)
						return !member, err
					},
					apply: func(ctx context.Context) error { return gh.remove(ctx) },
				}, "GitHub doesn't sign in through the identity provider, so suspending the account doesn't reach it"),
				// Nothing can read this back, so it has no Done: it is asked every run.
				&engine.Manual{
					StepName:    "hand-over-equipment-and-files",
					Instruction: fmt.Sprintf("Collect %s's laptop, phone and badge, and hand their files and shared documents to the employee's manager (find-employee shows who they are).", who),
				},
			}, nil
		},
	}
}

func inParens(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}

// say writes to the person running the process, as a question's text goes.
func say(env *engine.Env, text string) {
	w := env.Prompt
	if w == nil {
		w = env.Out
	}
	if w != nil {
		fmt.Fprintln(w, text)
	}
}

// scimUser is the part of a SCIM 2.0 user this process reads.
type scimUser struct {
	ID          string `json:"id"`
	UserName    string `json:"userName"`
	DisplayName string `json:"displayName"`
	Active      bool   `json:"-"`
	Emails      []struct {
		Value   string `json:"value"`
		Primary bool   `json:"primary"`
	} `json:"emails"`
	Enterprise struct {
		Manager struct {
			DisplayName string `json:"displayName"`
		} `json:"manager"`
	} `json:"-"`
}

// describe is who the account is, for the person who confirms.
func (u scimUser) describe() string {
	email := "(none)"
	for i, e := range u.Emails {
		if i == 0 || e.Primary {
			email = e.Value
		}
	}
	manager := u.Enterprise.Manager.DisplayName
	if manager == "" {
		manager = "(none)"
	}
	status := "active"
	if !u.Active {
		status = "suspended"
	}
	return fmt.Sprintf("employee   %s <%s>\nuser name  %s\nmanager    %s\nstatus     %s", u.DisplayName, email, u.UserName, manager, status)
}

// UnmarshalJSON reads the user, the enterprise extension (whose key holds
// colons) and the active flag, which is required: a user without it is not
// treated as suspended.
func (u *scimUser) UnmarshalJSON(b []byte) error {
	type plain scimUser
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	var extra map[string]json.RawMessage
	if err := json.Unmarshal(b, &extra); err != nil {
		return err
	}
	var active *bool
	if raw, ok := extra["active"]; ok {
		if err := json.Unmarshal(raw, &active); err != nil {
			return err
		}
	}
	if active == nil {
		return errors.New("the provider's user has no active flag")
	}
	p.Active = *active
	if raw, ok := extra[scimEnterprise]; ok {
		if err := json.Unmarshal(raw, &p.Enterprise); err != nil {
			return err
		}
	}
	*u = scimUser(p)
	return nil
}

// scim is a SCIM 2.0 service.
type scim struct{ base, token string }

func (s scim) auth() []httpexec.SecretHeader {
	return []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: s.token}}
}

// find reads the accounts with a user name: how many, and the user when
// there is one. A provider that answers with a user of another name, as one
// that ignores the filter does, is an error.
func (s scim) find(ctx context.Context, userName string) (scimUser, int, error) {
	u := strings.TrimSuffix(s.base, "/") + "/Users?" + url.Values{"filter": {`userName eq "` + userName + `"`}}.Encode()
	status, body, err := read(ctx, u, s.auth(), map[string]string{"Accept": scimMedia})
	if err != nil {
		return scimUser{}, 0, err
	}
	if status != http.StatusOK {
		return scimUser{}, 0, statusError(http.MethodGet, u, status)
	}
	var list struct {
		Total     int               `json:"totalResults"`
		Resources []json.RawMessage `json:"Resources"`
	}
	if err := json.Unmarshal(body, &list); err != nil || list.Total != len(list.Resources) {
		return scimUser{}, 0, errors.New("the provider's answer is not a list of the users that have the user name")
	}
	var found scimUser
	for _, raw := range list.Resources {
		var user scimUser
		if err := json.Unmarshal(raw, &user); err != nil {
			return scimUser{}, 0, fmt.Errorf("the provider's answer: %w", err)
		}
		if user.ID == "" || !strings.EqualFold(user.UserName, userName) {
			return scimUser{}, 0, fmt.Errorf("the provider answered with the user %q for the user name %q: it did not apply the filter", user.UserName, userName)
		}
		found = user
	}
	return found, list.Total, nil
}

// theOne is the account with the user name, or an error that says there is
// none or more than one.
func (s scim) theOne(ctx context.Context, userName string) (scimUser, error) {
	u, n, err := s.find(ctx, userName)
	switch {
	case err != nil:
		return scimUser{}, err
	case n == 0:
		return scimUser{}, fmt.Errorf("no account has the user name %s: nothing was changed", userName)
	case n > 1:
		return scimUser{}, fmt.Errorf("%d accounts have the user name %s, and one person is offboarded at a time: nothing was changed", n, userName)
	}
	return u, nil
}

func (s scim) setActive(ctx context.Context, id string, active bool) error {
	body, _ := json.Marshal(map[string]any{
		"schemas":    []string{scimPatchOp},
		"Operations": []map[string]any{{"op": "replace", "path": "active", "value": active}},
	})
	step := &httpexec.Step{
		StepName:     "set-active",
		ApplyRequest: httpexec.Request{Method: http.MethodPatch, URL: strings.TrimSuffix(s.base, "/") + "/Users/" + url.PathEscape(id), Header: map[string]string{"Content-Type": scimMedia}, SecretHeaders: s.auth(), Body: body},
		Exec:         httpClient,
		Secrets:      secrets,
	}
	return step.Apply(ctx, &engine.Env{})
}

// sessionsOf is a person's sessions at the identity provider.
type sessionsOf struct{ api, token string }

func (s sessionsOf) url(id string) string {
	return strings.TrimSuffix(s.api, "/") + "/users/" + url.PathEscape(id) + "/sessions"
}

func (s sessionsOf) auth() []httpexec.SecretHeader {
	return []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: s.token}}
}

func (s sessionsOf) count(ctx context.Context, id string) (int, error) {
	status, body, err := read(ctx, s.url(id), s.auth(), nil)
	if err != nil {
		return 0, err
	}
	if status != http.StatusOK {
		return 0, statusError(http.MethodGet, s.url(id), status)
	}
	var list struct {
		Sessions []json.RawMessage `json:"sessions"`
	}
	if err := json.Unmarshal(body, &list); err != nil || list.Sessions == nil {
		return 0, errors.New("the provider's answer is not a list of sessions")
	}
	return len(list.Sessions), nil
}

func (s sessionsOf) end(ctx context.Context, id string) error {
	step := &httpexec.Step{
		StepName:     "end-sessions",
		ApplyRequest: httpexec.Request{Method: http.MethodDelete, URL: s.url(id), SecretHeaders: s.auth()},
		Exec:         httpClient,
		Secrets:      secrets,
	}
	return step.Apply(ctx, &engine.Env{})
}

// githubMember is a person's membership of a GitHub organization.
type githubMember struct{ api, org, login, token string }

func (g githubMember) url() string {
	return strings.TrimSuffix(g.api, "/") + "/orgs/" + url.PathEscape(g.org) + "/memberships/" + url.PathEscape(g.login)
}

func (g githubMember) headers() map[string]string {
	return map[string]string{"Accept": "application/vnd.github+json", "X-GitHub-Api-Version": "2022-11-28"}
}

func (g githubMember) auth() []httpexec.SecretHeader {
	return []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: g.token}}
}

// isMember reads the membership: a 200 with the state "active" is a member and
// "pending" is an invitation not yet accepted (the person could still accept
// it), a 404 is neither, and any other answer, or any other state, is an
// error, never "not a member".
func (g githubMember) isMember(ctx context.Context) (bool, error) {
	status, body, err := read(ctx, g.url(), g.auth(), g.headers())
	if err != nil {
		return false, err
	}
	switch status {
	case http.StatusOK:
		var m struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal(body, &m); err != nil || (m.State != "active" && m.State != "pending") {
			return false, fmt.Errorf("GET %s: the membership has no state of active or pending", g.url())
		}
		return true, nil
	case http.StatusNotFound:
		return false, nil
	}
	return false, statusError(http.MethodGet, g.url(), status)
}

func (g githubMember) remove(ctx context.Context) error {
	step := &httpexec.Step{
		StepName:     "remove-member",
		ApplyRequest: httpexec.Request{Method: http.MethodDelete, URL: g.url(), Header: g.headers(), SecretHeaders: g.auth()},
		Exec:         httpClient,
		Secrets:      secrets,
	}
	return step.Apply(ctx, &engine.Env{})
}

// read sends a GET and gives back the status and body, whatever the status is:
// the caller says which statuses mean what.
func read(ctx context.Context, u string, auth []httpexec.SecretHeader, header map[string]string) (int, []byte, error) {
	var code int
	var data []byte
	step := &httpexec.Step{
		StepName:     "read",
		CheckRequest: httpexec.Request{URL: u, Header: header, SecretHeaders: auth},
		Done: func(status int, body []byte) (bool, error) {
			code, data = status, body
			return true, nil
		},
		Exec:    httpClient,
		Secrets: secrets,
	}
	if _, err := step.Check(ctx, &engine.Env{}); err != nil {
		return 0, nil, err
	}
	return code, data, nil
}

func statusError(method, u string, status int) error {
	return &httpexec.StatusError{Method: method, URL: u, StatusCode: status, Status: fmt.Sprint(status, " ", http.StatusText(status))}
}

// funcStep is a step of functions, so its check can read the provider and tell
// "not done" from "couldn't tell". A step with no apply only checks.
type funcStep struct {
	name, doc string
	check     func(ctx context.Context, env *engine.Env) (bool, error)
	apply     func(ctx context.Context) error
}

func (s *funcStep) Name() string { return s.name }

func (s *funcStep) Check(ctx context.Context, env *engine.Env) (bool, error) {
	return s.check(ctx, env)
}

// Apply does the change and then reads it back with the step's own check: a
// provider that answers "ok" and changes nothing is a failure here, not an
// "applied" the next step builds on.
func (s *funcStep) Apply(ctx context.Context, env *engine.Env) error {
	if s.apply == nil {
		return errors.New(s.name + " only checks") // not reached: its check fails instead
	}
	if err := s.apply(ctx); err != nil {
		return err
	}
	done, err := s.check(ctx, env)
	if err != nil {
		return fmt.Errorf("%s: the change was sent, and reading it back failed: %w", s.name, err)
	}
	if !done {
		return fmt.Errorf("%s: the provider accepted the change, and reading it back shows it did not happen", s.name)
	}
	return nil
}

// Doc says what the step checks and does, for docs.
func (s *funcStep) Doc() string { return s.doc }

var (
	employeeRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@+-]{0,127}$`)
	loginRE    = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)
	apiRE      = regexp.MustCompile(`^https://[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?(/[A-Za-z0-9._~/-]*)?$`)
)

// checkEmployee refuses what could change the filter it goes into: a quote, a
// space or a backslash.
func checkEmployee(s string) error {
	if !employeeRE.MatchString(s) {
		return fmt.Errorf("%q is not a user name: letters, digits and . _ @ + - only", s)
	}
	return nil
}

func checkLogin(s string) error {
	if !loginRE.MatchString(s) || strings.Contains(s, "--") {
		return fmt.Errorf("%q is not a GitHub login", s)
	}
	return nil
}

func checkOrg(s string) error { return checkLogin(s) }

func checkAPI(s string) error {
	if !apiRE.MatchString(s) {
		return fmt.Errorf("%q is not an https address such as https://idp.example.invalid/scim/v2", s)
	}
	return nil
}
