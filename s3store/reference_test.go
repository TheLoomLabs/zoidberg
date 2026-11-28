package s3store

import (
	"reflect"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/internal/docrows"
)

// TestSettingsPage holds the table of the state.s3 settings in
// docs/reference/targets-file.md to the type the targets file decodes them into.
func TestSettingsPage(t *testing.T) {
	var inCode []string
	for f := range reflect.TypeFor[settingsFile]().Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		inCode = append(inCode, name)
	}
	rows := docrows.Rows(t, "../docs/reference/targets-file.md", "The s3 state")
	docrows.Compare(t, "targets-file.md, The s3 state", "s3 setting", inCode, docrows.Column(rows, 0))
}
