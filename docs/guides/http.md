# HTTP

`httpexec.Step` sends a check request and an apply request. By default a 2xx check response
means done, 404 means not done, and anything else fails the step. Give it a `Done` function
when "exists" isn't enough:

```go
// dnsStep points name at ip through a DNS provider's API. The token is a
// secret reference, resolved each time a request is sent.
func dnsStep(name, ip string) (*httpexec.Step, error) {
	body, err := json.Marshal(dnsRecord{Type: "A", Value: ip})
	if err != nil {
		return nil, err
	}
	url := "https://dns.example.com/v1/records/" + name
	auth := []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: "env:DNS_TOKEN"}}
	return &httpexec.Step{
		StepName:     "dns-" + name,
		CheckRequest: httpexec.Request{URL: url, SecretHeaders: auth},
		ApplyRequest: httpexec.Request{
			Method:        http.MethodPut,
			URL:           url,
			Header:        map[string]string{"Content-Type": "application/json"},
			SecretHeaders: auth,
			Body:          body,
		},
		// Done only when the record points at ip: one that exists with
		// another address still needs the PUT.
		Done: func(status int, body []byte) (bool, error) {
			if status == http.StatusNotFound {
				return false, nil
			}
			if status != http.StatusOK {
				return false, &httpexec.StatusError{Method: http.MethodGet, URL: url, StatusCode: status, Status: fmt.Sprint(status, " ", http.StatusText(status))}
			}
			var rec dnsRecord
			if err := json.Unmarshal(body, &rec); err != nil {
				return false, err
			}
			return rec.Type == "A" && rec.Value == ip, nil
		},
	}, nil
}
```

- A check may only use GET or HEAD. For an API that answers a read only to POST, set
  `UnsafeCheck`; the check must still change nothing.
- Put tokens in `SecretHeaders`, never in `Header` or a URL written into the step. Header
  values and secrets never appear in errors, and response text in errors and output has the
  request's secrets replaced by `[redacted]`. For a secret in the URL, the query or the body,
  or an OAuth2 token, see [API tokens and secrets](#api-tokens-and-secrets).
- The apply fails unless the response is 2xx, and its body goes to the run's output.
- 429 Too Many Requests, and 503 Service Unavailable with `Retry-After`, fail the check or the
  apply even with a `Done`; with [retries](timeouts-and-retries.md#timeouts-and-retries), the next attempt waits as
  long as `Retry-After` says.
- By default, redirects are followed only to the same scheme and host, at most 9 as in Go's default
  client, and each request times
  out after 30 seconds. A redirect anywhere else, even from `http` to `https` on the same host, is
  an error, so that a header such as an API key never reaches another host: use the final URL
  instead. A step with its own `Exec` gets that executor's behaviour instead.
- A failed request's error has the status and the start of the body, and an apply prints the
  response body. In both, every secret the request sent is replaced by `[redacted]`, also in its
  common escaped forms (JSON, Go-quoted, URL-escaped), and terminal control characters other than
  newline and tab are removed.
- Build bodies with a JSON encoder, as above, not by joining strings, so a value can't change
  the request's structure.

## API tokens and secrets

An API that takes OAuth2's client credentials grant gives out short-lived tokens for a client
ID and secret. Set a step's `OAuth2`, and it gets a token from the token URL before its first
request and sends it as `Authorization: Bearer <token>`:

```go
// flagSteps turn feature flags on through an API that takes OAuth2 client
// credentials. The steps share one ClientCredentials, so the run asks for
// one token, and for another only when that one expires.
func flagSteps(flags ...string) []engine.Step {
	creds := &httpexec.ClientCredentials{
		TokenURL:        "https://auth.example.com/oauth2/token",
		ClientIDRef:     "env:FLAGS_CLIENT_ID",
		ClientSecretRef: "env:FLAGS_CLIENT_SECRET",
		Scopes:          []string{"flags:write"},
	}
	var steps []engine.Step
	for _, flag := range flags {
		u := "https://flags.example.com/v1/flags/" + url.PathEscape(flag)
		steps = append(steps, &httpexec.Step{
			StepName:     "enable-" + flag,
			CheckRequest: httpexec.Request{URL: u},
			Done: func(status int, body []byte) (bool, error) {
				if status != http.StatusOK {
					return false, &httpexec.StatusError{Method: http.MethodGet, URL: u, StatusCode: status, Status: fmt.Sprint(status, " ", http.StatusText(status))}
				}
				var f struct {
					Enabled bool `json:"enabled"`
				}
				err := json.Unmarshal(body, &f)
				return f.Enabled, err
			},
			ApplyRequest: httpexec.Request{
				Method: http.MethodPatch,
				URL:    u,
				Header: map[string]string{"Content-Type": "application/json"},
				Body:   []byte(`{"enabled":true}`),
			},
			OAuth2: creds,
		})
	}
	return steps
}
```

- **One `ClientCredentials` for the steps that share an API**, as above: the run then asks
  for one token, keeps it, and asks for another when it is within 10 seconds of its
  `expires_in`. A token without `expires_in` is kept for the run. When the API answers 401
  Unauthorized, as for a revoked token, the step fails and the token is dropped: the next
  [attempt](timeouts-and-retries.md#timeouts-and-retries), or the next step, gets a new one.
- The client ID and secret are secret references, sent as HTTP Basic authentication; set
  `CredentialsInBody` for a server that wants them in the form instead. `Scopes` are asked
  for, separated by spaces.
- A server that refuses fails the step before the API request, with what it said and nothing
  secret: `get an OAuth2 token from https://auth.example.com/oauth2/token: 401
  Unauthorized: invalid_client`.
- The token and both credentials, also as the token request's Basic header, are secrets of
  every request the step sends: `[redacted]` in errors, output, the audit log and JSON events,
  like `SecretHeaders`.
- The token request goes through the step's `Exec`, with its redirect rule and timeout, so
  tests can fake the token server too.
- A dry run asks for a token too: the checks need it to read the API. It changes nothing.

Some secrets aren't headers. A chat service's incoming webhook URL is itself the secret, and
some APIs want a key in the query or the body. Name them in `SecretRefs`, and put them in
place in `Prepare` with `r.Secret(name)` when the step runs:

```go
// announceStep posts text to a chat channel's incoming webhook. The
// webhook's URL is the secret: it comes from SecretRefs, and Prepare puts
// it in place when the step runs.
func announceStep(text string) (*httpexec.Step, error) {
	body, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return nil, err
	}
	return &httpexec.Step{
		StepName: "announce",
		ApplyRequest: httpexec.Request{
			Method:     http.MethodPost,
			Header:     map[string]string{"Content-Type": "application/json"},
			Body:       body,
			SecretRefs: map[string]string{"webhook": "env:CHAT_WEBHOOK_URL"},
			Prepare: func(_ *engine.Env, r *httpexec.Request) error {
				r.URL = r.Secret("webhook")
				return nil
			},
		},
	}, nil
}
```

The step has no check: a webhook can't be read back to see whether the message was posted. `lint` reports a
step with no check (`no-check`); an action that has it gives the step a `LintIgnore` with that reason (see
[Linting a tool](linting.md#no-check)).

- A secret goes in through `url.Values` for a query (`url.Values{"key": {r.Secret("key")}}.Encode()`)
  and a JSON encoder for a body, as for any value, so it can't change the request's structure.
- Every value `SecretRefs` resolves is a secret of the request: in errors, the URL included,
  in output, the audit log and JSON events it shows as `[redacted]`. `announce` failing reads
  `POST [redacted]: 404 Not Found: ...`.
- Every error httpexec returns shows the request's URL without its user name and password,
  its query values and its fragment, whatever the error is: a status, the HTTP client's own
  error for a dropped connection, a refused redirect or a timeout, or an `Executor`'s error that
  quotes the URL. The query keeps its keys, as `Doc` shows it:
  `https://api.example.com/items?page=...&limit=...`. What a server echoes of the URL, as in
  `Cannot GET /items?access_token=...`, loses the password, the fragment and the query's values
  too, raw and percent-decoded, in lower or upper case, or as JSON with its escapes, when they are four characters or longer, so `page=2` stays. A word in an
  error that equals such a value, such as `open` for `?state=open`, shows as `[redacted]` too.
  So a token httpexec doesn't know, such as one in a next link a server sent or an API key
  typed into a URL setting, doesn't reach stderr, the audit log or the run's state. A
  `StatusError`'s `URL` holds the URL in that form; `errors.As` and `errors.Is` still reach
  it and the underlying error. An error that wraps the client's deeper than its top keeps the
  original under `Unwrap`, so code that walks the chain and prints a `*url.Error`'s `URL` gets
  the whole URL. The request itself is sent with the whole URL.
- `docs` shows the reference, never the value: `secret: webhook from env:CHAT_WEBHOOK_URL`.
- `SecretRefs` without a `Prepare` to use them fail the step at its check, before it sends
  anything. So does `r.Secret` with a name `SecretRefs` doesn't have, such as a misspelling:
  `prepare the apply request: Secret("hok"): SecretRefs has no such name`.

An internal API may use a certificate from the company's own CA, and want a client
certificate (mutual TLS). That needs no setting on the step: give it a client that has them,
as its `Exec`.

```go
// internalClient is for an internal API whose server certificate comes
// from the company's own CA, and which wants a client certificate (mutual
// TLS). It is NewClient's client, keeping its timeout and redirect rule,
// with Go's default transport set up for both.
func internalClient(caFile, certFile, keyFile string) (*http.Client, error) {
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, errors.New(caFile + ": no certificates")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, Certificates: []tls.Certificate{cert}}
	client := httpexec.NewClient()
	client.Transport = transport
	return client, nil
}
```

Set the step's `Exec` to the client, for example `step.Exec, err =
internalClient("/etc/ssl/corp-ca.pem", "/etc/deploy/client.pem", "/etc/deploy/client.key")`.
Starting from `httpexec.NewClient()` keeps the 30-second timeout and the redirect rule, and
cloning Go's default transport keeps its proxy settings. Keep the key file readable only by
the user that runs the tool.

## Using what an API returns

An API often makes up what a later request needs: a ticket's key, a job's ID. A step saves
such values from a response as [outputs](parameters-and-data.md#passing-data-between-steps), and a later step
fills its request in from them when it runs. These steps open a ticket for an incident and
then assign it, at the key the tracker gave:

```go
// incidentSteps opens a ticket for an incident and then assigns it. The
// tracker makes up the ticket's key when it creates it, so the first step
// saves the key as an output and the second builds its URL from it when it
// runs.
func incidentSteps(title, assignee string) ([]engine.Step, error) {
	create, err := json.Marshal(map[string]string{"title": title})
	if err != nil {
		return nil, err
	}
	assign, err := json.Marshal(map[string]string{"assignee": assignee})
	if err != nil {
		return nil, err
	}
	api := "https://tickets.example.com/v1/tickets"
	auth := []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: "env:TICKETS_TOKEN"}}
	// ticketURL is the URL of the ticket open-ticket created or found.
	ticketURL := func(env *engine.Env, r *httpexec.Request) error {
		key, err := env.Output("open-ticket", "key")
		if err != nil {
			return err
		}
		r.URL = api + "/" + url.PathEscape(key)
		return nil
	}
	return []engine.Step{
		&httpexec.Step{
			StepName: "open-ticket",
			// Done when a ticket with this title is open already; then its
			// key comes from the search.
			CheckRequest: httpexec.Request{URL: api + "?state=open&title=" + url.QueryEscape(title), SecretHeaders: auth},
			Done: func(_ int, body []byte) (bool, error) {
				var found struct {
					Items []any `json:"items"`
				}
				err := json.Unmarshal(body, &found)
				return len(found.Items) > 0, err
			},
			CheckOutputs: []httpexec.Output{{Key: "key", JSON: "/items/0/key"}},
			ApplyRequest: httpexec.Request{Method: http.MethodPost, URL: api, SecretHeaders: auth, Body: create},
			Outputs:      []httpexec.Output{{Key: "key", JSON: "/key"}},
		},
		&httpexec.Step{
			StepName:     "assign-ticket",
			CheckRequest: httpexec.Request{SecretHeaders: auth, Prepare: ticketURL},
			Done: func(_ int, body []byte) (bool, error) {
				var t struct {
					Assignee string `json:"assignee"`
				}
				err := json.Unmarshal(body, &t)
				return t.Assignee == assignee, err
			},
			ApplyRequest: httpexec.Request{Method: http.MethodPatch, SecretHeaders: auth, Body: assign, Prepare: ticketURL},
		},
	}, nil
}
```

- **`Outputs`** are saved from the apply response: `JSON` is a JSON Pointer (RFC 6901) into
  the body, such as `/key` or `/data/items/0/id`, and `Header` a response header, such as
  `Location`. A string is saved as it is, a number or a boolean as its JSON text, exactly
  (`12345678901234567890` stays that). A part that isn't there fails the step with a message
  naming it, such as `output "key": the apply response: no /data/key: the object at /data
  has no member "key"`, and the step saves none of its outputs. The request succeeded, so
  the step isn't tried again even with [retries](timeouts-and-retries.md#timeouts-and-retries): another attempt
  would open a second ticket.
- **`CheckOutputs`** are saved from the check response when the check finds the step done.
  When the ticket is open already, from an earlier run or from one that failed after opening
  it, `open-ticket` is skipped and `assign-ticket` still needs the key. Give a step that
  saves outputs a check that saves them too. A resumed run has the outputs from its state.
  A step that creates something and has `Attempts` needs such a check in any case: when an
  attempt fails after the server made the change, as on a timeout, the next attempt's check
  must find it, or the step creates it again.
- **`Prepare`** fills a request in when the step sends it: it gets a copy of the request and
  the run's `Env`, so it can read earlier steps' outputs and the parameters. Escape what you
  put in: `url.PathEscape` for a path, `url.QueryEscape` for a query, a JSON encoder for a
  body. It runs for the check too, so a dry run, or a gate's plan, before `open-ticket` has
  applied can't know the key, and shows `assign-ticket` as unknown:

  ```text
  would-apply open-ticket
  unknown     assign-ticket (prepare the check request: step "open-ticket" has not set output "key" yet)
  ```

- **Outputs are never secrets:** they are kept in the run's state as plain text. A value that
  holds a secret the request sent is refused. So is an output from a header that carries
  credentials, such as `Set-Cookie` or `Authorization`: the step fails at its check, before
  it sends anything. Nothing can tell a token in the body, such as `/access_token`, from an
  ID: never point an output at one. The apply's response body is printed with those
  secrets redacted.
- `docs` lists each step's outputs, and says which URLs are filled in when the step runs.
- Member names in JSON match exactly, as `encoding/json/v2` matches them: give a struct
  field a tag, as `Done` above does, when the API's names are lower case.

## Lists that come in pages

A check sees one response. When the API can filter, ask for the one item, as `open-ticket`
does with `?title=`, and one page decides. When it can only list, in pages, write a step that
reads them: embed the `httpexec.Step`, which keeps its apply, and give it a `Check` that
sends one check request per page through a copy of the step, so every page gets its secrets,
redaction and retry rules. These are from the guide example: a step that adds a user to a
group whose members come 100 to a page, each page naming the next.

```go
type pagedStep struct {
	*httpexec.Step
	has func(item jsontext.Value) (bool, error)
}

// maxPages stops a check whose API keeps sending a next page.
const maxPages = 1000

func (s *pagedStep) Check(ctx context.Context, env *engine.Env) (bool, error) {
	// Go's parse error quotes the whole URL, token and all: say only that
	// it doesn't parse.
	first, err := url.Parse(s.CheckRequest.URL)
	if err != nil {
		return false, errors.New("the check URL doesn't parse")
	}
	page := *s.Step // each page's request goes through a copy of the step
	here := first
	for n := 1; n <= maxPages; n++ {
		page.CheckRequest.URL = here.String()
		var next string
		page.Done = func(status int, body []byte) (bool, error) {
			if status != http.StatusOK {
				return false, fmt.Errorf("%d %s", status, http.StatusText(status))
			}
			var p struct {
				Items []jsontext.Value `json:"items"`
				Next  string           `json:"next"`
			}
			if err := json.Unmarshal(body, &p); err != nil {
				return false, fmt.Errorf("read the page: %w", err)
			}
			next = p.Next
			for _, item := range p.Items {
				if found, err := s.has(item); err != nil || found {
					return found, err
				}
			}
			return false, nil
		}
		if done, err := page.Check(ctx, env); err != nil {
			// httpexec's errors show a URL without its query values, so
			// a next link's token isn't in them. %w keeps the error's kind,
			// such as a 429's wait, for the run.
			return false, fmt.Errorf("page %d: %w", n, err)
		} else if done {
			return true, nil
		}
		if next == "" {
			return false, nil
		}
		// Every request carries the step's token: follow a next page only
		// on the server the first one came from. A relative next, such as
		// /members?page=2, is relative to the page that named it.
		u, err := url.Parse(next)
		if err != nil {
			return false, fmt.Errorf("page %d: the next link doesn't parse", n)
		}
		if here = here.ResolveReference(u); here.Scheme != first.Scheme || here.Host != first.Host {
			return false, errors.New("the next page is on another server than the first")
		}
	}
	return false, errors.New("the list has more than 1000 pages")
}
```

```go
return &pagedStep{
	Step: &httpexec.Step{
		StepName:     "member-" + user,
		CheckRequest: httpexec.Request{URL: members + "?per_page=100", SecretHeaders: auth},
		ApplyRequest: httpexec.Request{Method: http.MethodPost, URL: members, SecretHeaders: auth, Body: body},
	},
	has: func(item jsontext.Value) (bool, error) {
		var m struct {
			User string `json:"user"`
		}
		err := json.Unmarshal(item, &m)
		return m.User == user, err
	},
}, nil
```

- **Follow a next page only on the first page's server.** The step sends its token with
  every request, and the next page's URL comes from the response. A relative URL, such as
  `/v1/groups/ops/members?page=2`, is resolved against the page that sent it. An error names
  the page by number. httpexec's errors show the URL without its query values, which an API's
  next links may use for a token, so the example adds nothing to hide one: `%w` keeps the
  error's kind, such as a 429's wait. A URL that doesn't parse is the exception: Go's parse error
  quotes the whole URL, so the example says only that it doesn't.
- **Stop after a limit,** as `maxPages` does, so an API that keeps answering with a next page
  can't keep the check going.
- Adjust the page's shape to the API, such as a cursor in the body to add to the next
  request. `Done` sees the body, not the headers: for an API that names the next page only in
  a `Link` header, send the requests in your check yourself, with `httpexec.NewClient()` and
  the token from a secret. Each page is at most 1 MiB, as for any check.
- `docs` shows the first page's request and the apply, from the embedded step.
