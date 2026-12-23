// Package skills embeds the agent skills, including the entry skill served at /skill.md.
package skills

import "embed"

//go:embed lens/SKILL.md
var Lens string

//go:embed */SKILL.md */references/*.md
var FS embed.FS
