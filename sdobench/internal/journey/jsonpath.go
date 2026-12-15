package journey

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// capturePath reads a value from a JSON body with a dotted path: "$.a.b" or
// "$.items.0.id". Strings and numbers come back as text, objects and arrays as JSON.
func capturePath(body []byte, path string) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", fmt.Errorf("body is not JSON")
	}
	if path != "$" {
		for _, key := range strings.Split(strings.TrimPrefix(path, "$."), ".") {
			switch x := v.(type) {
			case map[string]any:
				var ok bool
				if v, ok = x[key]; !ok {
					return "", fmt.Errorf("no %q at %s", key, path)
				}
			case []any:
				i, err := strconv.Atoi(key)
				if err != nil || i < 0 || i >= len(x) {
					return "", fmt.Errorf("no index %q at %s", key, path)
				}
				v = x[i]
			default:
				return "", fmt.Errorf("cannot step into %q at %s", key, path)
			}
		}
	}
	switch x := v.(type) {
	case string:
		return x, nil
	case json.Number:
		return x.String(), nil
	case bool:
		return strconv.FormatBool(x), nil
	case nil:
		return "", fmt.Errorf("%s is null", path)
	}
	b, _ := json.Marshal(v)
	return string(b), nil
}
