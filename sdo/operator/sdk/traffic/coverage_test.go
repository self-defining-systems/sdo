package traffic

import (
	"slices"
	"testing"
)

// A step that samples one member of a list users made and reads it is a read
// of users' real records; a list read alone, a read of the probe's own write
// and a sampled write are not.
func TestCoverageNamesTheStepsThatReadOneOfUsersRecords(t *testing.T) {
	scenario := Scenario{
		ID: "records", Target: Target{Service: "web", Port: 80}, Marker: "sdo-probe",
		Steps: []Step{
			{Name: "list", Endpoint: GET("/items", nil).ReadsExistingRecords("items", "id", `^\d+$`).SaveJSON("items", "items")},
			{Name: "create", Endpoint: POST("/items", nil).WithJSON(`{"name":"sdo-probe-x"}`, nil).SaveJSON("id", "own").SaveJSON("ids", "mine")},
			{Name: "own", Endpoint: GET("/items/{own}", nil).JSONEquals("name", "sdo-probe-x")},
			{Name: "sampled-own", Endpoint: GET("/items/{pick}", nil).SampleSaved("mine", "", "pick").Contains("name")},
			{Name: "detail", Endpoint: Eventually(GET("/items/{item}/tree", nil).SampleSaved("items", "id", "item").Contains("path"))},
			{Name: "status-only", Endpoint: GET("/items/{item2}", nil).SampleSaved("items", "id", "item2")},
		},
		Cleanup: []Step{{Name: "delete", Endpoint: DELETE("/items/{own}", nil)}},
	}
	got := scenario.Coverage()
	if got.Scenario != "records" || !slices.Equal(got.UsersRecordReads, []string{"detail"}) {
		t.Fatalf("coverage = %+v, want only the content-checking read of a sampled user record", got)
	}
	if fixtures := (Scenario{ID: "fixtures", Steps: scenario.Steps[1:4]}).Coverage(); len(fixtures.UsersRecordReads) != 0 {
		t.Fatalf("a scenario that reads only its own writes reads no user record: %+v", fixtures)
	}
}

// The catalog reports every scenario's coverage, in catalog order.
func TestCatalogCoverageListsEveryScenario(t *testing.T) {
	catalog := Catalog{{ID: "a"}, {ID: "b"}}
	got := catalog.Coverage()
	if len(got) != 2 || got[0].Scenario != "a" || got[1].Scenario != "b" {
		t.Fatalf("coverage = %+v", got)
	}
}
