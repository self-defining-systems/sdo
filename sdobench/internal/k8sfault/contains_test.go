package k8sfault

import (
	"encoding/json"
	"testing"
)

func TestHoldsInjectedToleratesServerDefaults(t *testing.T) {
	injected := `{"tcpSocket":{"port":1},"periodSeconds":3}`
	f := fieldState{Path: "/spec/probe", Injected: json.RawMessage(injected)}
	doc := func(probe string) any {
		var v any
		if err := json.Unmarshal([]byte(`{"spec":{"probe":`+probe+`}}`), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for name, c := range map[string]struct {
		probe string
		want  bool
	}{
		"exactly the injected value":          {injected, true},
		"server added defaults":               {`{"tcpSocket":{"port":1},"periodSeconds":3,"successThreshold":1,"timeoutSeconds":1}`, true},
		"someone changed a value":             {`{"tcpSocket":{"port":8080},"periodSeconds":3}`, false},
		"someone replaced the probe":          {`{"httpGet":{"path":"/h"},"periodSeconds":3}`, false},
		"a key of the injected value is gone": {`{"tcpSocket":{"port":1}}`, false},
	} {
		if got := holdsInjected(doc(c.probe), f); got != c.want {
			t.Errorf("%s: holdsInjected = %v, want %v", name, got, c.want)
		}
	}
}

func TestContainsValueArrays(t *testing.T) {
	var want, got any
	_ = json.Unmarshal([]byte(`[{"name":"a"}]`), &want)
	_ = json.Unmarshal([]byte(`[{"name":"a","resources":{}}]`), &got)
	if !containsValue(got, want) {
		t.Error("an element with extra defaulted keys must hold the injected one")
	}
	_ = json.Unmarshal([]byte(`[{"name":"a"},{"name":"b"}]`), &got)
	if containsValue(got, want) {
		t.Error("an extra element is someone else's change")
	}
}

// patch-field append-item injects the whole list; the containment rule covers
// it like every other op, including an appended element the server defaults.
func TestHoldsInjectedAppendItemList(t *testing.T) {
	f := fieldState{Path: "/spec/containers", Injected: json.RawMessage(`[{"name":"app"},{"name":"side","image":"x:1"}]`)}
	var doc any
	_ = json.Unmarshal([]byte(`{"spec":{"containers":[{"name":"app","terminationMessagePath":"/dev/t"},{"name":"side","image":"x:1","resources":{}}]}}`), &doc)
	if !holdsInjected(doc, f) {
		t.Error("a list whose elements gained server defaults must still hold the injected list")
	}
}
