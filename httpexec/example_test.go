package httpexec_test

import (
	"net/http"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/httpexec"
)

// A step that creates a DNS record through an API unless it already exists.
// The token is read from the Keychain when the step runs.
func ExampleStep() {
	auth := []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: "keychain:dns-api/ops"}}
	record := "https://dns.example.com/v1/zones/example.com/records/www"

	_ = []engine.Step{
		&httpexec.Step{
			StepName:     "create-www-record",
			CheckRequest: httpexec.Request{URL: record, SecretHeaders: auth}, // 200: done, 404: not yet
			ApplyRequest: httpexec.Request{
				Method:        http.MethodPut,
				URL:           record,
				Header:        map[string]string{"Content-Type": "application/json"},
				SecretHeaders: auth,
				Body:          []byte(`{"type":"A","value":"203.0.113.10"}`),
			},
		},
	}
}
