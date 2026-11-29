// The shell controller is built into the image once, independently of accepted
// detector scripts. Go code paths continue using their generated controller.
package main

import (
	"context"
	"fmt"
	"os"
	"sdo.dev/operator/notify/sinks"
	"sdo.dev/operator/operatorcli/catalog/renderers"
	"sdo.dev/operator/operatorcli/catalog/telemetrysources"
	runtime "sdo.dev/operator/runtime"
)

func main() {
	if err := runtime.RunWithOptions(context.Background(), nil, runtime.RuntimeOptions{Renderers: renderers.Catalog(), Telemetry: telemetrysources.Registry(), Notifiers: sinks.FromSettings}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
