package catalog

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
)

// viewerHTML is the built viewer (viewer/, `make viewer`): one self-contained
// page with a placeholder for the bundle. It is committed, so the Go build
// needs no Node toolchain.
//
//go:embed viewer/index.html
var viewerHTML []byte

const placeholder = `<script id="sdobench-bundle" type="application/json">null</script>`

// HTML returns the viewer page with the bundle inlined: one file that renders
// the catalog offline. encoding/json escapes <, > and &, so the bundle cannot
// close the script element.
func HTML(b *Bundle) ([]byte, error) {
	if bytes.Count(viewerHTML, []byte(placeholder)) != 1 {
		return nil, fmt.Errorf("catalog: the embedded viewer has no bundle placeholder (rebuild it with make viewer)")
	}
	data, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	tag := append([]byte(`<script id="sdobench-bundle" type="application/json">`), data...)
	tag = append(tag, "</script>"...)
	return bytes.Replace(viewerHTML, []byte(placeholder), tag, 1), nil
}
