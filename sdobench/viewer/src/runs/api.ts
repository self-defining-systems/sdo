import { SchemaVersion, type Comparison, type Experiment, type FaultRuns, type RunDetail, type RunList, type Status } from '../lib/runs';
import type { Transcript } from '../lib/view';

// The Runs tab reads the bench API (internal/dash). Every payload carries
// its schema; a mismatch means the page and the server are different builds.

export class NoBench extends Error {}

async function get<T extends { schema?: number }>(url: string, what: string): Promise<T> {
  const r = await fetch(url);
  const body = await r.json().catch(() => ({ error: `${r.status} ${r.statusText}` }));
  if (r.status === 404 && String(body.error ?? '').startsWith('no such endpoint: /api/bench')) {
    throw new NoBench('This server has no bench root.');
  }
  if (!r.ok) throw new Error(body.error ?? `${r.status} ${r.statusText}`);
  if (body.schema !== undefined && body.schema !== SchemaVersion) {
    throw new Error(`${what} has schema ${body.schema}, this page reads ${SchemaVersion}: rebuild the page or restart the server`);
  }
  return body as T;
}

const e = encodeURIComponent;
const runPath = (exp: string, run: string) => `/api/bench/experiments/${e(exp)}/runs/${e(run)}`;

export const fetchStatus = () => get<Status>('/api/bench', 'the bench status');
export const fetchExperiment = (exp: string) => get<Experiment>(`/api/bench/experiments/${e(exp)}`, exp);
export const fetchRun = (exp: string, run: string) => get<RunDetail>(runPath(exp, run), run);
export const fetchFaultRuns = (app: string) => get<FaultRuns>(`/api/bench/faults?app=${e(app)}`, 'the fault run counts');
export const fetchRunList = (app: string, q: { fault: string } | { template: string }) =>
  get<RunList>(`/api/bench/runs?app=${e(app)}&` + ('fault' in q ? `fault=${e(q.fault)}` : `template=${e(q.template)}`), 'the run list');
export const fetchCompare = (exps: string[]) =>
  get<Comparison>('/api/bench/compare?' + exps.map((x) => 'exp=' + e(x)).join('&'), 'the comparison');
export const fetchTranscript = (exp: string, run: string, file: string, limit: number) =>
  get<Transcript & { schema?: number }>(`${runPath(exp, run)}/transcript?file=${e(file)}&limit=${limit}`, file);

// fileURL is a run file's address; download asks for an attachment.
export function fileURL(exp: string, run: string, path: string, download = false): string {
  return `${runPath(exp, run)}/files/${path.split('/').map(e).join('/')}${download ? '?download=1' : ''}`;
}

export async function fetchText(url: string): Promise<string> {
  const r = await fetch(url);
  if (!r.ok) {
    const b = await r.json().catch(() => ({ error: `${r.status} ${r.statusText}` }));
    throw new Error(b.error ?? `${r.status}`);
  }
  return r.text();
}

// watchStatus calls f with every status the server pushes (it pushes one at
// once, then one per change). EventSource reconnects by itself.
export function watchStatus(f: (s: Status) => void, onState: (live: boolean) => void): () => void {
  const es = new EventSource('/api/bench/events');
  es.addEventListener('status', (ev) => {
    onState(true);
    f(JSON.parse((ev as MessageEvent).data));
  });
  es.onerror = () => onState(false);
  return () => es.close();
}
