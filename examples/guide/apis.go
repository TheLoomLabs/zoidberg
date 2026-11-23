package main

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/httpexec"
	"github.com/TheLoomLabs/zoidberg/shell"
)

// The steps below show APIs that list in pages, and databases without a
// SQL driver. The guide quotes them and the tests run them against fakes;
// the deploy action doesn't use them.

// pagedStep is an httpexec step whose check reads a list that comes in
// pages: each page is {"items": [...], "next": "<URL of the next page>"},
// with no next on the last. The step is done when has finds the item on
// any page. Each page is read through the httpexec step, so its secrets,
// redaction and retry rules hold for every request.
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

// memberStep adds user to group through an API that lists a group's members
// in pages.
func memberStep(group, user string) (engine.Step, error) {
	body, err := json.Marshal(map[string]string{"user": user})
	if err != nil {
		return nil, err
	}
	members := "https://groups.example.com/v1/groups/" + url.PathEscape(group) + "/members"
	auth := []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: "env:GROUPS_TOKEN"}}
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
}

// indexStep creates a search index with its settings and mappings, on
// Elasticsearch or OpenSearch. GET on an index answers 200 when it exists
// and 404 when it doesn't, which is what a check without Done expects.
func indexStep(index string, settings []byte) *httpexec.Step {
	u := "https://search.example.com:9200/" + url.PathEscape(index)
	auth := []httpexec.SecretHeader{{Name: "Authorization", Prefix: "ApiKey ", Ref: "env:SEARCH_API_KEY"}}
	return &httpexec.Step{
		StepName:     "index-" + index,
		CheckRequest: httpexec.Request{URL: u, SecretHeaders: auth},
		ApplyRequest: httpexec.Request{
			Method:        http.MethodPut,
			URL:           u,
			Header:        map[string]string{"Content-Type": "application/json"},
			SecretHeaders: auth,
			Body:          settings,
		},
	}
}

// tableStep creates a DynamoDB table with the AWS CLI, which signs the
// requests with the credentials it finds itself: the environment, a
// profile or the machine's role. The apply waits until the table is ready.
func tableStep(table string) *shell.Step {
	return &shell.Step{
		StepName:  "table-" + table,
		CheckArgv: []string{"aws", "dynamodb", "describe-table", "--table-name", table},
		ApplyArgv: []string{"sh", "-c", `aws dynamodb create-table --table-name "$1" \
	--attribute-definitions AttributeName=id,AttributeType=S \
	--key-schema AttributeName=id,KeyType=HASH \
	--billing-mode PAY_PER_REQUEST >/dev/null &&
aws dynamodb wait table-exists --table-name "$1"`, "sh", table},
	}
}
