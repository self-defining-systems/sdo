package loadshape

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

func TestConformance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }))
	defer srv.Close()
	dir := t.TempDir()
	j := filepath.Join(dir, "journeys.yaml")
	os.WriteFile(j, []byte("journeys:\n  - name: home\n    request: {method: GET, path: \"/\"}\n"), 0o644)
	app := action.App{Journeys: j, BaseURL: func(context.Context, env.Env) (string, error) { return srv.URL, nil }}
	conformance.Run(t, conformance.Case{Action: loadShape{}, App: app, Args: action.Args{"rate": 50.0},
		World: func() *conformance.Sim { return conformance.NewSim("ns") },
		Extra: func() string { return fmt.Sprint("surges=", Running()) }})
}
