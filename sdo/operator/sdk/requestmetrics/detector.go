// Package requestmetrics judges the application's own request metrics per user
// operation. For each operation it counts failed requests (server errors, and
// client errors that jump above their healthy share) over a rolling window and
// reports an operation whose failures are numerous, a real share of its
// requests and far above its healthy share, on consecutive evaluation steps.
//
// The detector is deterministic and does no I/O: the controller freezes the
// declared queries into the detection snapshot (so a recorded snapshot replays
// the same findings), and the package only reads those results. A declared
// request metric that lacks its series or labels is reported as "not
// instrumented", never as silence. An operation the map gives no request
// metric at all (Operation.Unmeasurable) is not applicable: the detector
// raises nothing for it and names it in its coverage note
// (ConfirmationReason while confirmed), so an application without request
// metrics never fails acceptance, opens or holds an incident here.
//
// The application counts SDO's own probe requests with its users'. They are
// never evidence that users are failing (the probe scenarios judge them), so
// the detector subtracts the requests the prober sent (traffic.SentFrom, in
// the snapshot's traffic windows) from each step before judging it.
package requestmetrics

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"sdo.dev/operator/sdk"
	"sdo.dev/operator/sdk/metrics"
	"sdo.dev/operator/sdk/traffic"
)

// Rule IDs of the findings.
const (
	RuleErrors          = "request-metrics.errors"
	RuleNotInstrumented = "request-metrics.not-instrumented"
	// RuleInsufficientBaseline is a clue: a client-error jump was visible but
	// the route has too little healthy history to call it a jump.
	RuleInsufficientBaseline = "request-metrics.insufficient-baseline"
)

// Failure classes a finding names.
const (
	ClassServer     = "server-errors"
	ClassClientJump = "client-error-jump"
)

// Rule holds the numbers of the raise rule.
type Rule struct {
	// Window is the rolling window each step counts requests over.
	Window time.Duration
	// Step is the evaluation step inside the range; it should match the scrape interval.
	Step time.Duration
	// Consecutive is how many newest steps in a row must satisfy the rule.
	Consecutive int
	// MinFailed is the least number of failed requests in the window.
	MinFailed float64
	// MinShare is the least share of the operation's requests that failed.
	MinShare float64
	// MinRatio is how many times the healthy share the failed share must be.
	MinRatio float64
	// ShareFloor is the lowest healthy share the ratio is taken against.
	ShareFloor float64
	// MinBaselineRequests is the fewest healthy requests that make a baseline
	// share believable; with fewer the healthy share is zero (so the floor applies).
	MinBaselineRequests float64
	// ThinBaselineShare is the share of a window's requests that must have
	// failed for a client-error jump to be called on a thin baseline (fewer
	// than MinBaselineRequests healthy requests). The share must also be
	// MinRatio times the thin baseline's own observed failed share. Below it
	// the jump stays the clue RuleInsufficientBaseline. Zero never calls one. ThinMinFailed adds an absolute count.
	ThinBaselineShare float64
	// ThinMinFailed is the fewest failed requests every step of the run needs
	// for a thin-baseline jump to be called; fewer stay the clue.
	ThinMinFailed float64
	// Lookback is how far back the steps reach (at least Window). A raised
	// error finding stays until a step after it confirms recovery, so a
	// stretch with few requests does not clear it at once; a window with none
	// does, and so does a whole lookback with requests and no failure.
	Lookback time.Duration
	// MinHealthy is the fewest requests, all healthy, that confirm recovery in
	// one window; zero means MinFailed.
	MinHealthy float64
	// History is how far back the baseline query reaches, as a range query of
	// HistoryStep; its newest point is the baseline the raise rule uses. A
	// finding that holds an open incident is judged against the route's
	// typical shares over the whole history (typicalShares), which a failure
	// moves only once it fills most of it. Zero keeps the baseline one instant.
	History time.Duration
	// HistoryStep is the spacing of the history's points; it should match the
	// baseline expression's own window so the points do not overlap.
	HistoryStep time.Duration
	// MinHistorySteps is the fewest history points, each with
	// MinBaselineRequests requests, that make the typical shares believable.
	MinHistorySteps int
}

func (r Rule) lookback() time.Duration {
	if r.Lookback > r.Window {
		return r.Lookback
	}
	return r.Window
}

func (r Rule) minHealthy() float64 {
	if r.MinHealthy > 0 {
		return r.MinHealthy
	}
	return r.MinFailed
}

// DefaultRule is the rule the prototype replayed: at least 5 failed requests
// and 5% of the requests and 5 times the healthy share over 30 s, on two
// consecutive 5 s steps, healthy share floored at 1%. A held finding's
// typical shares come from six hours of ten-minute baseline windows, of
// which at least an hour must carry traffic.
func DefaultRule() Rule {
	return Rule{Window: 30 * time.Second, Step: 5 * time.Second, Consecutive: 2, MinFailed: 5, MinShare: 0.05, MinRatio: 5, ShareFloor: 0.01, MinBaselineRequests: 20, ThinBaselineShare: 0.5, ThinMinFailed: 8, Lookback: 5 * time.Minute, MinHealthy: 5,
		History: 6 * time.Hour, HistoryStep: 10 * time.Minute, MinHistorySteps: 6}
}

// Entry is the request metric of one entry service, with the PromQL the
// controller evaluates. The caller builds the expressions from the application
// map's declared labels, so the detector never parses PromQL.
type Entry struct {
	Service string
	Metric  string
	// Selector is the entry's series selector as text, used in messages.
	Selector                             string
	RouteLabel, MethodLabel, StatusLabel string
	// ServerErrors is a regular expression over status values that counts a
	// request as a server error; empty means "5..".
	ServerErrors string
	// Recent returns the windowed increase per route, method and status, as a
	// range query of Rule.Window ending now at Rule.Step.
	Recent string
	// Baseline returns the same increase over a healthy period before the
	// window. The detector evaluates it over Rule.History at Rule.HistoryStep;
	// its newest point is the healthy period the raise rule compares against.
	Baseline string
	// Presence returns every series of the metric (zero or not).
	Presence string
	// Background marks a service only background work enters (job workers,
	// schedules): no user calls it. Its findings carry Metadata["background"]
	// so the controller treats them as clues, never as failing user traffic.
	Background bool
}

// MetaOwnFailedExcluded is the finding metadata key with how many failed
// requests of the newest step were SDO's own probe requests, left out of the
// judgement (traffic.SentFrom).
const MetaOwnFailedExcluded = "own_failed_excluded"

// MetaBackground is the finding metadata key set on findings of an entry only
// background work enters.
const MetaBackground = "background"

// MetaHealthyShare is the finding metadata key of the operation's failed share
// before the failure; absent when it was not measured.
const MetaHealthyShare = "healthy_share"

// MetaHealthyRequests is how many requests the healthy share was measured on.
const MetaHealthyRequests = "healthy_requests"

// Operation is one user operation the detector watches.
type Operation struct {
	ID      string
	Service string
	Route   string
	// Method restricts the operation to one HTTP method; empty matches any.
	Method string
	// Unmeasurable, when set, says why the map gives this operation no request
	// metric to read (no entries record for its entry service, or one beyond
	// the entries the detector reads). The operation is then not applicable:
	// no finding, only the coverage note ConfirmationReason returns.
	Unmeasurable string

	// undeclared marks an operation the detector derived from a route of the
	// entry's metric that no declared operation covers.
	undeclared bool
	// truncated says how the undeclared routes were capped (empty when not).
	truncated string
}

// DefaultMaxUndeclaredRoutes is how many undeclared routes per entry the
// detector evaluates when Config.MaxUndeclaredRoutes is zero.
const DefaultMaxUndeclaredRoutes = 20

// Config configures the detector.
type Config struct {
	Spec       sdk.DetectorSpec
	Entries    []Entry
	Operations []Operation
	Rule       Rule
	// MaxUndeclaredRoutes bounds how many route values per entry that no
	// declared operation covers are evaluated (busiest first); zero means
	// DefaultMaxUndeclaredRoutes.
	MaxUndeclaredRoutes int
}

type entryPlan struct {
	Entry
	errors             *regexp.Regexp
	recent, base, pres metrics.Query
}

type detector struct {
	cfg     Config
	queries []metrics.Query
	entries map[string]entryPlan
	err     error
}

// NewDetector returns the request-metrics detector. An invalid configuration
// makes Detect fail and Validate report why.
func NewDetector(cfg Config) sdk.Detector {
	d := &detector{cfg: cfg, entries: map[string]entryPlan{}}
	d.err = d.build()
	return d
}

func queryID(service, kind string) string { return "reqmetrics-" + service + "-" + kind }

func (d *detector) build() error {
	r := d.cfg.Rule
	switch {
	case d.cfg.Spec.ID == "":
		return errors.New("request-metrics detector needs a spec ID")
	case r.Window <= 0 || r.Step <= 0 || r.Consecutive < 1 || r.MinFailed < 1 || r.MinShare <= 0 || r.MinRatio < 1 || r.ShareFloor < 0 || r.Lookback < 0 || r.MinHealthy < 0 ||
		r.History < 0 || r.MinHistorySteps < 0 || (r.History > 0 && (r.HistoryStep <= 0 || r.HistoryStep > r.History)):
		return fmt.Errorf("request-metrics rule %+v is not valid", r)
	}
	for _, e := range d.cfg.Entries {
		if e.Service == "" || e.RouteLabel == "" || e.Recent == "" || e.Baseline == "" || e.Presence == "" {
			return fmt.Errorf("request-metrics entry %q needs a service, a route label and its three queries", e.Service)
		}
		if _, dup := d.entries[e.Service]; dup {
			return fmt.Errorf("request-metrics entry %q declared twice", e.Service)
		}
		pattern := e.ServerErrors
		if pattern == "" {
			pattern = "5.."
		}
		re, err := regexp.Compile("^(?:" + pattern + ")$")
		if err != nil {
			return fmt.Errorf("request-metrics entry %q: server errors pattern: %w", e.Service, err)
		}
		plan := entryPlan{Entry: e, errors: re,
			recent: metrics.Query{ID: queryID(e.Service, "recent"), Expr: e.Recent, Range: r.lookback(), Step: r.Step},
			base:   metrics.Query{ID: queryID(e.Service, "baseline"), Expr: e.Baseline, Range: r.History, Step: r.HistoryStep},
			pres:   metrics.Query{ID: queryID(e.Service, "presence"), Expr: e.Presence},
		}
		d.entries[e.Service] = plan
		d.queries = append(d.queries, plan.recent, plan.base, plan.pres)
	}
	if err := metrics.ValidateQueries(d.queries); err != nil {
		return err
	}
	for _, op := range d.cfg.Operations {
		if op.ID == "" || op.Service == "" {
			return errors.New("request-metrics operation needs an ID and a service")
		}
		if _, ok := d.entries[op.Service]; !ok && op.Unmeasurable == "" {
			return fmt.Errorf("request-metrics operation %q names service %q without an entry", op.ID, op.Service)
		}
	}
	return nil
}

func (d *detector) Spec() sdk.DetectorSpec { return d.cfg.Spec }

// MetricWindow is how long after a fault is gone this detector keeps reporting
// it: the rule's rolling window still holds the failed requests, and recovery
// needs Consecutive further steps of healthy ones. It derives from the rule,
// never from a constant.
func (d *detector) MetricWindow() time.Duration {
	return d.cfg.Rule.Window + time.Duration(d.cfg.Rule.Consecutive)*d.cfg.Rule.Step
}

// EvaluationWindow implements sdk.WindowedDetector.
func (d *detector) EvaluationWindow(sdk.DetectionContext) time.Duration { return d.MetricWindow() }
func (d *detector) MetricQueries() []metrics.Query                      { return append([]metrics.Query(nil), d.queries...) }
func (d *detector) Validate() error                                     { return d.err }

type counts struct{ total, server, client float64 }

// minus removes o from c, never below zero; the total keeps at least the
// failures that remain.
// minus is what the application counted beyond SDO's own requests o. The
// application's counts come from increase() over the window, which
// extrapolates, and its window is aligned to SDO's only to a step, so they
// differ from SDO's exact count by up to a step's worth of its requests plus
// one (slack is step/window). A residue within that error is not anyone's
// request: without this a route only SDO's prober calls is never quiet, never
// has enough requests to confirm recovery, and reads its probes' routine
// errors, extrapolated, as users' errors.
func (c counts) minus(o counts, slack float64) counts {
	noise := func(own float64) float64 { return own*slack + 1 }
	server, client := math.Max(0, c.server-o.server), math.Max(0, c.client-o.client)
	if server < noise(o.server) {
		server = 0
	}
	if client < noise(o.client) {
		client = 0
	}
	total := math.Max(0, c.total-o.total)
	if total < noise(o.total) {
		total = 0
	}
	return counts{total: math.Max(total, server+client), server: server, client: client}
}

func (c counts) add(o counts) counts {
	return counts{c.total + o.total, c.server + o.server, c.client + o.client}
}

func (p entryPlan) matches(op Operation, labels map[string]string) bool {
	if labels[p.RouteLabel] != op.Route {
		return false
	}
	return op.Method == "" || p.MethodLabel == "" || strings.EqualFold(labels[p.MethodLabel], op.Method)
}

func (p entryPlan) classify(labels map[string]string, v float64) counts {
	if math.IsNaN(v) || v < 0 {
		return counts{}
	}
	c := counts{total: v}
	status := labels[p.StatusLabel]
	switch {
	case p.errors.MatchString(status):
		c.server = v
	case strings.HasPrefix(status, "4"):
		c.client = v
	}
	return c
}

func (d *detector) Detect(_ context.Context, ctx sdk.DetectionContext) ([]sdk.Finding, error) {
	if d.err != nil {
		return nil, d.err
	}
	results := map[string]metrics.Result{}
	for _, q := range d.queries {
		r, ok := metrics.ResultFrom(ctx, q.ID)
		if !ok {
			return nil, fmt.Errorf("metrics unavailable: detection context carries no result for query %s", q.ID)
		}
		if r.Error != "" {
			return nil, fmt.Errorf("metrics unavailable: query %s: %s", q.ID, r.Error)
		}
		results[q.ID] = r
	}
	var findings []sdk.Finding
	for _, op := range d.cfg.Operations {
		if op.Unmeasurable != "" {
			continue // not applicable: named in the coverage note, never a finding
		}
		plan := d.entries[op.Service]
		if why := plan.instrumentation(results); why != "" {
			if len(results[plan.pres.ID].Series) == 0 && serviceStarting(ctx, op.Service) {
				continue // the scrape target is a pod still inside its startup, not a missing instrument
			}
			findings = append(findings, d.notInstrumented(ctx, op, why))
			continue
		}
		if f, ok := d.judge(ctx, op, plan, results); ok {
			findings = append(findings, f)
		}
	}
	for _, e := range d.cfg.Entries {
		findings = append(findings, d.undeclared(ctx, d.entries[e.Service], results)...)
	}
	sort.Slice(findings, func(i, j int) bool { return findings[i].Fingerprint < findings[j].Fingerprint })
	return findings, nil
}

// Confirmed implements the observation confirmation contract: health cannot be
// established while the metrics source has not scraped a declared service's
// metric at all (no series), because that says nothing about the application.
// Query errors are reported by Detect, not pending. Not-applicable operations
// never hold confirmation.
func (d *detector) Confirmed(ctx sdk.DetectionContext) bool { return d.unscraped(ctx) == "" }

// ConfirmationReason names the declared services whose metric has no series
// while unconfirmed. Once confirmed it is the coverage note naming the
// operations the detector is not applicable to, or "".
func (d *detector) ConfirmationReason(ctx sdk.DetectionContext) string {
	if why := d.unscraped(ctx); why != "" {
		return why
	}
	return d.notApplicable()
}

// notApplicable words the operations the map gives no request metric, grouped
// by reason, or "" when every operation is measurable.
func (d *detector) notApplicable() string {
	byReason := map[string][]string{}
	var reasons []string
	for _, op := range d.cfg.Operations {
		if op.Unmeasurable == "" {
			continue
		}
		if _, seen := byReason[op.Unmeasurable]; !seen {
			reasons = append(reasons, op.Unmeasurable)
		}
		byReason[op.Unmeasurable] = append(byReason[op.Unmeasurable], op.ID)
	}
	if len(reasons) == 0 {
		return ""
	}
	sort.Strings(reasons)
	parts := make([]string, 0, len(reasons))
	for _, why := range reasons {
		ids := byReason[why]
		sort.Strings(ids)
		noun := "operation"
		if len(ids) > 1 {
			noun = "operations"
		}
		parts = append(parts, fmt.Sprintf("%s %s (%s)", noun, strings.Join(ids, ", "), why))
	}
	note := "request metrics not applicable to " + strings.Join(parts, "; ")
	if len(note) > maxNoteBytes {
		note = note[:maxNoteBytes] + "..."
	}
	return note
}

// maxNoteBytes bounds the coverage note; its head names the cause.
const maxNoteBytes = 600

// unscraped names the declared services whose metric has no series yet.
func (d *detector) unscraped(ctx sdk.DetectionContext) string {
	if d.err != nil {
		return ""
	}
	var unscraped []string
	seen := map[string]bool{}
	for _, op := range d.cfg.Operations {
		plan, ok := d.entries[op.Service]
		if !ok || op.Unmeasurable != "" || seen[op.Service] {
			continue
		}
		seen[op.Service] = true
		r, ok := metrics.ResultFrom(ctx, plan.pres.ID)
		if !ok || r.Error != "" || len(r.Series) > 0 {
			continue
		}
		unscraped = append(unscraped, fmt.Sprintf("%s (metric %s%s)", op.Service, plan.Metric, plan.Selector))
	}
	if len(unscraped) == 0 {
		return ""
	}
	return "the metrics source has not scraped " + strings.Join(unscraped, ", ") + " yet"
}

// instrumentation reports why the entry's metric cannot be judged per
// operation, or "" when it can.
func (p entryPlan) instrumentation(results map[string]metrics.Result) string {
	presence := results[p.pres.ID].Series
	if len(presence) == 0 {
		return fmt.Sprintf("metric %s%s has no series: the application does not expose it, or the selector matches nothing", p.Metric, p.Selector)
	}
	if p.StatusLabel == "" {
		return fmt.Sprintf("entry %s declares no status label, so failed requests cannot be counted per operation", p.Service)
	}
	// A grouped query leaves a label off a series whose source carries none
	// (a health check, a scrape), and such a series may sort first: the label
	// is present when any series carries it.
	for _, label := range []string{p.RouteLabel, p.StatusLabel} {
		found := false
		for _, s := range presence {
			if _, ok := s.Labels[label]; ok {
				found = true
				break
			}
		}
		if !found {
			return fmt.Sprintf("metric %s%s carries no %q label", p.Metric, p.Selector, label)
		}
	}
	return ""
}

// undeclared judges every route value of the entry's request metric that no
// declared operation covers, with the same rule, busiest routes first up to the
// configured bound (failing routes first). The application map need not be complete for the detector
// to see a failing route.
func (d *detector) undeclared(ctx sdk.DetectionContext, plan entryPlan, results map[string]metrics.Result) []sdk.Finding {
	if plan.instrumentation(results) != "" {
		return nil // declared operations report it; with none there is nothing to name
	}
	declared := map[string]bool{}
	for _, op := range d.cfg.Operations {
		if op.Service == plan.Service {
			declared[op.Route] = true
		}
	}
	// Routes that carried failed requests anywhere in the lookback rank first: a failing route must stay judged
	// (and its finding stay until recovery is confirmed) however busy the healthy routes become. Busiest first
	// among the rest.
	volume, failed := map[string]float64{}, map[string]float64{}
	for _, s := range results[plan.recent.ID].Series {
		route := s.Labels[plan.RouteLabel]
		if declared[route] {
			continue
		}
		if _, seen := volume[route]; !seen {
			volume[route] = 0
		}
		if v, ok := s.Last(); ok {
			volume[route] += plan.classify(s.Labels, v.Value).total
		}
		for _, sample := range s.Samples {
			c := plan.classify(s.Labels, sample.Value)
			failed[route] = math.Max(failed[route], c.server+c.client)
		}
	}
	routes := make([]string, 0, len(volume))
	for route := range volume {
		routes = append(routes, route)
	}
	sort.Slice(routes, func(i, j int) bool {
		if failed[routes[i]] != failed[routes[j]] {
			return failed[routes[i]] > failed[routes[j]]
		}
		if volume[routes[i]] != volume[routes[j]] {
			return volume[routes[i]] > volume[routes[j]]
		}
		return routes[i] < routes[j]
	})
	limit := d.cfg.MaxUndeclaredRoutes
	if limit <= 0 {
		limit = DefaultMaxUndeclaredRoutes
	}
	truncated := ""
	if len(routes) > limit {
		truncated = fmt.Sprintf("only the %d busiest of %d undeclared routes of %s were evaluated", limit, len(routes), plan.Service)
		routes = routes[:limit]
	}
	var out []sdk.Finding
	for _, route := range routes {
		op := Operation{ID: "undeclared route " + route, Service: plan.Service, Route: route, undeclared: true, truncated: truncated}
		if f, ok := d.judge(ctx, op, plan, results); ok {
			out = append(out, f)
		}
	}
	return out
}

// serviceStarting reports whether a pod the Service selects is not ready yet
// but still inside its own startup allowance: a metric with no series then
// says the target is restarting, not that the application is uninstrumented.
// A target missing beyond the allowance still counts.
func serviceStarting(ctx sdk.DetectionContext, service string) bool {
	for _, pod := range ctx.PodsForService(ctx.Namespace(), service) {
		if sdk.PodStarting(ctx, pod) {
			return true
		}
	}
	return false
}

func (d *detector) notInstrumented(ctx sdk.DetectionContext, op Operation, why string) sdk.Finding {
	return sdk.Finding{
		DetectorID: d.cfg.Spec.ID, RuleID: RuleNotInstrumented, Status: sdk.FindingActive, Severity: sdk.SeverityInfo,
		Summary:         fmt.Sprintf("operation %s is not instrumented for request metrics", op.ID),
		Evidence:        fmt.Sprintf("operation %s (route %q) cannot be watched: %s", op.ID, op.Route, why),
		PrimaryResource: sdk.ObjectRef{Kind: "Service", Namespace: ctx.Namespace(), Name: op.Service},
		Fingerprint:     "requestmetrics/errors/" + op.ID,
		Metadata:        map[string]any{"operation": op.ID, "route": op.Route, "method": op.Method, "service": op.Service, "reason": why},
	}
}

// ownPerStep counts, per step time, the requests SDO's prober sent on op
// (its entry service, method and route) and the application answered in the
// window ending at that time, classified like the application's own series.
// A route the detector cannot read as a path template matches none.
func (p entryPlan) ownPerStep(op Operation, sent []traffic.SentRequest, times []time.Time, window time.Duration) map[time.Time]counts {
	if len(sent) == 0 || len(times) == 0 {
		return nil
	}
	labelMethod, _ := splitRouteMethod(op.Route)
	route, ok := routePattern(op.Route)
	if !ok {
		return nil
	}
	var mine []traffic.SentRequest
	for _, request := range sent {
		if request.Service == op.Service && (op.Method == "" || strings.EqualFold(request.Method, op.Method)) &&
			(labelMethod == "" || strings.EqualFold(request.Method, labelMethod)) && route.MatchString(request.Path) {
			mine = append(mine, request)
		}
	}
	if len(mine) == 0 {
		return nil
	}
	out := map[time.Time]counts{}
	for _, t := range times {
		var c counts
		for _, request := range mine {
			if request.At.After(t.Add(-window)) && !request.At.After(t) {
				c = c.add(p.classify(map[string]string{p.StatusLabel: p.statusValue(request.Status)}, 1))
			}
		}
		if c.total > 0 {
			out[t] = c
		}
	}
	return out
}

// statusValue writes an HTTP status the way the entry's status label does:
// the code, or its class ("5xx") when only the class matches the entry's
// server-error pattern.
func (p entryPlan) statusValue(status int) string {
	code, class := strconv.Itoa(status), fmt.Sprintf("%dxx", status/100)
	if !p.errors.MatchString(code) && p.errors.MatchString(class) {
		return class
	}
	return code
}

// splitRouteMethod separates the method some applications put in front of a
// route label ("GET /api/:version/projects/:id", as Grape endpoint labels
// write it) from the path template; a label without one has no method. Every
// reader of a route label as a path takes the path from here.
func splitRouteMethod(route string) (method, path string) {
	route = strings.TrimSpace(route)
	if i := strings.IndexByte(route, ' '); i > 0 && strings.ToUpper(route[:i]) == route[:i] {
		return route[:i], strings.TrimSpace(route[i+1:])
	}
	return "", route
}

// routePattern reads a route label's path template (":id", "*path",
// "{id}", "<id>" a parameter, "( … )" an optional part, as Rails, Grape,
// Express, Go and Flask routers write them) and returns the expression a
// concrete escaped path of that route matches. A method in front of the
// template (splitRouteMethod) is not part of the path.
func routePattern(route string) (*regexp.Regexp, bool) {
	_, route = splitRouteMethod(route)
	if !strings.HasPrefix(route, "/") {
		return nil, false
	}
	var b strings.Builder
	b.WriteString("^")
	ident := func(i int) int {
		for i < len(route) && (route[i] == '_' || route[i] >= 'a' && route[i] <= 'z' || route[i] >= 'A' && route[i] <= 'Z' || route[i] >= '0' && route[i] <= '9') {
			i++
		}
		return i
	}
	for i := 0; i < len(route); {
		switch c := route[i]; {
		case c == ':' && ident(i+1) > i+1:
			b.WriteString("[^/]+")
			i = ident(i + 1)
		case c == '*':
			b.WriteString(".+")
			i = ident(i + 1)
		case c == '{' || c == '<':
			end := strings.IndexByte(route[i:], map[byte]byte{'{': '}', '<': '>'}[c])
			if end < 0 {
				return nil, false
			}
			if strings.HasSuffix(route[i:i+end], "...") {
				b.WriteString(".+")
			} else {
				b.WriteString("[^/]+")
			}
			i += end + 1
		case c == '(':
			b.WriteString("(?:")
			i++
		case c == ')':
			b.WriteString(")?")
			i++
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
			i++
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	return re, err == nil
}

// perStep sums the operation's series per sample time.
func (p entryPlan) perStep(op Operation, series []metrics.Series) map[time.Time]counts {
	out := map[time.Time]counts{}
	for _, s := range series {
		if !p.matches(op, s.Labels) {
			continue
		}
		for _, sample := range s.Samples {
			out[sample.At] = out[sample.At].add(p.classify(s.Labels, sample.Value))
		}
	}
	return out
}

// healthy is the operation's healthy server and client-error shares.
// enough is false when the baseline holds fewer than minRequests requests: the
// shares are then zero and a client-error jump cannot be judged.
func (p entryPlan) healthy(op Operation, series []metrics.Series, minRequests float64) (server, client float64, enough bool, observed counts) {
	// The baseline is the newest history point: a series whose last sample is
	// older (a route not called lately) is not part of it.
	var newest time.Time
	for _, s := range series {
		if v, ok := s.Last(); ok && v.At.After(newest) {
			newest = v.At
		}
	}
	var sum counts
	for _, s := range series {
		if v, ok := s.Last(); ok && v.At.Equal(newest) && p.matches(op, s.Labels) {
			sum = sum.add(p.classify(s.Labels, v.Value))
		}
	}
	if sum.total == 0 || sum.total < minRequests {
		return 0, 0, false, sum
	}
	return sum.server / sum.total, sum.client / sum.total, true, sum
}

// typicalShares is the operation's usual server and client-error shares: the
// lower quartile, per class, of its shares in each history point with at least
// minRequests requests. A failure becomes its own typical share only once it
// fills three quarters of the history, so a held finding is judged against
// what the route answers when healthy, routine errors included. ok is false
// with fewer than minSteps such points.
func (p entryPlan) typicalShares(op Operation, series []metrics.Series, minRequests float64, minSteps int) (server, client float64, ok bool) {
	var servers, clients []float64
	for _, c := range p.perStep(op, series) {
		if c.total < max(minRequests, 1) {
			continue
		}
		servers, clients = append(servers, c.server/c.total), append(clients, c.client/c.total)
	}
	if len(servers) == 0 || len(servers) < minSteps {
		return 0, 0, false
	}
	return lowerQuartile(servers), lowerQuartile(clients), true
}

// lowerQuartile is the value a quarter of the way up the sorted values.
func lowerQuartile(values []float64) float64 {
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	return sorted[(len(sorted)-1)/4]
}

type verdict struct {
	class                         string
	failed, total, share, healthy float64
	ok                            bool
}

func (r Rule) judgeStep(c counts, class string, healthyServer, healthyClient float64) verdict {
	v := verdict{class: class, total: c.total, failed: c.server, healthy: healthyServer}
	if class == ClassClientJump {
		v.failed, v.healthy = math.Max(0, c.client-healthyClient*c.total), healthyClient
	}
	if c.total > 0 {
		v.share = v.failed / c.total
	}
	v.ok = v.failed >= r.MinFailed && v.share >= r.MinShare && v.share >= r.MinRatio*math.Max(v.healthy, r.ShareFloor)
	return v
}

// thinJump reports whether a client-error rise on a thin baseline is large
// enough to be called anyway: at least ThinBaselineShare of the window's
// requests failed, and MinRatio times the thin baseline's observed share.
func (r Rule) thinJump(v verdict, thinClient float64) bool {
	return r.ThinBaselineShare > 0 && v.failed >= r.ThinMinFailed && v.share >= r.ThinBaselineShare && v.share >= r.MinRatio*thinClient
}

// thinAll applies thinJump to every step of the consecutive run.
func (r Rule) thinAll(steps map[time.Time]counts, run []time.Time, thinClient float64) bool {
	for _, t := range run {
		if !r.thinJump(r.judgeStep(steps[t], ClassClientJump, 0, 0), thinClient) {
			return false
		}
	}
	return true
}

// confirmsRecovery is a window with enough requests, none of them failed:
// server and client errors each within the route's healthy share of them.
func (r Rule) confirmsRecovery(c counts, healthyServer, healthyClient float64) bool {
	return c.total >= r.minHealthy() && c.server-healthyServer*c.total < 1 && c.client-healthyClient*c.total < 1
}

// heldClientShare is the client-error share a held finding's recovery
// tolerates when the route has too little history for typical shares: the
// least share the rule calls a client-error jump when no healthy share is
// trusted. Healthy traffic carries routine client errors; asking for none
// would hold the incident for as long as the route lives.
func (r Rule) heldClientShare() float64 {
	return math.Max(r.MinShare, r.MinRatio*r.ShareFloor)
}

// lookbackFailureFree reports that the steps cover the whole lookback, carry
// requests, and none failed: server and client errors each within the
// route's healthy share over the whole lookback. A route with too few requests
// per window never reaches confirmsRecovery's volume and never goes quiet;
// without this a finding held by an incident would outlive its fault for as
// long as the route lives.
func (r Rule) lookbackFailureFree(steps map[time.Time]counts, times []time.Time, healthyServer, healthyClient float64) bool {
	if len(times) < int(r.lookback()/r.Step) {
		return false
	}
	var sum counts
	for _, t := range times {
		sum = sum.add(steps[t])
	}
	return sum.total > 0 && sum.server-healthyServer*sum.total < 1 && sum.client-healthyClient*sum.total < 1
}

// quietNewest reports that the newest evaluation window saw no requests at
// all: no failure is left to observe, so a raised finding has nothing to
// stand on. The probe scenarios, not the absent traffic, vouch for the route.
// A window with a few requests is not quiet; it needs enough healthy ones.
func quietNewest(steps map[time.Time]counts, times []time.Time, observedAt time.Time, window time.Duration) bool {
	if len(times) == 0 {
		return true
	}
	last := times[len(times)-1]
	return steps[last].total == 0 || (!observedAt.IsZero() && observedAt.Sub(last) >= window)
}

func (d *detector) judge(ctx sdk.DetectionContext, op Operation, plan entryPlan, results map[string]metrics.Result) (sdk.Finding, bool) {
	r := d.cfg.Rule
	recent := results[plan.recent.ID]
	steps := plan.perStep(op, recent.Series)
	times := make([]time.Time, 0, len(steps))
	for t := range steps {
		times = append(times, t)
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	// SDO's own probe requests are never evidence about users: the scenarios
	// judge them. What the application counted is judged without them.
	ownFailed, slack := 0.0, 0.0
	if r.Window > 0 {
		slack = float64(r.Step) / float64(r.Window)
	}
	for t, own := range plan.ownPerStep(op, traffic.SentFrom(ctx), times, r.Window) {
		steps[t] = steps[t].minus(own, slack)
		if len(times) > 0 && t.Equal(times[len(times)-1]) {
			ownFailed = own.server + own.client
		}
	}
	// A finding that holds the open incident is judged against the share
	// floor, not the baseline: an ongoing fault must never become its own
	// healthy share, and it leaves only through confirmed recovery.
	held := sdk.HeldFingerprints(ctx, d.cfg.Spec.ID)[errorsFingerprint(op)]
	if len(times) < r.Consecutive && !held {
		return sdk.Finding{}, false
	}
	quiet := quietNewest(steps, times, recent.ObservedAt, r.Window)
	healthyServer, healthyClient, enough, observed := plan.healthy(op, results[plan.base.ID].Series, r.MinBaselineRequests)
	// What the route did before is reported with how many requests say so. A
	// held finding has no history left: the baseline fills with the failure.
	measured := observed.total > 0 && !held
	thinClient := 0.0
	if !enough && observed.total > 0 {
		thinClient = observed.client / observed.total
	}
	// A held finding is judged against the route's typical shares over its
	// history; a route with too little history is judged against none.
	typical := false
	if held {
		healthyServer, healthyClient, enough = 0, 0, true
		if server, client, ok := plan.typicalShares(op, results[plan.base.ID].Series, r.MinBaselineRequests, r.MinHistorySteps); ok {
			healthyServer, healthyClient, typical = server, client, true
		}
	}
	// The newest step at which the rule held on Consecutive steps in a row.
	var best *verdict
	raisedAt := -1
	// unjudged marks a client-error jump held on thin history: it is kept
	// (a clue under the error fingerprint) rather than dropped, so an incident
	// it opened or joined holds until recovery is confirmed.
	unjudged := false
	for end := len(times) - 1; end >= r.Consecutive-1 && (best == nil || unjudged); end-- {
		for _, class := range []string{ClassServer, ClassClientJump} {
			held := true
			for _, t := range times[end-r.Consecutive+1 : end+1] {
				if !r.judgeStep(steps[t], class, healthyServer, healthyClient).ok {
					held = false
					break
				}
			}
			if !held {
				continue
			}
			if class == ClassClientJump && !enough {
				v := r.judgeStep(steps[times[end]], class, healthyServer, healthyClient)
				if r.thinAll(steps, times[end-r.Consecutive+1:end+1], thinClient) {
					if best == nil || unjudged || v.failed > best.failed {
						best, raisedAt, unjudged = &v, end, false
					}
					continue
				}
				if best == nil {
					best, raisedAt, unjudged = &v, end, true
				}
				continue
			}
			if v := r.judgeStep(steps[times[end]], class, healthyServer, healthyClient); best == nil || unjudged || v.failed > best.failed {
				best, raisedAt, unjudged = &v, end, false
			}
		}
	}
	onset := time.Time{}
	if best != nil {
		onset = times[raisedAt]
	}
	heldUnconfirmed := ""
	if best == nil && held {
		if quiet {
			return sdk.Finding{}, false
		}
		// Recovery is a step back at the route's typical shares; without
		// history, no server error and client errors only above a share the
		// rule could call a jump.
		serverAllowance, clientAllowance := 0.0, r.heldClientShare()
		if typical {
			serverAllowance, clientAllowance = healthyServer, healthyClient
		}
		for _, t := range times {
			if r.confirmsRecovery(steps[t], serverAllowance, clientAllowance) {
				return sdk.Finding{}, false
			}
		}
		if r.lookbackFailureFree(steps, times, serverAllowance, clientAllowance) {
			return sdk.Finding{}, false
		}
		best, raisedAt, onset = &verdict{class: ClassServer}, len(times)-1, recent.ObservedAt
		heldUnconfirmed = fmt.Sprintf(" The incident this finding holds is open and no recent step had enough requests with server errors under %.1f%% and client errors under %.1f%%, so recovery is not confirmed.", serverAllowance*100, clientAllowance*100)
	}
	if best == nil {
		return sdk.Finding{}, false
	}
	// A finding that stopped holding stays until a later step has enough
	// requests and none failed, or the newest window has no requests at all
	// (a route nobody calls cannot be failing). Few requests are not recovery.
	unconfirmed := ""
	if raisedAt < len(times)-1 {
		if quiet {
			return sdk.Finding{}, false
		}
		for _, t := range times[raisedAt+1:] {
			if r.confirmsRecovery(steps[t], healthyServer, healthyClient) {
				return sdk.Finding{}, false
			}
		}
		newest := steps[times[len(times)-1]]
		if newest.total < r.minHealthy() {
			unconfirmed = fmt.Sprintf(" Insufficient recent traffic to confirm recovery: %.0f requests in the newest window, at least %.0f healthy ones are needed.", newest.total, r.minHealthy())
		} else {
			unconfirmed = fmt.Sprintf(" Recovery is not confirmed: the newest window still has failed requests (%.0f of %.0f).", math.Max(0, newest.server-healthyServer*newest.total)+math.Max(0, newest.client-healthyClient*newest.total), newest.total)
		}
	}
	method := op.Method
	if method == "" {
		method = "any"
	}
	window := r.Window.String()
	fingerprint, note := "requestmetrics/errors/"+op.ID, unconfirmed+heldUnconfirmed
	meta := map[string]any{}
	if unconfirmed != "" || heldUnconfirmed != "" {
		meta["recovery_unconfirmed"] = true
	}
	samples := failingSamples(ctx, op, best.class)
	meta["samples"] = samples.metadata()
	if op.undeclared {
		fingerprint = "requestmetrics/errors/undeclared/" + op.Service + "/" + op.Route
		note += " This is an undeclared route: the application map declares no operation for it."
		meta["undeclared_route"] = true
		if op.truncated != "" {
			note += " Truncated: " + op.truncated + "."
			meta["undeclared_truncated"] = op.truncated
		}
	}
	rule, severity := RuleErrors, sdk.SeverityWarning
	if unjudged {
		rule, severity = RuleInsufficientBaseline, sdk.SeverityInfo
		note = fmt.Sprintf(" The baseline holds fewer than %.0f healthy requests, so the rise is not called a jump: this is a clue, and it holds an incident it already belongs to until recovery is confirmed.", r.MinBaselineRequests) + note
	}
	// The failure episode began at the first of the unbroken steps with failures.
	// Failures the history shows as ordinary do not count, also on thin history.
	first, ordinaryServer, ordinaryClient := onset, 0.0, 0.0
	if measured {
		ordinaryServer, ordinaryClient = observed.server/observed.total, observed.client/observed.total
	}
	for i := raisedAt; i >= 0; i-- {
		c := steps[times[i]]
		excess := c.server - ordinaryServer*c.total
		if best.class == ClassClientJump {
			excess = c.client - ordinaryClient*c.total
		}
		if excess < 1 {
			break
		}
		first = times[i]
	}
	against, healthyShare := "", 0.0
	if measured {
		healthyFailed := observed.server
		if best.class == ClassClientJump {
			healthyFailed = observed.client
		}
		healthyShare = healthyFailed / observed.total
		against = fmt.Sprintf(" against a healthy %.1f%% of %.0f", healthyShare*100, observed.total)
	}
	summary := fmt.Sprintf("operation %s: %.0f of %.0f requests failed in %s (%s)", op.ID, best.failed, best.total, window, best.class)
	if unjudged {
		summary = fmt.Sprintf("operation %s: insufficient baseline to judge a client-error jump (%.0f of %.0f requests failed in %s)", op.ID, best.failed, best.total, window)
	}
	evidence := fmt.Sprintf("operation %s (route %q, method %s) had %.0f failed of %.0f requests over %s, %.1f%%%s (%s), on %d consecutive %s steps; newest step at %s.",
		op.ID, op.Route, method, best.failed, best.total, window, best.share*100, against, best.class, r.Consecutive, r.Step, onset.UTC().Format(time.RFC3339))
	if heldUnconfirmed != "" {
		// No failure holds now: report what the newest window answered, not
		// a verdict of zero requests.
		newest := steps[times[len(times)-1]]
		summary = fmt.Sprintf("operation %s: recovery not confirmed (newest %s window: %.0f requests, %.0f server and %.0f client errors)", op.ID, window, newest.total, newest.server, newest.client)
		evidence = fmt.Sprintf("operation %s (route %q, method %s) failed while its incident is open; its newest %s window at %s had %.0f requests beyond SDO's own, %.0f with server errors and %.0f with client errors.",
			op.ID, op.Route, method, window, onset.UTC().Format(time.RFC3339), newest.total, newest.server, newest.client)
	}
	f := sdk.Finding{
		DetectorID: d.cfg.Spec.ID, RuleID: rule, Status: sdk.FindingActive, Severity: severity,
		Summary:         summary,
		Evidence:        evidence + note + samples.text(),
		PrimaryResource: sdk.ObjectRef{Kind: "Service", Namespace: ctx.Namespace(), Name: op.Service},
		Playbooks:       append([]string(nil), d.cfg.Spec.Playbooks...),
		Fingerprint:     fingerprint,
		Metadata: map[string]any{
			"operation": op.ID, "route": op.Route, "method": op.Method, "service": op.Service, "class": best.class,
			"failed": best.failed, "total": best.total, "share": best.share,
			"window": window, "step": r.Step.String(), "consecutive": r.Consecutive,
			"observed_at":          recent.ObservedAt.UTC().Format(time.RFC3339),
			sdk.MetaFirstFailureAt: first.UTC().Format(time.RFC3339Nano),
		},
	}
	if measured {
		f.Metadata[MetaHealthyShare] = healthyShare
		f.Metadata[MetaHealthyRequests] = observed.total
	}
	for k, v := range meta {
		f.Metadata[k] = v
	}
	if plan.Background {
		f.Metadata[MetaBackground] = true
	}
	if ownFailed > 0 {
		f.Metadata[MetaOwnFailedExcluded] = ownFailed
	}
	return f, true
}

// errorsFingerprint is the key an operation's error finding, and every clue
// that stands in for it, carries.
func errorsFingerprint(op Operation) string {
	if op.undeclared {
		return "requestmetrics/errors/undeclared/" + op.Service + "/" + op.Route
	}
	return "requestmetrics/errors/" + op.ID
}
