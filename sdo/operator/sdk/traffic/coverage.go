package traffic

import "slices"

// ScenarioCoverage is what a scenario's steps exercise of what real users
// exercise, read from the declared steps alone (nothing is sent): the
// onboarding check compares it, per journey, with the application map.
type ScenarioCoverage struct {
	Scenario string `json:"scenario"`
	// UsersRecordReads are the steps that read one record users made: a read
	// that samples (SampleSaved) a list no write of the scenario saved, and
	// checks the answer's content. A fault confined to users' own records
	// (one record lost, read-only, renamed or rewritten) never touches the
	// probe's fixtures, so only such a read sees it.
	UsersRecordReads []string `json:"users_record_reads,omitempty"`
	// GeneratedWrites are the write steps that send generated values (query,
	// form or JSON parameters); TextWrites those of them that send a Text
	// value, the size and shape users write.
	GeneratedWrites []string `json:"generated_writes,omitempty"`
	TextWrites      []string `json:"text_writes,omitempty"`
	// LaterReads are the steps that read again after a delay (Later).
	LaterReads []string `json:"later_reads,omitempty"`
	// IdentityChecks are the real client identities its steps check
	// (ChecksIdentity), in step order.
	IdentityChecks []string `json:"identity_checks,omitempty"`
}

// Coverage reports the scenario's ScenarioCoverage.
func (s Scenario) Coverage() ScenarioCoverage {
	coverage := ScenarioCoverage{Scenario: s.ID}
	written := s.writtenKeys()
	for _, step := range s.Steps {
		if _, ok := step.Endpoint.(*LaterEndpoint); ok {
			coverage.LaterReads = append(coverage.LaterReads, step.Name)
		}
		endpoint, ok := declaredHTTP(step.Endpoint)
		if ok && endpoint.identity != "" && !slices.Contains(coverage.IdentityChecks, endpoint.identity) {
			coverage.IdentityChecks = append(coverage.IdentityChecks, endpoint.identity)
		}
		if ok && (Request{Method: endpoint.Method, readOnly: endpoint.readOnly}).writes() {
			if len(endpoint.Query)+len(endpoint.Form)+len(endpoint.JSONParams) > 0 {
				coverage.GeneratedWrites = append(coverage.GeneratedWrites, step.Name)
			}
			if usesText(endpoint.Query, endpoint.Form, endpoint.JSONParams) {
				coverage.TextWrites = append(coverage.TextWrites, step.Name)
			}
			continue
		}
		if !ok || !endpoint.ChecksContent() {
			continue
		}
		for _, sample := range endpoint.samples {
			if !written[sample.list] {
				coverage.UsersRecordReads = append(coverage.UsersRecordReads, step.Name)
				break
			}
		}
	}
	return coverage
}

// Coverage reports every scenario's ScenarioCoverage, in catalog order.
func (c Catalog) Coverage() []ScenarioCoverage {
	out := make([]ScenarioCoverage, 0, len(c))
	for _, scenario := range c {
		out = append(out, scenario.Coverage())
	}
	return out
}

// writtenKeys are the State keys a write step of the scenario (setup or
// steps) saves: the identities of records the probe itself made.
func (s Scenario) writtenKeys() map[string]bool {
	written := map[string]bool{}
	for _, phase := range [][]Step{s.Setup, s.Steps} {
		for _, step := range phase {
			endpoint, ok := declaredHTTP(step.Endpoint)
			if !ok || !(Request{Method: endpoint.Method, readOnly: endpoint.readOnly}).writes() {
				continue
			}
			for key := range endpoint.Saves {
				written[key] = true
			}
			for key := range endpoint.cookies {
				written[key] = true
			}
		}
	}
	return written
}
