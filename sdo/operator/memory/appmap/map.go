package appmap

import (
	"bytes"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
	"sdo.dev/operator/memory/layout"
)

// Rule IDs of the findings. The memory check re-exports them as its own rules.
const (
	RuleMissing        = "map.missing"
	RuleSchema         = "map.schema"
	RuleUnknownName    = "map.unknown-name"
	RulePathMismatch   = "map.path-mismatch"
	RuleUncoveredOp    = "map.uncovered-operation"
	RuleUncoveredWrite = "map.uncovered-write"
	RuleUncoveredData  = "map.uncovered-data"
	RuleCoverage       = "map.coverage"
	RuleUnprobed       = "map.unprobed"
	RuleKnownBroken    = "map.known-broken"
	RulePossibleEdge   = "map.possible-edge"
	RuleUnprobedEntry  = "map.unprobed-entry"
	RuleUnprobedShare  = "map.unprobed-share"
	RuleRecordsUnread  = "map.records-unread"
	RuleNoUserRecords  = "map.no-user-records"
	// RuleEffectUnobserved: a probe lists background work (an internal
	// operation) but no step of its scenario waits for the work's effect, or
	// it performs no user action that hands the work off.
	RuleEffectUnobserved = "map.effect-unobserved"
)

// Probe kinds, and the health-probe workload that runs each.
const (
	KindCall      = "call"
	KindWriteRead = "write-read"
	KindReadLater = "read-later"
)

// WorkloadForKind names the health-probe workload that holds each probe kind.
var WorkloadForKind = map[string]string{
	KindCall:      "probe-call",
	KindWriteRead: "probe-write",
	KindReadLater: "probe-read-later",
}

// Version is the only map format this validator reads.
const Version = 1

// Map is the application map.
type Map struct {
	Version    int         `yaml:"version"`
	Components []Component `yaml:"components"`
	Edges      []Edge      `yaml:"edges"`
	Operations []Operation `yaml:"operations"`
	Probes     []Probe     `yaml:"probes"`
	// Entries declare, per entry service, the request metric and the label
	// names that tell operations apart (see MetricEntry).
	Entries []MetricEntry `yaml:"entries,omitempty"`
	// Routes lists the application's own routes so the onboarding check can
	// tell which no journey covers (see Routes).
	Routes *Routes `yaml:"routes,omitempty"`
	// Reasons explain onboarding check items the author cannot make green.
	Reasons []Reason `yaml:"reasons,omitempty"`
	// Procedures are the operations procedures the application ships.
	Procedures []Procedure `yaml:"procedures,omitempty"`
	// NoUserRecords is the one escape from map.records-unread: why users keep
	// no records in this application that a probe could read.
	NoUserRecords string `yaml:"no_user_records,omitempty"`
	// ClientIdentities are the accounts, API tokens and keys the
	// application's real clients use (an integration, a CI system, a sync
	// job), by name, never a credential. Each needs a read-only
	// credential-health check (traffic ChecksIdentity) unless it records why
	// it cannot have one (Unchecked).
	ClientIdentities []ClientIdentity `yaml:"client_identities,omitempty"`
	// NoClientIdentities says why the application has no client identities
	// to check; a map lists identities or says this.
	NoClientIdentities string `yaml:"no_client_identities,omitempty"`
}

// ClientIdentity is one identity a real client of the application uses.
type ClientIdentity struct {
	// Name is the account, token or key name as the application knows it.
	Name string `yaml:"name"`
	// Kind is what it is, in the application's terms (account, api-token,
	// deploy-key, service-account).
	Kind string `yaml:"kind"`
	// Evidence is where it was found: goal, config, manifest or observed.
	Evidence string `yaml:"evidence"`
	// Unchecked, when set, says why no read-only check of its state exists.
	Unchecked string `yaml:"unchecked,omitempty"`
}

// Component is one application workload that is part of the app.
type Component struct {
	Name      string   `yaml:"name"`
	Workload  string   `yaml:"workload"`
	Services  []string `yaml:"services"`
	HoldsData bool     `yaml:"holds_data"`
	// Evidence says what grounds holds_data and data: the same vocabulary as
	// an edge's. Empty means the author read it from the application source.
	Evidence []string `yaml:"evidence,omitempty"`
	Data     *Data    `yaml:"data,omitempty"`
	// Unprobed records, for a user-path component no probed user operation
	// covers, why no synthetic request can: the component is then verified at
	// reachability strength (its link dials) and map.coverage is satisfied.
	Unprobed string `yaml:"unprobed,omitempty"`
	// Observe points at where the component's own telemetry lives, so a
	// reader following a journey's path can look at each component.
	Observe *Observe `yaml:"observe,omitempty"`
}

// Evidence kinds: what grounds a component's role or an edge. config is the
// application source or its config files; manifest is the rendered manifests
// (an image, a volume, an env value, a ConfigMap entry), which is all there is
// for an application deployed without source; observed is the live
// application.
const (
	EvidenceConfig   = "config"
	EvidenceManifest = "manifest"
	EvidenceObserved = "observed"
)

var knownEvidence = map[string]bool{EvidenceConfig: true, EvidenceManifest: true, EvidenceObserved: true}

const evidenceHint = "use config for application source or config files, manifest for rendered manifests, and observed for live evidence"

// Engines a component's data role may name. Other is a store SDO has no
// engine-specific reader for.
const (
	EnginePostgres  = "postgres"
	EngineMySQL     = "mysql"
	EngineMongoDB   = "mongodb"
	EngineRedis     = "redis"
	EngineMemcached = "memcached"
	EngineConsul    = "consul"
	EngineOther     = "other"
)

// Data roles. An authoritative store is the source of truth for its data; a
// derived one (a cache, an index, a projection) can be rebuilt from the
// components it is derived from.
const (
	RoleAuthoritative = "authoritative"
	RoleDerived       = "derived"
)

var knownEngines = map[string]bool{EnginePostgres: true, EngineMySQL: true, EngineMongoDB: true, EngineRedis: true, EngineMemcached: true, EngineConsul: true, EngineOther: true}

// Data declares that a component is a data store: its engine, and whether it is
// the source of truth or a copy rebuilt from other components.
type Data struct {
	Engine      string   `yaml:"engine"`
	Role        string   `yaml:"role"`
	DerivedFrom []string `yaml:"derived_from,omitempty"`
}

// Edge is a directed call from one component to another. Unprobed is an
// informational note for readers (why no probe crosses the edge); coverage is
// per component, so it satisfies no obligation.
type Edge struct {
	From     string   `yaml:"from"`
	To       string   `yaml:"to"`
	Evidence []string `yaml:"evidence"`
	Source   string   `yaml:"source"`
	Unprobed string   `yaml:"unprobed,omitempty"`
}

// MethodExec is the entry method of an operation users reach over SSH; the
// entry path is then the command name.
const MethodExec = "EXEC"

// Entry is where an operation enters the application.
type Entry struct {
	Service string `yaml:"service"`
	Port    int    `yaml:"port"`
	Method  string `yaml:"method"`
	Path    string `yaml:"path"`
}

// Operation is one user-facing operation.
type Operation struct {
	ID string `yaml:"id"`
	// Writes defaults, when the map omits it, to whether the entry method
	// writes (POST, PUT, PATCH, DELETE).
	Writes bool     `yaml:"writes"`
	Entry  Entry    `yaml:"entry"`
	Path   []string `yaml:"path"`
	// Route is the value of the entry metric's route label for this
	// operation; empty means entry.path.
	Route string `yaml:"route,omitempty"`
	// Correct says what a correct result of the operation looks like.
	Correct string `yaml:"correct,omitempty"`
	// Triggers are the background job or queue classes (the values of the job
	// metric's class label) this operation sets off. Background work is a step
	// of the user-facing operation that triggers it, not an operation.
	Triggers []string `yaml:"triggers,omitempty"`
	// Journey names the human-given journey (goal.md) this operation serves;
	// several operations can serve one.
	Journey string `yaml:"journey,omitempty"`
}

// Probe is one probe scenario and the operations its steps exercise.
type Probe struct {
	Scenario   string   `yaml:"scenario"`
	Kind       string   `yaml:"kind"`
	Operations []string `yaml:"operations"`
}

// Finding is one diagnostic about the map. Rules are blocking or notes by the
// caller's policy; every Finding names the operation, component, edge or
// scenario at fault and says what to change.
type Finding struct {
	Rule    string `json:"rule"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

// Parse strictly decodes the region's YAML. Unknown fields and duplicate keys
// are errors.
func Parse(text string) (Map, error) {
	if err := layout.RejectDuplicateKeys([]byte(text)); err != nil {
		return Map{}, err
	}
	var m Map
	decoder := yaml.NewDecoder(bytes.NewReader([]byte(text)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&m); err != nil {
		return Map{}, err
	}
	// An operation that omits writes writes when its entry method does.
	var stated struct {
		Operations []map[string]any `yaml:"operations"`
	}
	if err := yaml.Unmarshal([]byte(text), &stated); err == nil && len(stated.Operations) == len(m.Operations) {
		for i, fields := range stated.Operations {
			if _, ok := fields["writes"]; !ok {
				m.Operations[i].Writes = writeMethod[m.Operations[i].Entry.Method]
			}
		}
	}
	return m, nil
}

// writeMethod are the HTTP methods whose operations write unless the map says otherwise.
var writeMethod = map[string]bool{"POST": true, "PUT": true, "PATCH": true, "DELETE": true}

// Inventory is the accepted source inventory: the workloads and Services the
// Go upkeep lists in the architecture text, how each Service is exposed
// outside the cluster, its metrics ports, and the possible edges.
type Inventory struct {
	Workloads map[string]bool // "Kind/name"
	Services  map[string]bool
	// Exposure says, per Service, how the manifests expose it outside the
	// cluster (NodePort, LoadBalancer, an Ingress backend). A Service whose
	// only ports are metrics ports is not listed.
	Exposure map[string][]string
	// MetricsPorts are, per Service, the port numbers named for metrics.
	MetricsPorts map[string][]int
	// Possible are the possible edges (from, to) only a Secret reference
	// suggests.
	Possible [][2]string
}

// Inventory sub-bullet prefixes Go writes under a Service line.
const (
	ExposurePrefix    = "exposure:"
	MetricsPortPrefix = "metrics-port:"
)

var (
	inventoryLine = regexp.MustCompile(`^- ([A-Za-z]+)/([^/\s]+)/([^\s]+) \(source:`)
	inventoryFact = regexp.MustCompile(`^  - (exposure|metrics-port):(.+)$`)
)

// ParseInventory reads the manifest inventory lines Go writes outside the region.
func ParseInventory(doc string) Inventory {
	inv := Inventory{Workloads: map[string]bool{}, Services: map[string]bool{}, Exposure: map[string][]string{}, MetricsPorts: map[string][]int{}}
	outside := Outside(doc)
	service := ""
	for _, line := range strings.Split(outside, "\n") {
		if m := inventoryLine.FindStringSubmatch(line); m != nil {
			service = ""
			if m[1] == "Service" {
				inv.Services[m[3]] = true
				service = m[3]
			}
			inv.Workloads[m[1]+"/"+m[3]] = true
			continue
		}
		m := inventoryFact.FindStringSubmatch(line)
		switch {
		case m == nil:
			if !strings.HasPrefix(line, "  - ") {
				service = ""
			}
		case service == "":
		case m[1]+":" == ExposurePrefix:
			inv.Exposure[service] = append(inv.Exposure[service], strings.TrimSpace(m[2]))
		default:
			if port, err := strconv.Atoi(strings.TrimSpace(m[2])); err == nil {
				inv.MetricsPorts[service] = append(inv.MetricsPorts[service], port)
			}
		}
	}
	for _, match := range possibleEdgeLine.FindAllStringSubmatch(outside, -1) {
		inv.Possible = append(inv.Possible, [2]string{match[1], match[2]})
	}
	return inv
}

// Workload is a traffic workload: its name, the scenario IDs it runs, and
// those it declares knownBroken (failing on the application as deployed).
type Workload struct {
	Name        string
	Scenarios   []string
	KnownBroken []string
}

var (
	idPattern      = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	commandPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)
	httpMethod     = map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "OPTIONS": true}
)

type checker struct {
	m        Map
	findings []Finding
	byName   map[string]Component
	ops      map[string]Operation
	// knownBroken holds the probe scenarios a probe workload declares
	// knownBroken; broken holds the operations only such probes exercise.
	knownBroken map[string]bool
	broken      map[string]bool
}

func (c *checker) add(rule, hint, format string, args ...any) {
	c.findings = append(c.findings, Finding{Rule: rule, Message: fmt.Sprintf(format, args...), Hint: hint})
}

func opPaths(ops []Operation) map[string]Operation {
	out := map[string]Operation{}
	for _, op := range ops {
		out[op.ID] = op
	}
	return out
}

// Check applies the field rules and coverage rules to the map, against the
// source inventory and the traffic workloads. Findings are sorted for a stable
// report. Scenario facts (side effect, DependsOn) come from CheckScenarios.
func (m Map) Check(inv Inventory, workloads []Workload) []Finding {
	workloads = m.WithProbeMembership(workloads)
	c := &checker{m: m, byName: map[string]Component{}, ops: map[string]Operation{}, knownBroken: map[string]bool{}, broken: map[string]bool{}}
	c.schema()
	c.entries()
	c.dataRoles()
	c.inventory(inv)
	c.paths()
	c.probes(workloads)
	c.knownBrokenOperations()
	c.coverage()
	c.coverageRule(inv, workloads)
	c.unprobedShare(inv, workloads)
	c.procedures(inv)
	sort.SliceStable(c.findings, func(i, j int) bool { return c.findings[i].Rule < c.findings[j].Rule })
	return c.findings
}

func (c *checker) schema() {
	if c.m.Version != Version {
		c.add(RuleSchema, "write `version: 1`", "map version is %d; this validator reads only version %d", c.m.Version, Version)
	}
	c.clientIdentities()
	for _, comp := range c.m.Components {
		switch {
		case !idPattern.MatchString(comp.Name):
			c.add(RuleSchema, "use the workload name, lowercase letters, digits and '-'", "component name %q is not a valid logical ID", comp.Name)
			continue
		case c.byName[comp.Name].Name != "":
			c.add(RuleSchema, "component names are unique", "component %q is declared more than once", comp.Name)
			continue
		}
		c.byName[comp.Name] = comp
		for _, ev := range comp.Evidence {
			if !knownEvidence[ev] {
				c.add(RuleSchema, evidenceHint+"; omit it when the source declares the role", "component %s: evidence %q is not config, manifest or observed", comp.Name, ev)
			}
		}
	}
	edges := map[[2]string]bool{}
	for _, e := range c.m.Edges {
		label := e.From + " -> " + e.To
		_, fromOK := c.byName[e.From]
		_, toOK := c.byName[e.To]
		if !fromOK {
			c.add(RuleUnknownName, "edges connect declared components; add the component or fix the name", "edge %s: caller %q is not a component", label, e.From)
		}
		if !toOK {
			c.add(RuleUnknownName, "edges connect declared components; add the component or fix the name", "edge %s: callee %q is not a component", label, e.To)
		}
		switch {
		case e.From == e.To:
			c.add(RuleSchema, "remove the self-edge", "edge %s is a self-edge", label)
		case edges[[2]string{e.From, e.To}]:
			c.add(RuleSchema, "list each directed edge once", "edge %s is declared more than once", label)
		}
		edges[[2]string{e.From, e.To}] = true
		if len(e.Evidence) == 0 {
			c.add(RuleSchema, evidenceHint, "edge %s has no evidence", label)
		}
		for _, ev := range e.Evidence {
			if !knownEvidence[ev] {
				c.add(RuleSchema, evidenceHint, "edge %s: evidence %q is not config, manifest or observed", label, ev)
			}
		}
		if strings.TrimSpace(e.Source) == "" {
			c.add(RuleSchema, "config: the source path that declares the call; manifest: the object and field that name the callee; observed: one line saying how it was observed", "edge %s has no source", label)
		}
	}
	seenOp := map[string]bool{}
	for _, op := range c.m.Operations {
		if !idPattern.MatchString(op.ID) {
			c.add(RuleSchema, "use lowercase letters, digits and '-'", "operation id %q is not a valid logical ID", op.ID)
			continue
		}
		if seenOp[op.ID] {
			c.add(RuleSchema, "operation IDs are unique", "operation %q is declared more than once", op.ID)
			continue
		}
		seenOp[op.ID] = true
		c.ops[op.ID] = op
		if c.internalEntry(op) {
			if strings.TrimSpace(op.Entry.Path) == "" {
				c.add(RuleSchema, "an internal entry's path is the queue, job or schedule name the entry metric's route label carries", "operation %s: internal entry has no path", op.ID)
			}
		} else if op.Entry.Method == MethodExec {
			// An operation users reach over SSH: path is the command name.
			if !commandPattern.MatchString(op.Entry.Path) {
				c.add(RuleSchema, "an EXEC entry's path is the command name users run over SSH, such as receive-data", "operation %s: EXEC entry path %q is not a command name", op.ID, op.Entry.Path)
			}
		} else if !httpMethod[op.Entry.Method] {
			c.add(RuleSchema, "use an upper-case HTTP method such as GET or POST, or EXEC for a command users run over SSH", "operation %s: entry method %q is not an HTTP method or EXEC", op.ID, op.Entry.Method)
		} else if !strings.HasPrefix(op.Entry.Path, "/") {
			c.add(RuleSchema, "an HTTP entry's path starts with /", "operation %s: entry path %q does not start with /", op.ID, op.Entry.Path)
		}
		if c.internalEntry(op) {
			// background work has no port
		} else if op.Entry.Port < 1 || op.Entry.Port > 65535 || op.Entry.Service == "" {
			c.add(RuleSchema, "entry needs a service and a port in 1-65535", "operation %s: entry %+v is incomplete", op.ID, op.Entry)
		}
		if len(op.Path) == 0 {
			c.add(RuleSchema, "path lists the components the operation reaches, entry component first", "operation %s has an empty path", op.ID)
		}
	}
}

func (c *checker) dataRoles() {
	const hint = "data is {engine: postgres|mysql|mongodb|redis|memcached|consul|other, role: authoritative|derived, derived_from: [authoritative components]}"
	for _, comp := range c.m.Components {
		d := comp.Data
		if d == nil || c.byName[comp.Name].Name != comp.Name {
			continue
		}
		if !knownEngines[d.Engine] {
			c.add(RuleSchema, hint, "component %s: data engine %q is not a known engine", comp.Name, d.Engine)
		}
		switch d.Role {
		case RoleAuthoritative:
			if len(d.DerivedFrom) > 0 {
				c.add(RuleSchema, "an authoritative store is the source of truth; remove derived_from, or make the role derived", "component %s: authoritative data lists derived_from %v", comp.Name, d.DerivedFrom)
			}
		case RoleDerived:
			if comp.HoldsData {
				c.add(RuleSchema, "a derived copy refills from its sources, so it does not hold data; set holds_data: false, or make the role authoritative", "component %s: derived data cannot set holds_data: true", comp.Name)
			}
			if len(d.DerivedFrom) == 0 {
				c.add(RuleSchema, "list the authoritative components the copy is rebuilt from in derived_from", "component %s: derived data has no derived_from", comp.Name)
			}
			for _, source := range d.DerivedFrom {
				target, ok := c.byName[source]
				switch {
				case source == comp.Name:
					c.add(RuleSchema, "derived_from names the components the copy is rebuilt from", "component %s: derived_from names itself", comp.Name)
				case !ok:
					c.add(RuleUnknownName, "derived_from names declared components", "component %s: derived_from %q is not a component", comp.Name, source)
				case target.Data == nil || target.Data.Role != RoleAuthoritative:
					c.add(RuleSchema, fmt.Sprintf("declare data.role: authoritative on %s, or name its source of truth instead", source), "component %s: derived_from %s is not an authoritative data component", comp.Name, source)
				}
			}
		default:
			c.add(RuleSchema, hint, "component %s: data role %q is not authoritative or derived", comp.Name, d.Role)
		}
	}
}

func (c *checker) inventory(inv Inventory) {
	for _, comp := range c.m.Components {
		if c.byName[comp.Name].Name != comp.Name {
			continue
		}
		if !inv.Workloads[comp.Workload] {
			c.add(RuleUnknownName, "workload is Kind/name as listed in the manifest inventory above the map", "component %s: workload %q is not in the accepted source inventory", comp.Name, comp.Workload)
		}
		for _, s := range comp.Services {
			if !inv.Services[s] {
				c.add(RuleUnknownName, "services are Service names listed in the manifest inventory", "component %s: Service %q is not in the accepted source inventory", comp.Name, s)
			}
		}
	}
}

func (c *checker) servicesOf(component string) []string { return c.byName[component].Services }

func (c *checker) paths() {
	adjacent := map[string][]string{}
	for _, e := range c.m.Edges {
		adjacent[e.From] = append(adjacent[e.From], e.To)
	}
	for _, op := range c.m.Operations {
		if c.ops[op.ID].ID != op.ID || len(op.Path) == 0 {
			continue
		}
		in := map[string]bool{}
		for _, name := range op.Path {
			if _, ok := c.byName[name]; !ok {
				c.add(RuleUnknownName, "path lists declared components; add the component or fix the name", "operation %s: path component %q is not a component", op.ID, name)
				continue
			}
			in[name] = true
		}
		if !in[op.Path[0]] {
			continue
		}
		if !slicesContains(c.servicesOf(op.Path[0]), op.Entry.Service) {
			c.add(RulePathMismatch, fmt.Sprintf("entry.service must be one of the Services of %s: %v", op.Path[0], c.servicesOf(op.Path[0])), "operation %s: entry service %q is not a Service of its first path component %s", op.ID, op.Entry.Service, op.Path[0])
		}
		reached := map[string]bool{op.Path[0]: true}
		queue := []string{op.Path[0]}
		for len(queue) > 0 {
			next := queue[0]
			queue = queue[1:]
			for _, to := range adjacent[next] {
				if in[to] && !reached[to] {
					reached[to] = true
					queue = append(queue, to)
				}
			}
		}
		for _, name := range op.Path {
			if in[name] && !reached[name] {
				c.add(RulePathMismatch, "add the call edge that reaches it, or remove it from the path", "operation %s: component %s is on the path but no chain of edges inside the path reaches it from %s", op.ID, name, op.Path[0])
			}
		}
	}
}

func (c *checker) probes(workloads []Workload) {
	holder := map[string][]string{} // scenario -> probe workloads listing it
	listed := map[string]bool{}
	byKind := map[string]string{}
	for kind, name := range WorkloadForKind {
		byKind[name] = kind
	}
	present := map[string]bool{}
	for _, w := range workloads {
		present[w.Name] = true
		if _, ok := byKind[w.Name]; !ok {
			continue
		}
		for _, id := range w.Scenarios {
			holder[id] = append(holder[id], w.Name)
		}
		for _, id := range w.KnownBroken {
			c.knownBroken[id] = true
		}
	}
	seen := map[string]bool{}
	for _, p := range c.m.Probes {
		if seen[p.Scenario] {
			c.add(RuleSchema, "one probe entry per scenario", "probe %q is declared more than once", p.Scenario)
			continue
		}
		seen[p.Scenario] = true
		listed[p.Scenario] = true
		want, kindOK := WorkloadForKind[p.Kind]
		if !kindOK {
			c.add(RuleSchema, "kind is call, write-read or read-later", "probe %s: kind %q is unknown", p.Scenario, p.Kind)
		}
		if len(p.Operations) == 0 {
			c.add(RuleSchema, "list the operations the probe's steps exercise", "probe %s lists no operations", p.Scenario)
		}
		writes, holds := false, false
		for _, id := range p.Operations {
			op, ok := c.ops[id]
			if !ok {
				c.add(RuleUnknownName, "probes list declared operations; add the operation or fix the name", "probe %s: operation %q is not declared", p.Scenario, id)
				continue
			}
			writes = writes || op.Writes
			for _, name := range op.Path {
				holds = holds || c.byName[name].HoldsData
			}
		}
		if p.Kind == KindWriteRead && !writes {
			c.add(RuleSchema, "include an operation with writes: true, or make the probe kind call", "probe %s is write-read but none of its operations writes", p.Scenario)
		}
		if p.Kind == KindReadLater && !holds {
			c.add(RuleSchema, "a read-later probe must reach a holds_data component; include the operation that reads it", "probe %s is read-later but its path holds no holds_data component", p.Scenario)
		}
		in := holder[p.Scenario]
		switch {
		case len(in) == 0 && kindOK && !present[want]:
			c.add(RuleSchema, fmt.Sprintf("create .sdo/diagnostics/traffic/workloads/%s.yaml (apiVersion sdo.dev/v1alpha1, kind TrafficWorkload, name %s, purpose health-probe, timeouts and slo as in probe-call.yaml); it needs no scenario list: this probe line places the scenario there", want, want), "probe %s is in none of the workloads probe-call, probe-write, probe-read-later", p.Scenario)
		case len(in) == 0:
			c.add(RuleSchema, fmt.Sprintf("add the scenario to health-probe workload %s, or remove the probe entry", want), "probe %s is in none of the workloads probe-call, probe-write, probe-read-later", p.Scenario)
		case len(in) > 1:
			c.add(RuleSchema, "a scenario belongs to exactly one of the three workloads", "probe %s is listed in several probe workloads: %s", p.Scenario, strings.Join(in, ", "))
		case kindOK && in[0] != want:
			c.add(RuleSchema, fmt.Sprintf("move the scenario to workload %s or change the probe kind to %s", want, byKind[in[0]]), "probe %s has kind %s but runs in workload %s (kind %s belongs in %s)", p.Scenario, p.Kind, in[0], p.Kind, want)
		}
	}
	for id, in := range holder {
		if !listed[id] {
			c.add(RuleSchema, "add a probe entry (scenario, kind, operations) to the map", "scenario %s in workload %s has no probe entry in the application map", id, strings.Join(in, ", "))
		}
	}
}

// knownBrokenOperations finds the operations that only knownBroken probes
// exercise. Such an operation is covered without a gated probe, so each
// knownBroken probe must exercise one, and they may be at most half of the
// operations: a broken-at-baseline declaration never hides a working one.
func (c *checker) knownBrokenOperations() {
	gated := map[string]bool{}
	for _, p := range c.m.Probes {
		if !c.knownBroken[p.Scenario] {
			for _, id := range p.Operations {
				gated[id] = true
			}
		}
	}
	for _, p := range c.m.Probes {
		if !c.knownBroken[p.Scenario] {
			continue
		}
		own := false
		for _, id := range p.Operations {
			if _, ok := c.ops[id]; ok && !gated[id] {
				c.broken[id], own = true, true
			}
		}
		if !own {
			c.add(RuleKnownBroken, "a knownBroken probe exercises an operation that is broken in the application; when its operations work, fix the scenario so it passes", "probe %s is knownBroken but a gated probe already exercises every operation it lists (%s)", p.Scenario, strings.Join(p.Operations, ", "))
		}
	}
	if len(c.broken) > 0 && 2*len(c.broken) > len(c.ops) {
		var ids []string
		for id := range c.broken {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		c.add(RuleKnownBroken, "declare knownBroken only for operations broken in the application as deployed; check that the probes match the live application", "%d of %d operations are known-broken (%s); at most half may be", len(c.broken), len(c.ops), strings.Join(ids, ", "))
	}
}

func (c *checker) coverage() {
	inKind := func(kind string) map[string]bool {
		out := map[string]bool{}
		for _, p := range c.m.Probes {
			if p.Kind == kind && !c.knownBroken[p.Scenario] {
				for _, id := range p.Operations {
					out[id] = true
				}
			}
		}
		return out
	}
	call, write := inKind(KindCall), inKind(KindWriteRead)
	for _, op := range c.m.Operations {
		if c.broken[op.ID] {
			continue
		}
		if !call[op.ID] && !write[op.ID] {
			c.add(RuleUncoveredOp, fmt.Sprintf("add a `call` probe scenario (workload %s) that exercises operation %s", WorkloadForKind[KindCall], op.ID), "operation %s is in no call or write-read probe", op.ID)
		}
		if op.Writes && !write[op.ID] {
			c.add(RuleUncoveredWrite, fmt.Sprintf("add a `write-read` probe scenario (workload %s) that performs operation %s and reads the data back", WorkloadForKind[KindWriteRead], op.ID), "writing operation %s is in no write-read probe", op.ID)
		}
	}
	readLater := map[string]bool{}
	for _, p := range c.m.Probes {
		if p.Kind != KindReadLater || c.knownBroken[p.Scenario] {
			continue
		}
		for _, id := range p.Operations {
			for _, name := range c.ops[id].Path {
				readLater[name] = true
			}
		}
	}
	written := map[string][]string{}
	reached := map[string][]string{}
	for _, op := range c.m.Operations {
		for _, a := range op.Path {
			reached[a] = append(reached[a], op.ID)
			if op.Writes && !c.broken[op.ID] {
				written[a] = append(written[a], op.ID)
			}
		}
	}
	// Data is a read-later obligation only when an operation other than its
	// writer reaches it: data a write stores and no other operation reads
	// back cannot be read later by any probe.
	readBack := func(name string) bool {
		for _, id := range reached[name] {
			if len(written[name]) != 1 || written[name][0] != id {
				return true
			}
		}
		return false
	}
	for _, comp := range c.m.Components {
		if comp.HoldsData && len(written[comp.Name]) > 0 && !readLater[comp.Name] && readBack(comp.Name) {
			c.add(RuleUncoveredData, fmt.Sprintf("add a `read-later` probe scenario (workload %s) that reads back, in a later iteration, data written earlier through %s", WorkloadForKind[KindReadLater], strings.Join(dedupe(written[comp.Name]), ", ")), "data component %s (written by %s) is on no read-later probe path", comp.Name, strings.Join(dedupe(written[comp.Name]), ", "))
		}
	}
}

// Scenario is what the compiled traffic catalog says about a scenario.
type Scenario struct {
	ID         string
	SideEffect string
	DependsOn  []string
	// SetupSteps counts the setup steps that create the scenario's own data.
	SetupSteps int
	// StatusOnly is true when no step checks more than the response status.
	StatusOnly bool
	// Users are the names of the probe users the scenario signs in as.
	Users []string
	// NeedsProbeToken is true when any of the users requests a provisioned token.
	NeedsProbeToken bool
	// KnownBroken is true when the scenario's workload declares it
	// knownBroken: it is not a gated probe.
	KnownBroken bool
	// ExistingRecords are the steps marked as reading records the probe did
	// not create.
	ExistingRecords []ExistingRecordsStep
	// WaitsForEffect is true when a step waits for an asynchronous effect
	// (traffic.Eventually).
	WaitsForEffect bool
}

// ExistingRecordsStep is the compiled fact about one marked step.
type ExistingRecordsStep struct {
	Name string
	// ChecksContent is true when the step checks the shape of the records.
	ChecksContent bool
	// OwnKeys are the State keys the step templates that a write step of the
	// scenario saved.
	OwnKeys []string
}

// CheckScenarios applies the rules that need the compiled scenarios: each
// probe's side effect matches its kind, and its DependsOn names a Service of
// every component on the probe's path and none outside it; a read-later
// scenario creates the data it reads in its own setup steps; no probe checks
// only statuses; probe users are provisioned by the map's probe-identity
// procedure.
func (m Map) CheckScenarios(scenarios []Scenario) []Finding {
	c := &checker{m: m, byName: map[string]Component{}, ops: opPaths(m.Operations)}
	for _, comp := range m.Components {
		c.byName[comp.Name] = comp
	}
	byID := map[string]Scenario{}
	for _, s := range scenarios {
		byID[s.ID] = s
	}
	for _, p := range m.Probes {
		s, ok := byID[p.Scenario]
		if !ok {
			c.add(RuleSchema, "define the scenario in the traffic generators, or remove the probe entry", "probe %s is not a scenario of the traffic generators", p.Scenario)
			continue
		}
		switch p.Kind {
		case KindWriteRead:
			if s.SideEffect != "idempotent-write" && s.SideEffect != "write-with-cleanup" {
				c.add(RuleSchema, "a write-read scenario declares SideEffect idempotent-write or write-with-cleanup", "probe %s is write-read but scenario side effect is %q", p.Scenario, s.SideEffect)
			}
		case KindReadLater:
			if s.SideEffect != "read" {
				c.add(RuleSchema, "a read-later scenario declares SideEffect read", "probe %s is read-later but scenario side effect is %q", p.Scenario, s.SideEffect)
			}
			if s.SetupSteps == 0 {
				c.add(RuleSchema, "write the fixture the scenario reads in its Setup steps, through the application's own write operation, with the Marker and an ensure step (OrExisting); never rely on data set up by hand", "probe %s is read-later but its scenario has no setup steps, so on a freshly deployed application nothing creates the data it reads", p.Scenario)
			}
		}
		if s.StatusOnly {
			c.add(RuleSchema, "check the content the healthy application returns: the exact value a write chose (JSONEquals), the exact set of the probe's own data (ExactSet), the shape of every returned member (Each), or at least a text it always contains", "probe %s: its scenario checks only the status of every step, so a wrong or empty answer passes", p.Scenario)
		}
		path := map[string]bool{}
		for _, id := range p.Operations {
			for _, name := range c.ops[id].Path {
				path[name] = true
			}
		}
		onPath := map[string]string{}
		var names []string
		for name := range path {
			names = append(names, name)
		}
		sort.Strings(names)
		depends := map[string]bool{}
		for _, d := range s.DependsOn {
			depends[d] = true
		}
		for _, name := range names {
			services := c.byName[name].Services
			for _, svc := range services {
				onPath[svc] = name
			}
			if len(services) > 0 && !anyIn(services, depends) {
				c.add(RulePathMismatch, fmt.Sprintf("add a Service of %s, such as %q, to the scenario's DependsOn", name, services[0]), "probe %s: DependsOn names no Service of component %s, which is on its path (operations %s)", p.Scenario, name, strings.Join(p.Operations, ", "))
			}
		}
		for _, d := range s.DependsOn {
			if _, ok := onPath[d]; !ok {
				c.add(RulePathMismatch, "DependsOn lists only Services of components on the probe's path; remove it, or add the operation that reaches it to the probe", "probe %s: DependsOn names Service %q, which belongs to no component on the probe's path (path: %s)", p.Scenario, d, strings.Join(names, ", "))
			}
		}
	}
	c.checkProbeUsers(scenarios)
	c.recordsRule(byID)
	c.effectRule(byID)
	sort.SliceStable(c.findings, func(i, j int) bool { return c.findings[i].Rule < c.findings[j].Rule })
	return c.findings
}

// effectRule holds every operation that sets off background work (one with
// triggers, or an internal operation) to a probe that observes the work:
// background work changes what users see only after the request that started
// it returned, so a synchronous read-back passes while the worker is stopped
// or backed up. Some gated probe that lists the operation must wait for the
// effect in a traffic.Eventually step, and must perform a user operation (one
// that is not internal): an internal operation enters at no user entry, so
// only the user action that hands the work off makes the probe a user test
// that opens incidents.
func (c *checker) effectRule(byID map[string]Scenario) {
	for _, op := range c.m.Operations {
		internal := c.m.Internal(op)
		if (!internal && len(op.Triggers) == 0) || c.broken[op.ID] {
			continue
		}
		var listed []string
		observed := false
		for _, p := range c.m.Probes {
			s, ok := byID[p.Scenario]
			if !ok || s.KnownBroken || !slicesContains(p.Operations, op.ID) {
				continue
			}
			listed = append(listed, p.Scenario)
			user := !internal
			for _, id := range p.Operations {
				if other, ok := c.ops[id]; ok && !c.m.Internal(other) {
					user = true
				}
			}
			observed = observed || (s.WaitsForEffect && user)
		}
		if observed || len(listed) == 0 {
			continue // an operation in no probe is map.uncovered-operation
		}
		work := strings.Join(op.Triggers, ", ")
		if internal {
			work = "its own"
		}
		c.add(RuleEffectUnobserved, "in a probe that performs the user operation handing the work off, read the work's effect (a status that moves on, a result that becomes readable) in a step wrapped in traffic.Eventually, so the probe fails when the work stops or falls behind", "operation %s sets off background work (%s), but no probe that lists it (%s) performs a user operation and waits for the work's effect, so a stopped or backed-up worker passes", op.ID, work, strings.Join(listed, ", "))
	}
}

// recordsRule requires, for a map with a data component, at least one gated
// probe with a step marked as reading existing records that checks their
// shape and templates no key the scenario itself wrote. The map-level
// no_user_records is the only escape and is recorded as a note.
func (c *checker) recordsRule(byID map[string]Scenario) {
	var stores []string
	for _, comp := range c.m.Components {
		if comp.HoldsData {
			stores = append(stores, comp.Name)
		}
	}
	if len(stores) == 0 {
		return
	}
	var problems []string
	valid := false
	for _, p := range c.m.Probes {
		s, ok := byID[p.Scenario]
		if !ok || s.KnownBroken {
			continue
		}
		for _, step := range s.ExistingRecords {
			switch {
			case !step.ChecksContent:
				problems = append(problems, fmt.Sprintf("step %s of probe %s has no valid member pattern", step.Name, p.Scenario))
			case len(step.OwnKeys) > 0:
				problems = append(problems, fmt.Sprintf("step %s of probe %s templates %s, which the scenario's own write steps saved", step.Name, p.Scenario, strings.Join(step.OwnKeys, ", ")))
			default:
				valid = true
			}
		}
	}
	reason := strings.TrimSpace(c.m.NoUserRecords)
	switch {
	case valid:
	case reason != "":
		c.add(RuleNoUserRecords, "note only: no probe reads records users made; the designer recorded why", "the map records no user records to read: %s", reason)
	default:
		message := fmt.Sprintf("the map holds data (%s) but no gated probe has a step that reads existing records the probe did not write", strings.Join(stores, ", "))
		if len(problems) > 0 {
			message += " (" + strings.Join(problems, "; ") + ")"
		}
		c.add(RuleRecordsUnread, "in a call or read-later probe, build one step with ReadsExistingRecords(path, field, pattern): it lists records users made (an empty list passes) and must not template a key the scenario's own write steps saved (open ids saved by a list step instead); only when users keep no records set `no_user_records: <why>` at the top level of the map", "%s", message)
	}
}

func anyIn(items []string, set map[string]bool) bool {
	for _, item := range items {
		if set[item] {
			return true
		}
	}
	return false
}

func slicesContains(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func dedupe(items []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, item := range items {
		if !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
	}
	return out
}

// PossibleEdgePrefix starts each line of the architecture text, outside the
// map, that lists a call only a Secret reference suggests.
const PossibleEdgePrefix = "- possible edge: "

var possibleEdgeLine = regexp.MustCompile(`(?m)^- possible edge: ([a-z0-9-]+) -> ([a-z0-9-]+) \((.*)\)$`)

// CheckPossibleEdges notes each possible edge the architecture text lists
// outside the map that the map has not adopted as an edge: a dependency whose
// address only a Secret holds, which no probe or link covers until the
// designer confirms and maps it.
func (m Map) CheckPossibleEdges(doc string) []Finding {
	mapped := map[[2]string]bool{}
	for _, e := range m.Edges {
		mapped[[2]string{e.From, e.To}] = true
	}
	var out []Finding
	for _, match := range possibleEdgeLine.FindAllStringSubmatch(Outside(doc), -1) {
		if mapped[[2]string{match[1], match[2]}] {
			continue
		}
		out = append(out, Finding{Rule: RulePossibleEdge, Message: fmt.Sprintf("possible edge %s -> %s (%s) is not in the map", match[1], match[2], match[3]), Hint: "note only: confirm the call on the live application and add the edge, so probes and link checks cover it"})
	}
	return out
}

// NeedsExistingRecords reports whether acceptance must see a marked step
// return a record the probe did not write: the map holds data and does not
// declare no_user_records.
func (m Map) NeedsExistingRecords() bool {
	if strings.TrimSpace(m.NoUserRecords) != "" {
		return false
	}
	for _, comp := range m.Components {
		if comp.HoldsData {
			return true
		}
	}
	return false
}

// clientIdentities checks the client_identities list: each names the
// identity, its kind and its evidence, names are unique, and a map that lists
// identities does not also say it has none.
func (c *checker) clientIdentities() {
	seen := map[string]bool{}
	for _, identity := range c.m.ClientIdentities {
		switch {
		case strings.TrimSpace(identity.Name) == "" || strings.TrimSpace(identity.Kind) == "" || strings.TrimSpace(identity.Evidence) == "":
			c.add(RuleSchema, "give each client identity a name (as the application knows it, never a credential), a kind and evidence (goal, config, manifest or observed)", "client identity %q lacks a name, kind or evidence", identity.Name)
		case seen[identity.Name]:
			c.add(RuleSchema, "list each client identity once", "client identity %q is listed more than once", identity.Name)
		}
		seen[identity.Name] = true
	}
	if len(c.m.ClientIdentities) > 0 && strings.TrimSpace(c.m.NoClientIdentities) != "" {
		c.add(RuleSchema, "list the client identities or say why there are none, not both", "the map lists client identities and also sets no_client_identities")
	}
}
