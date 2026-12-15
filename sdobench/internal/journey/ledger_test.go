package journey

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"
)

// A later process loads the writes an earlier span confirmed and verifies them: lost ones show up.
func TestLedgerFileCarriesWritesToALaterChecker(t *testing.T) {
	app := newFakeApp()
	srv := httptest.NewServer(app.handler())
	defer srv.Close()
	spec, err := ParseSpec([]byte(fakeSpec))
	if err != nil {
		t.Fatal(err)
	}
	first, err := New(spec, Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	runFor(t, first, 1200*time.Millisecond)
	data, err := first.SaveLedger()
	if err != nil {
		t.Fatal(err)
	}
	n, err := LedgerCount(data)
	if err != nil || n == 0 || n != len(first.Results().Confirmed) {
		t.Fatalf("count %d err %v, want %d", n, err, len(first.Results().Confirmed))
	}

	second, err := New(spec, Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := second.LoadLedger(data)
	if err != nil || loaded != n {
		t.Fatalf("loaded %d err %v, want %d", loaded, err, n)
	}
	if v := second.Verify(context.Background()); v.Checked != n || v.Missing+v.Wrong+v.Unreachable != 0 {
		t.Fatalf("clean verify: %+v", v)
	}

	app.mu.Lock()
	for k := range app.records {
		delete(app.records, k)
		break
	}
	app.mu.Unlock()
	third, _ := New(spec, Config{BaseURL: srv.URL})
	if _, err := third.LoadLedger(data); err != nil {
		t.Fatal(err)
	}
	if v := third.Verify(context.Background()); v.Missing != 1 {
		t.Fatalf("a record lost since the file was written: %+v", v)
	}
}

func TestLedgerFileRejectsOtherVersions(t *testing.T) {
	if _, err := LedgerCount([]byte(`{"version":9,"count":3}`)); err == nil {
		t.Fatal("version 9 accepted")
	}
}
