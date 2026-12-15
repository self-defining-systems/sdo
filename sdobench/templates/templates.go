// Package templates holds the generic template entries as data, one file per
// entry, embedded into the binary. The schema is in internal/template and
// docs/templates.md.
package templates

import "embed"

// FS holds every *.yaml entry of this directory.
//
//go:embed *.yaml
var FS embed.FS
