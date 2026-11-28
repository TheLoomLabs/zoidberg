package secret

import (
	"testing"

	"github.com/TheLoomLabs/zoidberg/internal/docrows"
)

// TestReferencesPage holds the table in docs/reference/secret-references.md
// to the schemes IsRef accepts.
func TestReferencesPage(t *testing.T) {
	rows := docrows.Rows(t, "../docs/reference/secret-references.md", "The forms")
	docrows.Compare(t, "secret-references.md", "reference form", schemes, docrows.Column(rows, 0))
	// Each form starts with its scheme, and is a reference.
	for _, r := range rows {
		if len(r) < 3 || len(r[1]) < len(r[0]) || r[1][:len(r[0])] != r[0] || !IsRef(r[1]) {
			t.Errorf("secret-references.md: the form %q doesn't start with %q or isn't a reference", r[1], r[0])
		}
	}
}
