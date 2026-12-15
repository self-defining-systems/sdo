// Package composites holds the generic composite entries (one file per
// composite) and the conflict rules (conflicts/, one file per rule) as data,
// embedded into the binary. The schema is in internal/composite and
// docs/composites.md.
package composites

import "embed"

// FS holds every *.yaml of this directory and of conflicts/.
//
//go:embed *.yaml conflicts/*.yaml
var FS embed.FS
