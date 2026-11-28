// Package doclinks only has tests: they check that every relative link in
// README.md and docs/ lands on a file, and that every #anchor lands on a
// heading of the page it names, so moving or renaming a page can't leave a
// dead link behind.
package doclinks

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/TheLoomLabs/zoidberg/internal/mdfiles"
)

// root is the repository root, seen from this package.
const root = "../.."

// pages lists README.md and every Markdown file under docs that git tracks,
// as slash paths from the repository root: a local note that isn't committed
// isn't documentation.
func pages(t *testing.T) []string {
	t.Helper()
	files, err := mdfiles.Tracked(root)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// A fence opens with three or more backticks or tildes and closes with at
// least as many of the same; what is between is code, not text.
var fenceRE = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")

var (
	headingRE = regexp.MustCompile(`^ {0,3}#{1,6}[ \t]+(.*?)[ \t]*#*[ \t]*$`)
	linkRE    = regexp.MustCompile(`\]\(([^)\s]*)(?:\s+"[^"]*")?\)`)
	spanRE    = regexp.MustCompile("`+[^`]*`+")
	mdLinkRE  = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	schemeRE  = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
)

// text returns the lines of a document that aren't inside a code fence.
func text(doc string) []string {
	var out []string
	var open string
	for line := range strings.SplitSeq(doc, "\n") {
		if m := fenceRE.FindStringSubmatch(line); m != nil {
			switch {
			case open == "":
				open = m[1]
				continue
			case m[1][0] == open[0] && len(m[1]) >= len(open) && strings.TrimSpace(line[strings.Index(line, m[1])+len(m[1]):]) == "":
				open = ""
				continue
			}
		}
		if open == "" {
			out = append(out, line)
		}
	}
	return out
}

// slug is the anchor GitHub gives a heading: its text without Markdown
// markup, lowercased, punctuation dropped (but not - and _), spaces as -.
func slug(heading string) string {
	h := mdLinkRE.ReplaceAllString(heading, "$1")
	h = strings.NewReplacer("`", "", "*", "").Replace(h)
	var b strings.Builder
	for _, r := range strings.ToLower(h) {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

// anchors returns the anchors a document's headings have; a repeated heading
// gets -1, -2, and so on.
func anchors(doc string) map[string]bool {
	seen := map[string]int{}
	res := map[string]bool{}
	for _, line := range text(doc) {
		if m := headingRE.FindStringSubmatch(line); m != nil {
			s := slug(m[1])
			if n := seen[s]; n > 0 {
				res[s+"-"+strconv.Itoa(n)] = true
			} else {
				res[s] = true
			}
			seen[s]++
		}
	}
	return res
}

type link struct {
	from, target string
	line         int
}

// blob is where the repository's files are on GitHub. The README links there
// instead of to relative paths, since the release archive holds only the
// README and the licence; such a link must still name a file of the
// repository, and a heading of it.
const blob = "https://github.com/TheLoomLabs/zoidberg/blob/main/"

// links returns the links of a document that point into the repository: the
// relative ones, and those that start with blob, as relative ones. Not those
// to other websites or a mail address, and not those in code (fenced, or in
// backticks).
func links(from, doc string) []link {
	var res []link
	for _, line := range text(doc) {
		for _, m := range linkRE.FindAllStringSubmatch(spanRE.ReplaceAllString(line, ""), -1) {
			target := m[1]
			if rest, ok := strings.CutPrefix(target, blob); ok {
				rel, err := filepath.Rel(path.Dir(from), rest)
				if err != nil {
					rel = rest
				}
				target = filepath.ToSlash(rel)
			}
			if target != "" && !schemeRE.MatchString(target) {
				res = append(res, link{from: from, target: target})
			}
		}
	}
	return res
}

// check returns what is wrong with a link, or "". read gives a page's text.
func check(l link, read func(page string) (string, bool)) string {
	file, anchor, _ := strings.Cut(l.target, "#")
	target := l.from
	if file != "" {
		target = path.Join(path.Dir(l.from), file)
	}
	doc, ok := read(target)
	if !ok {
		return "no such file " + target
	}
	if anchor != "" && strings.HasSuffix(target, ".md") && !anchors(doc)[anchor] {
		return "no heading #" + anchor + " in " + target
	}
	return ""
}

func TestLinksResolve(t *testing.T) {
	cache := map[string]string{}
	read := func(page string) (string, bool) {
		if doc, ok := cache[page]; ok {
			return doc, true
		}
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(page)))
		if err != nil {
			if fi, serr := os.Stat(filepath.Join(root, filepath.FromSlash(page))); serr == nil && fi.IsDir() {
				return "", true // a link to a directory
			}
			return "", false
		}
		cache[page] = string(b)
		return string(b), true
	}
	n := 0
	for _, page := range pages(t) {
		doc, _ := read(page)
		for _, l := range links(page, doc) {
			n++
			if problem := check(l, read); problem != "" {
				t.Errorf("%s: link (%s): %s", page, l.target, problem)
			}
		}
	}
	if n < 100 {
		t.Errorf("found only %d links; are the pages still Markdown with links?", n)
	}
}

// oldGuide are the anchors docs/writing-processes.md had when it was the
// whole guide, headed by the sections that moved. A link someone kept from
// then still lands on the pointer page that says where its section went.
var oldGuide = []string{
	"writing-processes",
	"steps-check-then-apply",
	"an-action-start-to-finish",
	"parameters",
	"passing-data-between-steps",
	"manual-steps-and-gates",
	"timeouts-and-retries",
	"waiting-for-a-job-to-finish",
	"script-steps",
	"secrets",
	"secrets-in-vault",
	"targets",
	"reasons-and-webhooks",
	"maintenance-windows",
	"approved-plans",
	"who-may-change-what",
	"undoing-a-run",
	"targets-from-an-inventory",
	"running-on-many-targets",
	"a-safe-rollout-a-canary-a-failure-limit",
	"resuming-a-fleet",
	"seeing-a-fleet",
	"ready-made-steps",
	"the-executors",
	"shell-commands",
	"sql",
	"mysql-and-mariadb",
	"sql-server",
	"http",
	"api-tokens-and-secrets",
	"using-what-an-api-returns",
	"lists-that-come-in-pages",
	"other-databases",
	"ssh",
	"documenting-an-action",
	"testing-a-process",
	"testing-a-whole-action",
	"running-from-ci-cron-and-bots",
	"checking-for-drift",
	"every-action-at-once",
	"many-items",
	"run-history",
	"removing-old-runs",
	"sharing-state-between-machines",
	"turn-it-on",
	"the-bucket",
	"how-the-lock-works-and-what-it-doesnt-promise",
	"breaking-a-lock",
	"history-cleaning-and-cost",
	"checklist",
}

func TestOldGuideAnchors(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(root, "docs/writing-processes.md"))
	if err != nil {
		t.Fatal(err)
	}
	have := anchors(string(b))
	for _, a := range oldGuide {
		if !have[a] {
			t.Errorf("docs/writing-processes.md has no heading #%s, so an old link to it lands nowhere", a)
		}
	}
	// Every section heading says where the section is now.
	if n := strings.Count(string(b), "Moved to ["); n != len(oldGuide)-1 {
		t.Errorf("%d \"Moved to\" lines for %d moved sections", n, len(oldGuide)-1)
	}
}

func TestSlugAndLinks(t *testing.T) {
	for in, want := range map[string]string{
		"Steps: check, then apply":     "steps-check-then-apply",
		"Example: PostgreSQL":          "example-postgresql",
		"`runs report`, and **more**":  "runs-report-and-more",
		"Secrets in [Vault](vault.md)": "secrets-in-vault",
		"snake_case & Café":            "snake_case--café",
	} {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
	doc := "# A\n\n## B\n```\n## not a heading\n[x](gone.md)\n```\n## B\n[ok](#b-1), `[no](gone.md)`, [web](https://x.example/y), [bad](#c), [here](" + blob + "docs/y.md#h), [issues](https://github.com/TheLoomLabs/zoidberg/issues)\n"
	a := anchors(doc)
	if !a["a"] || !a["b"] || !a["b-1"] || a["not-a-heading"] {
		t.Errorf("anchors = %v", a)
	}
	var got []string
	for _, l := range links("docs/x.md", doc) {
		got = append(got, l.target)
	}
	if !slices.Equal(got, []string{"#b-1", "#c", "y.md#h"}) {
		t.Errorf("links = %q", got)
	}
}
