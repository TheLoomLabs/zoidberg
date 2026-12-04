package mdfiles

import (
	"slices"
	"testing"
)

func TestFenced(t *testing.T) {
	doc := "text\n```sh\none\n```\n\n- item\n\n  ```go\n  indented\n  ```\n\n````markdown\nshows ```\ninside\n````\n\n```console\nnever closed\n"
	got := Fenced(doc)
	want := []Block{
		{Lang: "sh", Line: 2, Lines: []string{"one"}},
		{Lang: "go", Line: 8, Lines: []string{"indented"}},
		{Lang: "markdown", Line: 12, Lines: []string{"shows ```", "inside"}},
	}
	if len(got) != len(want) {
		t.Fatalf("Fenced = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].Lang != want[i].Lang || got[i].Line != want[i].Line || !slices.Equal(got[i].Lines, want[i].Lines) {
			t.Errorf("block %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}
