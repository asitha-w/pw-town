// Package assets holds the files pw writes into a town or ships with it.
package assets

import "embed"

//go:embed agent-settings.json skills roles
var FS embed.FS
