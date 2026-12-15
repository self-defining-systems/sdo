// A small History-API router. A view is a path pattern and a component in
// App.svelte; the Go server answers every non-API path with the page, so a
// deep link or a refresh lands on the same view.
//
// To add a view: one entry in `routes` below, one component under pages/, and
// (when it needs data) one endpoint in internal/catalog/serve.go.

export type Route =
  | { view: 'index' }
  | { view: 'catalog'; app: string }
  | { view: 'runs' }
  | { view: 'experiment'; exp: string }
  | { view: 'run'; exp: string; run: string }
  | { view: 'compare' }
  | { view: 'faultruns' }
  | { view: 'notfound'; path: string };

// routes are tried in order; each returns a Route or null.
const routes: ((segments: string[]) => Route | null)[] = [
  (s) => (s.length === 0 ? { view: 'index' } : null),
  (s) => (s.length === 3 && s[0] === 'app' && s[2] === 'catalog' ? { view: 'catalog', app: decodeURIComponent(s[1]) } : null),
  (s) => (s.length === 1 && s[0] === 'runs' ? { view: 'runs' } : null),
  (s) => (s.length === 2 && s[0] === 'runs' && s[1] === 'compare' ? { view: 'compare' } : null),
  (s) => (s.length === 2 && s[0] === 'runs' && s[1] === 'faults' ? { view: 'faultruns' } : null),
  (s) => (s.length === 3 && s[0] === 'runs' && s[1] === 'e' ? { view: 'experiment', exp: decodeURIComponent(s[2]) } : null),
  (s) =>
    s.length === 4 && s[0] === 'runs' && s[1] === 'e'
      ? { view: 'run', exp: decodeURIComponent(s[2]), run: decodeURIComponent(s[3]) }
      : null,
];

export function parse(pathname: string): Route {
  const segments = pathname.split('/').filter(Boolean);
  for (const r of routes) {
    const hit = r(segments);
    if (hit) return hit;
  }
  return { view: 'notfound', path: pathname };
}

// href builders: pages link with these, never with string concatenation.
export const href = {
  index: () => '/',
  catalog: (app: string) => `/app/${encodeURIComponent(app)}/catalog`,
  runs: () => '/runs',
  experiment: (exp: string) => `/runs/e/${encodeURIComponent(exp)}`,
  run: (exp: string, run: string) => `/runs/e/${encodeURIComponent(exp)}/${encodeURIComponent(run)}`,
  // faultRuns lists the runs of one catalog fault (an instance ID) or template of an app.
  faultRuns: (app: string, q: { fault: string } | { template: string }) =>
    `/runs/faults?app=${encodeURIComponent(app)}&` + ('fault' in q ? 'fault=' + encodeURIComponent(q.fault) : 'template=' + encodeURIComponent(q.template)),
  compare: (exps: string[]) => '/runs/compare?' + exps.map((e) => 'exp=' + encodeURIComponent(e)).join('&'),
};

export const router = $state({ route: parse(location.pathname) });

window.addEventListener('popstate', () => {
  router.route = parse(location.pathname);
});

export function navigate(path: string) {
  history.pushState(null, '', path);
  router.route = parse(location.pathname);
  window.scrollTo(0, 0);
}

// link is a click handler for an <a href>: same-page navigation without a reload.
export function link(e: MouseEvent) {
  const a = e.currentTarget as HTMLAnchorElement;
  if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || a.target) return;
  e.preventDefault();
  navigate(a.getAttribute('href')!);
}
