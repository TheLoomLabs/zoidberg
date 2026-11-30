// Package skills holds the zoidberg skill as files embedded in the program,
// so `zoidberg skill install` carries the skill of its own version and needs
// no network, no Go and no module cache. The files stay where they are: this
// package only embeds them.
package skills

import "embed"

// FS has the skill folder, "zoidberg", with SKILL.md and references/.
//
//go:embed zoidberg
var FS embed.FS
