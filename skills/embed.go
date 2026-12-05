// Package skills carries the instructions that `zoidberg skill install` gives
// a coding assistant, as files embedded in the program, so the skill is the one
// of its own version and needs no network, no Go and no module cache. The
// files stay where they are: this package only embeds them.
package skills

import "embed"

// FS has the skill folder, "zoidberg", with SKILL.md and references/.
//
//go:embed zoidberg
var FS embed.FS
