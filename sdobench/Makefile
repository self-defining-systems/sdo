.PHONY: build test vet fmt
# The revision is passed explicitly: Go stamps no VCS information into a binary built in a git worktree.
REVISION := $(shell git rev-parse HEAD 2>/dev/null)$(shell git diff --quiet HEAD 2>/dev/null || echo -dirty)
build:
	go build -ldflags "-X main.revision=$(REVISION)" -o bin/sdobench ./cmd/sdobench
	go build -o bin/sdobench-bench ./cmd/sdobench-bench
test:
	go test ./...
vet:
	go vet ./...
fmt:
	gofmt -w .

# View the fault catalog: one Go server with the page embedded; no Node, no cluster.
# Data is computed from the working tree on each request. Flags: --addr, --watch, --repo, --results, --bench.
# Shows the Catalog and Runs tabs. The Runs tab reads $SDOBENCH_BENCH_ROOT, else the root a running
# sdobench-bench manager recorded (see docs/bench.md); `sdobench view --bench DIR` overrides both.
.PHONY: view
view:
	go run ./cmd/sdobench view --open

# The viewer page (viewer/, Svelte). Node (>= 20.19) is needed only for these targets; the Go
# build embeds the committed internal/catalog/viewer/index.html.
.PHONY: viewer-dev viewer-build viewer-types viewer-check
# viewer-dev: Vite with hot reload on http://localhost:5173, proxying /api to a Go server on 8088.
viewer-dev: build
	cd viewer && npm ci --no-audit --no-fund
	@bin/sdobench view --addr 127.0.0.1:8088 --watch & pid=$$!; trap 'kill $$pid' EXIT INT TERM; cd viewer && npx vite
viewer-types:
	go run github.com/gzuidhof/tygo@v0.2.21 generate --config viewer/tygo.yaml
# viewer-build regenerates the types, checks them and rebuilds the committed page.
viewer-build: viewer-types
	cd viewer && npm ci --no-audit --no-fund && npm run check && npm run build
# viewer-check fails when the committed types or page are stale.
viewer-check: viewer-build
	git diff --exit-code -- viewer/src/lib/bundle.ts viewer/src/lib/view.ts viewer/src/lib/runs.ts internal/catalog/viewer/index.html
