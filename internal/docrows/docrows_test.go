package docrows

import (
	"slices"
	"testing"
)

const doc = "# Page\n\n## Codes\n\nText.\n\n| Code | Meaning |\n|---|---|\n| `1` | one \\| pipe |\n| 2 | a `b|c` span |\n\n## Other\n\n| X |\n|---|\n| y |\n\n```\n## Fenced\n| a |\n```\n"

func TestParse(t *testing.T) {
	rows, err := parse(doc, "Codes")
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"1", "one | pipe"}, {"2", "a `b|c` span"}}
	if !slices.EqualFunc(rows, want, slices.Equal) {
		t.Errorf("rows = %q, want %q", rows, want)
	}
	if rows, err := parse(doc, "Other"); err != nil || len(rows) != 1 || rows[0][0] != "y" {
		t.Errorf("Other = %q, %v", rows, err)
	}
	for _, h := range []string{"Missing", "Page", "Fenced"} {
		if rows, err := parse(doc, h); err == nil {
			t.Errorf("%s: rows %q, want an error", h, rows)
		}
	}
	if got := Column(rows, 0); !slices.Equal(got, []string{"1", "2"}) {
		t.Errorf("column = %q", got)
	}
}
