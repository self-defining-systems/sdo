package appmap

import "testing"

const identitiesBase = `version: 1
components: []
edges: []
operations: []
probes: []
`

// The map lists the identities the application's real clients use (by name,
// never a credential) or says why it has none; each identity names its kind
// and where it was found, and names are unique.
func TestClientIdentitiesSchema(t *testing.T) {
	good := identitiesBase + `client_identities:
  - {name: build-bot, kind: api-token, evidence: config}
  - {name: sync-account, kind: account, evidence: observed, unchecked: no read shows its state}
`
	m := mustParse(t, good)
	if len(m.ClientIdentities) != 2 || m.ClientIdentities[1].Unchecked == "" {
		t.Fatalf("identities = %+v", m.ClientIdentities)
	}
	c := checker{m: m, byName: map[string]Component{}, ops: map[string]Operation{}}
	c.schema()
	if len(c.findings) != 0 {
		t.Fatalf("good identities: %v", c.findings)
	}
	for name, mut := range map[string]string{
		"no name":     "client_identities: [{kind: account, evidence: config}]\n",
		"no kind":     "client_identities: [{name: a, evidence: config}]\n",
		"no evidence": "client_identities: [{name: a, kind: account}]\n",
		"duplicate":   "client_identities: [{name: a, kind: account, evidence: config}, {name: a, kind: token, evidence: config}]\n",
		"both":        "client_identities: [{name: a, kind: account, evidence: config}]\nno_client_identities: none\n",
	} {
		c := checker{m: mustParse(t, identitiesBase+mut), byName: map[string]Component{}, ops: map[string]Operation{}}
		c.schema()
		if len(c.findings) == 0 {
			t.Errorf("%s accepted", name)
		}
	}
}
