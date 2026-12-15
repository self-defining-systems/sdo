import { SchemaVersion, type AppList, type Bundle } from './bundle';

// The viewer reads the Go server's JSON API (internal/catalog/serve.go).
// Every payload carries its schema version; a mismatch means the page and the
// server are from different builds.

async function getJSON<T>(url: string): Promise<T> {
  const r = await fetch(url);
  const body = await r.json().catch(() => ({ error: `${r.status} ${r.statusText}` }));
  if (!r.ok) throw new Error(body.error ?? `${r.status} ${r.statusText}`);
  return body as T;
}

export function checkSchema(v: { schema?: number }, what: string) {
  if (v.schema !== SchemaVersion) {
    throw new Error(`${what} has schema ${v.schema ?? 'none'}, this page reads ${SchemaVersion}: rebuild the page (make viewer-build) or restart the server`);
  }
}

export async function fetchApps(): Promise<AppList> {
  const l = await getJSON<AppList>('/api/apps');
  checkSchema(l, 'the app list');
  return l;
}

export async function fetchCatalog(app: string): Promise<Bundle> {
  const b = await getJSON<Bundle>(`/api/apps/${encodeURIComponent(app)}/catalog`);
  checkSchema(b, `the ${app} catalog`);
  return b;
}

// onChange calls f whenever the server (started with --watch) sees a file
// change. It returns a function that stops listening.
export function onChange(f: () => void): () => void {
  const es = new EventSource('/api/events');
  es.addEventListener('change', () => f());
  return () => es.close();
}

// readInlined returns the bundle sdobench put into the page (catalog export
// --html), or null when the page is served by the API.
export function readInlined(): Bundle | null {
  const el = document.getElementById('sdobench-bundle');
  if (!el?.textContent) return null;
  const v = JSON.parse(el.textContent);
  if (v === null) return null;
  checkSchema(v, 'the inlined bundle');
  return v as Bundle;
}
