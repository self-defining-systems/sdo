package traffic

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
}

// Coverage reports the scenario's ScenarioCoverage.
func (s Scenario) Coverage() ScenarioCoverage {
	coverage := ScenarioCoverage{Scenario: s.ID}
	written := s.writtenKeys()
	for _, step := range s.Steps {
		endpoint, ok := declaredHTTP(step.Endpoint)
		if !ok || (Request{Method: endpoint.Method, readOnly: endpoint.readOnly}).writes() || !endpoint.ChecksContent() {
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
