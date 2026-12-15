package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

// `targets --from SNAPSHOT --config-file ID=PATH --save --pack DIR` adds the
// per-key config targets of a file the saved map has no value for, offline.
func TestTargetsConfigFileExpandsKeysOffline(t *testing.T) {
	dir := t.TempDir()
	const id = "config:deploy/flagd/flagd/file:/etc/flagd/demo.flagd.json"
	snap := `{"namespace":"ns","targets":[{"id":"` + id + `","kind":"config","attrs":{"workload":"deploy/flagd","container":"flagd","via":"file","object":"configmap/flagd-config","key":"demo.flagd.json","file_path":"/etc/flagd/demo.flagd.json","value_json":"(value not stored in the saved map)"}}]}`
	from := filepath.Join(dir, "in.json")
	data := filepath.Join(dir, "demo.flagd.json")
	os.WriteFile(from, []byte(snap), 0o644)
	os.WriteFile(data, []byte(`{"flags": {"paymentFailure": {"defaultVariant": "off", "variants": {"off": 0}}}}`), 0o644)
	if code := runTargets([]string{"--from", from, "--config-file", id + "=" + data, "--save", "--pack", dir}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	m, err := targets.LoadSnapshot(filepath.Join(dir, targets.SnapshotFile))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, tg := range m.Targets {
		if tg.Attrs["via"] == targets.ViaFileKey {
			got = append(got, tg.Attrs["key_path"].(string)+"="+tg.Attrs["key_value"].(string))
		}
	}
	if want := "/flags/paymentFailure/defaultVariant=off /flags/paymentFailure/variants/off=" + targets.ValueOmitted; strings.Join(got, " ") != want {
		t.Fatalf("key targets %q, want %q", strings.Join(got, " "), want)
	}
	if code := runTargets([]string{"--from", from, "--config-file", "bad", "--pack", dir}); code == 0 {
		t.Error("a malformed --config-file must fail")
	}
}
