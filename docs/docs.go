// Package docs embeds the OpenAPI description. The pages live in docs/site.
package docs

import _ "embed"

//go:embed openapi.json
var OpenAPI []byte
