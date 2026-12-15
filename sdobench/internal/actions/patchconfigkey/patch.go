package patchconfigkey

import "encoding/json"

// jsonPatch is the JSON patch that replaces the data key's text, after a test
// that it still holds the text the replacement was computed from.
func jsonPatch(key, old, value string) (string, error) {
	b, err := json.Marshal([]map[string]any{
		{"op": "test", "path": dataPointer(key), "value": old},
		{"op": "replace", "path": dataPointer(key), "value": value},
	})
	return string(b), err
}
