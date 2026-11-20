package httpexec

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/redact"
)

// Output saves one part of a response as an output of the step, for later
// steps to read with env.Output(step, Key): set either JSON or Header.
//
// Outputs are for IDs, names and URLs, never secrets: they are kept in the
// run's state file as plain text. A value that holds a secret the request
// sent is refused.
type Output struct {
	// Key is the output's name.
	Key string
	// JSON is a JSON Pointer (RFC 6901) into the response body, such as
	// "/id" or "/data/items/0/id". The value there must be a string, a
	// number or a boolean: a string is saved as it is, a number or a
	// boolean as its JSON text, such as 12345678901234567890 or true. The
	// pointer "", which RFC 6901 gives to the whole body, can't be told from
	// JSON not being set, so an output takes a part of the body, or a
	// header, never the whole body.
	JSON string
	// Header is a response header, such as Location, saved as it is. A
	// header that carries credentials, such as Set-Cookie or Authorization,
	// is refused: the step fails before it sends anything.
	Header string
}

// save sets each output from a response on env, or fails naming the first
// that can't be: what holds the response ("the apply response"), the part
// that is missing, and why.
func save(env *engine.Env, outputs []Output, what string, header http.Header, body []byte, forms []string) error {
	values := make(map[string]string, len(outputs))
	for _, o := range outputs {
		var v string
		switch {
		case o.Header != "":
			vs := header.Values(o.Header)
			if len(vs) == 0 {
				return fmt.Errorf("output %q: %s has no %s header", o.Key, what, o.Header)
			}
			v = vs[0]
		default:
			if len(body) > maxBody {
				return fmt.Errorf("output %q: %s is over 1 MiB", o.Key, what)
			}
			var err error
			if v, err = pointer(body, o.JSON); err != nil {
				return fmt.Errorf("output %q: %s: %w", o.Key, what, err)
			}
		}
		if redact.Text(v, forms) != redact.StripControl(v) {
			return fmt.Errorf("output %q: the value from %s holds a secret the request sent; outputs are kept as plain text", o.Key, o.where())
		}
		values[o.Key] = v
	}
	// Set them only once all are found, so a step never leaves some.
	for _, o := range outputs {
		env.SetOutput(o.Key, values[o.Key])
	}
	return nil
}

// credentialHeaders are the headers that carry credentials, which an
// output may not be saved from.
var credentialHeaders = map[string]bool{
	"Authorization": true, "Proxy-Authorization": true,
	"Authentication-Info": true, "Proxy-Authentication-Info": true,
	"Cookie": true, "Set-Cookie": true, "Set-Cookie2": true,
}

// validate checks the step's outputs before it sends anything, so a step
// that would save a credential, or whose outputs are unclear, fails at its
// check, in a dry run too, and never makes its change.
func (s *Step) validate() error {
	for i, r := range []Request{s.CheckRequest, s.ApplyRequest} {
		if len(r.SecretRefs) > 0 && r.Prepare == nil {
			return fmt.Errorf("the %s request has SecretRefs but no Prepare to put them in it", []string{"check", "apply"}[i])
		}
	}
	for _, outs := range [][]Output{s.Outputs, s.CheckOutputs} {
		for _, o := range outs {
			switch {
			case o.Key == "":
				return fmt.Errorf("an output of %s has no Key", o.where())
			case (o.JSON == "") == (o.Header == ""):
				return fmt.Errorf("output %q: set JSON or Header, not both or neither", o.Key)
			case credentialHeaders[http.CanonicalHeaderKey(o.Header)]:
				return fmt.Errorf("output %q: the %s header carries credentials, and outputs are kept as plain text", o.Key, o.Header)
			}
		}
	}
	return nil
}

// where says where the output comes from, for messages and docs.
func (o Output) where() string {
	if o.Header != "" {
		return o.Header + " header"
	}
	return "JSON " + o.JSON
}

// pointer returns the value at the JSON Pointer ptr in body.
func pointer(body []byte, ptr string) (string, error) {
	v := jsontext.Value(body)
	if !v.IsValid() {
		return "", errors.New("the body is not JSON")
	}
	if ptr != "" && !strings.HasPrefix(ptr, "/") {
		return "", fmt.Errorf("%q is not a JSON Pointer: it starts with /", ptr)
	}
	at := "" // the pointer to v
	if ptr != "" {
		for tok := range strings.SplitSeq(ptr[1:], "/") {
			name := strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~")
			switch v.Kind() {
			case '{':
				var m map[string]jsontext.Value
				if err := json.Unmarshal(v, &m); err != nil {
					return "", fmt.Errorf("at %s: %w", display(at), err)
				}
				next, ok := m[name]
				if !ok {
					return "", fmt.Errorf("no %s: the object at %s has no member %q", ptr, display(at), name)
				}
				v = next
			case '[':
				var a []jsontext.Value
				if err := json.Unmarshal(v, &a); err != nil {
					return "", fmt.Errorf("at %s: %w", display(at), err)
				}
				i, err := strconv.Atoi(name)
				if err != nil || name != strconv.Itoa(i) || i < 0 || i >= len(a) {
					return "", fmt.Errorf("no %s: the array at %s has %d items, no item %q", ptr, display(at), len(a), name)
				}
				v = a[i]
			default:
				return "", fmt.Errorf("no %s: the value at %s is %s, not an object or array", ptr, display(at), kind(v))
			}
			at += "/" + tok
		}
	}
	switch v.Kind() {
	case '"':
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return "", err
		}
		return s, nil
	case '0', 't', 'f':
		return string(v.Clone()), nil
	}
	return "", fmt.Errorf("the value at %s is %s, not a string, number or boolean", display(at), kind(v))
}

// display shows a JSON Pointer position, with "" (the whole body) as "/".
func display(at string) string {
	if at == "" {
		return "/"
	}
	return at
}

func kind(v jsontext.Value) string {
	switch v.Kind() {
	case '{':
		return "an object"
	case '[':
		return "an array"
	case 'n':
		return "null"
	}
	return "a value"
}
