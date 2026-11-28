package engine

import (
	"reflect"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/internal/docrows"
)

// TestAuditLogPage holds docs/reference/audit-log.md to the type a line of the
// audit log is written from: a row for each field, and none for a field that
// isn't there.
func TestAuditLogPage(t *testing.T) {
	var inCode []string
	for f := range reflect.TypeFor[auditRecord]().Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		inCode = append(inCode, name)
	}
	rows := docrows.Rows(t, "../docs/reference/audit-log.md", "The fields")
	docrows.Compare(t, "audit-log.md", "field of an audit line", inCode, docrows.Column(rows, 0))
}
