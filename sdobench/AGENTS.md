# Agents working on SDOBench

Read `README.md` and `CONTRACT.md` first. Build with `make build` (Go is at `~/.local/go/bin`);
`go build ./... && go vet ./... && go test ./...` must pass before a commit.

- Skills live in `.agents/skills/<name>/SKILL.md` (`.claude/skills` links there):
  - `onboard-app`: add a new Kubernetes app as a pack, end to end;
  - `fault-author`: write one parameterized fault family (story, match pattern, params, harm estimate);
  - `fault-check`: check a family offline (`sdobench fault check`: binds to every matching target);
  - `fault-pipeline`: orchestrate author, check and live admission (per family: strongest point plus
    one mild point; `docs/fault-admission.md`). The `fault-*` skills are each under 2.5 KB, checked by
    `internal/skillcheck`; pipeline output stays outside the repo.
- Mechanical steps are `sdobench` commands with tests (`pack init|check|report`,
  `fault new|lint|check|admit|triggers`, `targets [--save]`, `instances`, `composites list|expand`,
  `run`, `suite`, `report`, `lanes up|down|restore`, `view`, `catalog export|stats`; long experiments are
  `sdobench-bench`, docs/bench.md); skills say how to drive them and where judgment is needed. When a step in a skill turns out to be the same every time, make it
  a command.
- Never vendor third-party sources: pin them (repository, commit or tag, license) and fetch them
  into `$SDOBENCH_CACHE` when needed. Experiment results stay in `results/` (not committed).
- Never name public ops or SRE benchmarks in code, docs, skills or commits.
- On a shared kind cluster use your own namespace prefix, check `sdobench pod-room` first and
  delete your namespaces when done.
- The catalog viewer is `make view` (Go server, embedded page, data from the working tree). Its page
  source is `viewer/` (Svelte); the built page and the generated types are committed, so changing
  `viewer/` or `internal/catalog/bundle.go` needs `make viewer-build` (`make viewer-check` fails on
  stale output). A new view is one endpoint in `internal/catalog/serve.go` and one route in
  `viewer/src/lib/router.svelte.ts`. The Runs tab (`--bench ROOT`) is `internal/dash` (read-only API, types in
  `types.go`) and `viewer/src/runs/`; operator panels follow `internal/benchview` (docs/bench.md "Operator views"). A pack's `targets.json` is a reviewed snapshot: never commit a raw
  `targets --out` map.

## CI

`.github/workflows/sdobench.yml` at the repository root runs on pushes to `main` and pull requests that touch
`sdobench/`, from this directory, in two parallel jobs:
- `go`: gofmt check, `go vet`, `make build`, `go test -timeout 8m ./...` (includes `internal/skillcheck`), `sdobench fault lint`, `fault check` and `pack check` for every
  `examples/*/`, `scripts/check-yaml.py`, and `scripts/check-names.sh`;
- `viewer`: `make viewer-check` (regenerates the types and page, fails on a diff).

Run the same locally: `test -z "$(gofmt -l .)" && go vet ./... && make build && go test ./... &&
for p in examples/*/; do bin/sdobench fault lint --pack "$p" && bin/sdobench fault check --pack "$p" >/dev/null && bin/sdobench pack check --pack "$p"; done &&
python3 scripts/check-yaml.py && bash scripts/check-names.sh && make viewer-check`. Keep the whole run under about 5 minutes; tests must not depend on timing luck
or on tools the runner lacks (gate those on an env var).
