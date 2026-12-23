// Package skills embeds the agent skill that is served at /skill.md.
package skills

import _ "embed"

//go:embed lens/SKILL.md
var Lens string
