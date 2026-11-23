package httpexec

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TheLoomLabs/zoidberg/internal/redact"
)

// ClientCredentials gets an OAuth2 access token with the client
// credentials grant (RFC 6749, section 4.4), for a Step's OAuth2: the step
// sends it as "Authorization: Bearer <token>". The client ID and secret
// are secret references, resolved when a token is needed.
//
// It keeps the token and gets a new one when the token expires, as its
// expires_in said, or within 10 seconds of that, or when the API answers a
// request that sent it with 401 Unauthorized. Give the steps of an
// action one ClientCredentials, and they share the token for the run.
//
// The token, the client ID and the client secret are secrets of every
// request that uses them: they never appear in errors, the audit log,
// JSON events or output.
type ClientCredentials struct {
	// TokenURL is the authorization server's token endpoint.
	TokenURL string
	// ClientIDRef and ClientSecretRef are secret references to the client's
	// credentials, such as env:API_CLIENT_ID and keychain:api/client.
	ClientIDRef, ClientSecretRef string
	// Scopes, if any, are asked for, separated by spaces.
	Scopes []string
	// CredentialsInBody sends the client ID and secret as client_id and
	// client_secret in the form body, for a server that doesn't take them
	// as HTTP Basic authentication, the default.
	CredentialsInBody bool

	mu      sync.Mutex
	token   string
	expires time.Time // zero: doesn't expire
	now     func() time.Time
}

// expiryMargin is how long before it expires a token is no longer used.
const expiryMargin = 10 * time.Second

// get returns a token that hasn't expired, from the server when it has to,
// and the client's credentials, which are secrets too.
func (c *ClientCredentials) get(ctx context.Context, s *Step) (token string, credentials []string, err error) {
	id, err := s.resolver().Resolve(ctx, c.ClientIDRef)
	if err != nil {
		return "", nil, fmt.Errorf("OAuth2 client ID: %w", err)
	}
	secret, err := s.resolver().Resolve(ctx, c.ClientSecretRef)
	if err != nil {
		return "", nil, fmt.Errorf("OAuth2 client secret: %w", err)
	}
	// The Basic header's value is one too, should a server echo it.
	basic := base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(id) + ":" + url.QueryEscape(secret)))
	credentials = []string{id, secret, basic}

	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	if c.token != "" && (c.expires.IsZero() || now().Before(c.expires.Add(-expiryMargin))) {
		return c.token, credentials, nil
	}
	c.token = ""
	token, expiresIn, err := c.fetch(ctx, s, id, secret)
	if err != nil {
		return "", credentials, redacted(err, redact.Forms(credentials))
	}
	c.token = token
	c.expires = time.Time{}
	if expiresIn > 0 && expiresIn < math.MaxInt64/int64(time.Second) {
		c.expires = now().Add(time.Duration(expiresIn) * time.Second)
	}
	return token, credentials, nil
}

// drop forgets token, unless another request has replaced it already.
func (c *ClientCredentials) drop(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == token {
		c.token = ""
	}
}

// fetch asks the token endpoint for a token, through the step's executor.
// Its errors may quote the server; get redacts them, removing control
// characters too.
func (c *ClientCredentials) fetch(ctx context.Context, s *Step, id, secret string) (string, int64, error) {
	form := url.Values{"grant_type": {"client_credentials"}}
	if len(c.Scopes) > 0 {
		form.Set("scope", strings.Join(c.Scopes, " "))
	}
	if c.CredentialsInBody {
		form.Set("client_id", id)
		form.Set("client_secret", secret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, fmt.Errorf("OAuth2 token request: invalid token URL")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if !c.CredentialsInBody {
		// RFC 6749, section 2.3.1: both form-encoded before Basic.
		req.SetBasicAuth(url.QueryEscape(id), url.QueryEscape(secret))
	}
	exec := s.Exec
	if exec == nil {
		exec = defaultClient()
	}
	where := "get an OAuth2 token from " + shownURL(req.URL.String())
	// What a server echoes of the URL, such as a query value in an error
	// message, is as hidden as the URL itself.
	urlForms := redact.Forms(urlSecrets(c.TokenURL, req.URL.String()))
	resp, err := exec.Do(req)
	if err != nil {
		return "", 0, redacted(hideURLs(err, c.TokenURL, req.URL.String(), req.URL.Redacted()), urlForms)
	}
	defer resp.Body.Close()
	var answer struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		// ExpiresIn is a number, or a string holding one as some servers
		// send it.
		ExpiresIn        jsontext.Value `json:"expires_in"`
		Error            string         `json:"error"`
		ErrorDescription string         `json:"error_description"`
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return "", 0, redacted(fmt.Errorf("%s: read response: %w", where, err), urlForms)
	}
	jsonErr := json.Unmarshal(body, &answer)
	switch {
	case resp.StatusCode/100 != 2 && answer.Error != "":
		msg := fmt.Sprintf("%s: %s: %s", where, resp.Status, answer.Error)
		if answer.ErrorDescription != "" {
			msg += ": " + answer.ErrorDescription
		}
		return "", 0, redacted(errors.New(msg), urlForms)
	case resp.StatusCode/100 != 2:
		return "", 0, redacted(fmt.Errorf("%s: %s", where, resp.Status), urlForms)
	case jsonErr != nil:
		return "", 0, redacted(fmt.Errorf("%s: the answer is not a JSON token response", where), urlForms)
	case answer.AccessToken == "":
		return "", 0, redacted(fmt.Errorf("%s: the answer has no access_token", where), urlForms)
	case answer.TokenType != "" && !strings.EqualFold(answer.TokenType, "bearer"):
		return "", 0, redacted(fmt.Errorf("%s: the token type is %q, not bearer", where, answer.TokenType), urlForms)
	}
	var expiresIn int64
	if len(answer.ExpiresIn) > 0 && answer.ExpiresIn.Kind() != 'n' {
		n, err := strconv.ParseInt(strings.Trim(string(answer.ExpiresIn), `"`), 10, 64)
		if err != nil || n < 0 {
			return "", 0, redacted(fmt.Errorf("%s: expires_in is not a number of seconds", where), urlForms)
		}
		expiresIn = n
	}
	return answer.AccessToken, expiresIn, nil
}
