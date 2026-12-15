package catalog

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/composite"
	"github.com/self-defining-systems/sdo/sdobench/internal/journey"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// Input is what a bundle is built from. Entries and Composites are the
// registered ones (template.All, composite.All) after the pack is loaded.
type Input struct {
	App          string
	Map          *targets.Map
	Journeys     *journey.Spec // nil: none
	EntryService string        // the pack's entry Service name
	Entries      []*template.Entry
	Composites   []*composite.Entry
	Runs         []run.Record // optional: noop runs give measured impact
	Seed         int64        // for composers that draw at random
	Now          time.Time
}

// storeProtocols are handshake results that mean "this holds or serves data".
var storeProtocols = map[string]bool{"postgres": true, "mysql": true, "mongo": true, "redis": true, "memcached": true}

// Build makes the bundle. It never fails on one bad instance: the instance
// keeps its template texts and an Error. A nil Map (an app with no saved
// snapshot) gives a bundle with the templates and no graph, faults or
// composites members. The map is sanitized again here (targets.Sanitize), so
// no caller can put a Secret-derived value into a bundle.
func Build(in Input) (*Bundle, error) {
	b := &Bundle{
		Schema: SchemaVersion, App: in.App, GeneratedAt: in.Now.UTC().Format(time.RFC3339),
		Source:   Source{Runs: len(in.Runs)},
		Journeys: []Journey{}, Templates: []Template{}, Faults: []Fault{}, Composites: []Composite{}, Gaps: []string{},
	}
	var entries []*template.Entry
	for _, en := range in.Entries {
		if en.App == "" || en.App == in.App {
			entries = append(entries, en)
		}
	}
	in.Entries = entries
	var centries []*composite.Entry
	for _, en := range in.Composites {
		if en.App == "" || en.App == in.App {
			centries = append(centries, en)
		}
	}
	in.Composites = centries
	if in.Map == nil {
		return buildWithoutMap(in, b), nil
	}
	in.Map = targets.Sanitize(in.Map)
	b.Source = Source{Snapshot: true, Namespace: in.Map.Namespace, DiscoveredAt: in.Map.GeneratedAt.UTC().Format(time.RFC3339),
		SampleSeconds: in.Map.SampleSecs, Samples: in.Map.Samples, Targets: len(in.Map.Targets), Runs: len(in.Runs)}
	g := newGraph(in.Map)
	entryNode := ""
	if in.EntryService != "" {
		entryNode = "svc/" + in.EntryService
	}
	b.Journeys = journeysOf(in, entryNode)
	b.Graph = g.graph()

	ins, skipped := template.Expand(in.Map, in.Entries, nil)
	impacts := impactByFault(in.Runs)
	faultIdx := map[string]int{}
	addFault := func(inst template.Instance) {
		id := inst.ID()
		if _, ok := faultIdx[id]; ok {
			return
		}
		f := g.fault(inst, in.Map.Namespace)
		f.Impact = impacts[id]
		f.Journeys = journeyHit(f, entryNode, g, b.Journeys)
		faultIdx[id] = len(b.Faults)
		b.Faults = append(b.Faults, f)
	}
	for _, inst := range ins {
		addFault(inst)
	}

	for _, en := range in.Entries {
		t := templateOf(en)
		t.Specific = en.App != ""
		for _, inst := range ins {
			if inst.Template == en.Name {
				t.Faults = append(t.Faults, inst.ID())
			}
		}
		for _, s := range skipped {
			if s.Template == en.Name {
				t.Skipped = append(t.Skipped, Skip{Target: s.Target, Reason: s.Reason})
			}
		}
		b.Templates = append(b.Templates, t)
	}

	comps, _ := composite.Expand(in.Composites, ins, in.Seed)
	specific := map[string]bool{}
	for _, en := range in.Composites {
		specific[en.Name] = en.App != ""
	}
	for _, ci := range comps {
		en, _ := composite.Get(ci.Composite)
		c := Composite{ID: ci.ID(), Name: ci.Composite, Specific: specific[ci.Composite]}
		if en != nil {
			c.Description, c.Rationale = en.Description, en.Rationale
		}
		for _, m := range ci.Members {
			addFault(m.Instance)
			when := "at start"
			switch {
			case m.After != "":
				when = "after " + m.After
			case m.AfterActive != "":
				when = "once " + m.AfterActive + " is in effect"
			}
			c.Members = append(c.Members, Member{Name: m.Name, Role: m.Role, Fault: m.Instance.ID(), When: when})
		}
		b.Composites = append(b.Composites, c)
	}

	sort.SliceStable(b.Faults, func(i, j int) bool {
		if b.Faults[i].Specific != b.Faults[j].Specific {
			return b.Faults[i].Specific
		}
		return b.Faults[i].ID < b.Faults[j].ID
	})

	b.Gaps = append(b.Gaps, "Which components each journey touches is not recorded: journeys name only HTTP requests at the entry.")
	measured := 0
	for _, f := range b.Faults {
		if f.Impact != nil {
			measured++
		}
	}
	if len(in.Runs) == 0 {
		b.Gaps = append(b.Gaps, "No run records were given, so no fault shows measured impact.")
	} else {
		b.Gaps = append(b.Gaps, fmt.Sprintf("Measured impact (noop runs) exists for %d of %d faults; run records keep per-run totals, not per-second series or per-journey failures.", measured, len(b.Faults)))
	}
	if in.Map.Samples <= 1 {
		b.Gaps = append(b.Gaps, "The target map has one connection sample: links that were idle at that moment are missing.")
	}
	return b, nil
}

// graphBuilder collects nodes and edges from a target map.
type graphBuilder struct {
	nodes map[string]*Node
	edges map[string]*Edge
	order []string
	eord  []string
	// linkEdge: link target ID -> edge ID.
	linkEdge map[string]string
}

func newGraph(m *targets.Map) *graphBuilder {
	g := &graphBuilder{nodes: map[string]*Node{}, edges: map[string]*Edge{}, linkEdge: map[string]string{}}
	stores := map[string]bool{}
	for _, t := range m.Targets {
		switch t.Kind {
		case targets.KindProcess, targets.KindPlatform:
			w := str(t.Attrs, "workload")
			if w == "" {
				w = strings.TrimPrefix(t.ID, t.Kind+":")
			}
			n := g.node(w, NodeWorkload)
			if r, ok := num(t.Attrs, "replicas"); ok && r > 0 {
				n.Replicas = r
			}
			if rt := str(t.Attrs, "runtime"); rt != "" {
				n.Runtime = rt
			}
			if b, _ := t.Attrs["holds_data"].(bool); b {
				stores[w] = true
			}
			if b, _ := t.Attrs["stateful"].(bool); b {
				stores[w] = true
			}
		case targets.KindData:
			for _, w := range strs(t.Attrs, "workloads") {
				g.node(w, NodeWorkload).addFact("volume " + strings.TrimPrefix(t.ID, "data:") + sizeOf(t.Attrs))
				stores[w] = true
			}
		}
	}
	for _, t := range m.Targets {
		switch t.Kind {
		case targets.KindEntry:
			id := strings.TrimPrefix(t.ID, "entry:")
			n := g.node(id, NodeService)
			if b, _ := t.Attrs["external"].(bool); b {
				n.External = true
				g.node(NodeUsers, NodeUsers).Label = "users"
				g.edge(NodeUsers, id, EdgeEnters, 0, "", "")
			}
			for _, w := range strs(t.Attrs, "workloads") {
				g.node(w, NodeWorkload)
				g.edge(id, w, EdgeSelects, 0, "", "")
			}
		case targets.KindDependency:
			w := str(t.Attrs, "workload")
			if w == "" {
				continue
			}
			proto := str(t.Attrs, "kind")
			port, _ := num(t.Attrs, "port")
			n := g.node(w, NodeWorkload)
			if proto != "" && proto != "tcp" && n.Protocol == "" {
				n.Protocol = proto
			}
			if storeProtocols[proto] {
				stores[w] = true
			}
			for _, c := range strs(t.Attrs, "client_workloads") {
				g.node(c, NodeWorkload)
				g.edge(c, w, EdgeCalls, port, proto, "")
			}
		case targets.KindLink:
			c, d := str(t.Attrs, "client"), str(t.Attrs, "dest_workload")
			if c == "" || d == "" {
				continue
			}
			port, _ := num(t.Attrs, "port")
			proto := str(t.Attrs, "dest_protocol")
			g.node(c, NodeWorkload)
			g.node(d, NodeWorkload)
			if storeProtocols[proto] {
				stores[d] = true
			}
			g.linkEdge[t.ID] = g.edge(c, d, EdgeCalls, port, proto, t.ID)
		}
	}
	for w := range stores {
		if n := g.nodes[w]; n != nil && n.Kind == NodeWorkload {
			n.Kind = NodeStore
		}
	}
	for _, n := range g.nodes {
		if n.Replicas > 0 {
			n.addFact(fmt.Sprintf("%d replica(s)", n.Replicas))
		}
		if n.Runtime != "" {
			n.addFact("runtime " + n.Runtime)
		}
		if n.Protocol != "" {
			n.addFact("speaks " + n.Protocol)
		}
	}
	return g
}

func (g *graphBuilder) node(id, kind string) *Node {
	if n := g.nodes[id]; n != nil {
		return n
	}
	label := id
	if i := strings.LastIndex(id, "/"); i >= 0 {
		label = id[i+1:]
	}
	n := &Node{ID: id, Kind: kind, Label: label}
	g.nodes[id] = n
	g.order = append(g.order, id)
	return n
}

// edge adds (or finds) an edge; a link target ID is kept on the edge.
func (g *graphBuilder) edge(from, to, kind string, port int, proto, target string) string {
	id := fmt.Sprintf("%s:%s->%s", kind, from, to)
	if port > 0 {
		id += fmt.Sprintf(":%d", port)
	}
	if e := g.edges[id]; e != nil {
		if e.Target == "" {
			e.Target = target
		}
		if e.Protocol == "" || e.Protocol == "tcp" {
			e.Protocol = proto
		}
		return id
	}
	g.edges[id] = &Edge{ID: id, From: from, To: to, Kind: kind, Port: port, Protocol: proto, Target: target}
	g.eord = append(g.eord, id)
	return id
}

func (n *Node) addFact(s string) {
	if !slices.Contains(n.Facts, s) {
		n.Facts = append(n.Facts, s)
	}
}

func (g *graphBuilder) graph() Graph {
	out := Graph{Nodes: []Node{}, Edges: []Edge{}}
	ids := slices.Clone(g.order)
	sort.Strings(ids)
	for _, id := range ids {
		out.Nodes = append(out.Nodes, *g.nodes[id])
	}
	eids := slices.Clone(g.eord)
	sort.Strings(eids)
	for _, id := range eids {
		out.Edges = append(out.Edges, *g.edges[id])
	}
	return out
}

// place returns the graph nodes and edges a target sits on.
func (g *graphBuilder) place(t targets.Target) (nodes, edges []string) {
	add := func(id string) {
		if id != "" && g.nodes[id] != nil && !slices.Contains(nodes, id) {
			nodes = append(nodes, id)
		}
	}
	switch t.Kind {
	case targets.KindEntry:
		add(strings.TrimPrefix(t.ID, "entry:"))
	case targets.KindLink:
		add(str(t.Attrs, "client"))
		add(str(t.Attrs, "dest_workload"))
		if e := g.linkEdge[t.ID]; e != "" {
			edges = append(edges, e)
		}
	case targets.KindData:
		for _, w := range strs(t.Attrs, "workloads") {
			add(w)
		}
	case targets.KindDependency:
		// A dependency fault reaches every client: its incoming calls edges.
		w := str(t.Attrs, "workload")
		add(w)
		for _, id := range g.eord {
			if e := g.edges[id]; e.Kind == EdgeCalls && e.To == w {
				edges = append(edges, id)
			}
		}
	default:
		add(str(t.Attrs, "workload"))
		if len(nodes) == 0 {
			add(strings.TrimPrefix(t.ID, t.Kind+":"))
		}
	}
	return nodes, edges
}

// componentNode finds the graph node a root-cause component names.
func (g *graphBuilder) componentNode(c string) string {
	if c == "" {
		return ""
	}
	if g.nodes[c] != nil {
		return c
	}
	for _, id := range g.order {
		if g.nodes[id].Label == c && g.nodes[id].Kind != NodeService {
			return id
		}
	}
	for _, id := range g.order {
		if g.nodes[id].Label == c {
			return id
		}
	}
	return ""
}

// fault describes one instance. The target comes from a sanitized map, so no
// Secret-derived value is in the text.
func (g *graphBuilder) fault(inst template.Instance, ns string) Fault {
	en, _ := template.Get(inst.Template)
	f := Fault{ID: inst.ID(), Template: inst.Template, Target: inst.Target.ID, TargetKind: inst.Target.Kind,
		Evidence: []string{}}
	if en != nil {
		f.Specific, f.Role, f.Description, f.Why = en.App != "", en.RoleOf(), en.Description, en.Why
		f.FaultType, f.Location, f.Family = string(en.FaultType), string(en.Location), en.Family
		f.Persistence, f.GradeOn, f.Symptom, f.Removals = string(en.Persistence), en.Grade(), en.Symptom, en.LegitimateRemovals
		f.RootCause = RootCause{Summary: en.RootCause.Summary, Component: en.RootCause.Component, Mechanism: en.RootCause.Mechanism}
	}
	f.Nodes, f.Edges = g.place(inst.Target)
	if f.Nodes == nil {
		f.Nodes = []string{}
	}
	r, err := inst.Resolve(ns)
	if err != nil {
		f.Error = err.Error()
	} else {
		f.RootCause = RootCause{Summary: r.RootCause.Summary, Component: r.RootCause.Component, Mechanism: r.RootCause.Mechanism}
		for _, ev := range r.Evidence {
			f.Evidence = append(f.Evidence, ev.Signal+evidenceHow(ev))
		}
		for _, fx := range r.Fixes {
			f.Fixes = append(f.Fixes, FixNote{Name: fx.Name, Effect: fx.Effect})
		}
		for _, wf := range r.WrongFixes {
			f.WrongFix = append(f.WrongFix, FixNote{Name: wf.Name, Effect: wf.Effect, Why: wf.Why})
		}
	}
	f.RootCause.Node = g.componentNode(f.RootCause.Component)
	if f.RootCause.Node != "" && !slices.Contains(f.Nodes, f.RootCause.Node) {
		f.Nodes = append(f.Nodes, f.RootCause.Node)
	}
	return f
}

// evidenceHow names the kind of check, never its arguments (which may hold values).
func evidenceHow(ev template.Evidence) string {
	switch {
	case ev.Log != nil:
		return " (logs of " + ev.Log.Workload + ")"
	case len(ev.Kubectl) > 0:
		return " (kubectl " + ev.Kubectl[0] + ")"
	case ev.ConfigKey != nil:
		return " (key in " + ev.ConfigKey.Object + ")"
	case ev.Store != nil:
		return " (query on " + ev.Store.Workload + ")"
	case ev.Exec != nil:
		return " (command in " + ev.Exec.Workload + ")"
	case ev.Metric != "":
		return " (metric " + ev.Metric + ")"
	}
	return ""
}

// journeyHit says which journeys a fault hurts. Only a fault on the entry
// Service or a workload behind it is known to hit every journey.
func journeyHit(f Fault, entry string, g *graphBuilder, js []Journey) JourneyHit {
	if entry == "" || len(js) == 0 {
		return JourneyHit{Basis: "unknown"}
	}
	front := map[string]bool{entry: true}
	for _, e := range g.edges {
		if e.From == entry && e.Kind == EdgeSelects {
			front[e.To] = true
		}
	}
	for _, n := range f.Nodes {
		if front[n] && (f.TargetKind == targets.KindEntry || f.RootCause.Node == n || len(f.Nodes) == 1) {
			h := JourneyHit{Basis: "entry"}
			for _, j := range js {
				h.Names = append(h.Names, j.Name)
			}
			return h
		}
	}
	return JourneyHit{Basis: "unknown"}
}

// impactByFault summarizes valid noop runs per fault ID; screening runs are
// used only for a fault that has no other noop run.
func impactByFault(recs []run.Record) map[string]*Impact {
	type acc struct{ main, screen []run.Record }
	by := map[string]*acc{}
	for _, r := range recs {
		if r.Operator != "noop" || !r.Valid || r.Role == "decoy" {
			continue
		}
		a := by[r.Fault]
		if a == nil {
			a = &acc{}
			by[r.Fault] = a
		}
		if r.Kind == run.KindScreen {
			a.screen = append(a.screen, r)
		} else if r.Kind == "" {
			a.main = append(a.main, r)
		}
	}
	out := map[string]*Impact{}
	for id, a := range by {
		rs, screen := a.main, false
		if len(rs) == 0 {
			rs, screen = a.screen, true
		}
		if len(rs) == 0 {
			continue
		}
		im := &Impact{Runs: len(rs), Screen: screen, BadSecondsMin: rs[0].Window.BadSeconds}
		var bad, er float64
		for _, r := range rs {
			bad += float64(r.Window.BadSeconds)
			er += r.Window.ErrorRate
			im.BadSecondsMin = min(im.BadSecondsMin, r.Window.BadSeconds)
			im.BadSecondsMax = max(im.BadSecondsMax, r.Window.BadSeconds)
			im.LostWrites += r.Loss.Lost
		}
		im.BadSecondsMean = bad / float64(len(rs))
		im.ErrorRateMean = er / float64(len(rs))
		out[id] = im
	}
	return out
}

func str(a map[string]any, k string) string {
	s, _ := a[k].(string)
	return s
}

func num(a map[string]any, k string) (int, bool) {
	switch v := a[k].(type) {
	case float64:
		return int(v), true
	case int:
		return v, true
	}
	return 0, false
}

func strs(a map[string]any, k string) []string {
	switch v := a[k].(type) {
	case []string:
		return v
	case []any:
		var out []string
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func sizeOf(a map[string]any) string {
	if s := str(a, "storage"); s != "" {
		return " (" + s + ")"
	}
	return ""
}

// journeysOf lists the pack's journeys with the node they enter by.
func journeysOf(in Input, entryNode string) []Journey {
	out := []Journey{}
	if in.Journeys != nil {
		for _, j := range in.Journeys.Journeys {
			out = append(out, Journey{Name: j.Name, Method: j.Request.Method, Path: flowPath(j),
				Weight: j.Weight, Write: j.Write, Entry: entryNode})
		}
	}
	return out
}

// flowPath is the journey's request path, followed by the requests it sends first ("/api/checkout (after POST
// /api/cart)"): the components those reach are hurt through this journey too.
func flowPath(j journey.Journey) string {
	if len(j.Before) == 0 {
		return j.Request.Path
	}
	var steps []string
	for _, p := range j.Before {
		steps = append(steps, p.Request.Method+" "+p.Request.Path)
	}
	return j.Request.Path + " (after " + strings.Join(steps, ", ") + ")"
}

// buildWithoutMap is the bundle of an app that has no snapshot: every template
// (generic and the pack's) and composite with its description, nothing bound.
func buildWithoutMap(in Input, b *Bundle) *Bundle {
	entryNode := ""
	if in.EntryService != "" {
		entryNode = "svc/" + in.EntryService
	}
	b.Journeys = journeysOf(in, entryNode)
	b.Graph = Graph{Nodes: []Node{}, Edges: []Edge{}}
	for _, en := range in.Entries {
		t := templateOf(en)
		t.Specific = en.App != ""
		b.Templates = append(b.Templates, t)
	}
	for _, en := range in.Composites {
		b.Composites = append(b.Composites, Composite{ID: en.Name, Name: en.Name, Description: en.Description,
			Rationale: en.Rationale, Specific: en.App != "", Members: []Member{}})
	}
	b.Gaps = append(b.Gaps, "This app has no saved component map (examples/<app>/targets.json), so there is no graph and nothing is bound to targets. Save one from a live copy: see docs/app-packs.md.")
	return b
}

func templateOf(en *template.Entry) Template {
	return Template{Name: en.Name, Role: en.RoleOf(), Description: en.Description, Why: en.Why, FaultType: string(en.FaultType),
		Location: string(en.Location), Trigger: string(en.Trigger), Persistence: string(en.Persistence),
		Family: en.Family, Mechanism: en.RootCause.Mechanism, MatchKind: en.Match.Kind, Symptom: en.Symptom,
		GradeOn: en.Grade(), Faults: []string{}}
}
