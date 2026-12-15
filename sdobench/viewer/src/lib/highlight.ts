import type { Bundle, Fault } from './bundle';

export type Selection =
  | { kind: 'template'; id: string }
  | { kind: 'fault'; id: string }
  | { kind: 'composite'; id: string }
  | { kind: 'node'; id: string }
  | { kind: 'journey'; id: string }
  | null;

// Mark is how one graph element is drawn; a later, stronger mark wins.
export type Mark = 'hit' | 'target' | 'cause' | 'decoy' | 'journey' | 'focus' | 'touched';

const strength: Record<Mark, number> = { journey: 1, hit: 2, touched: 3, target: 3, focus: 3, decoy: 4, cause: 5 };

export interface Highlight {
  nodes: Map<string, Mark>;
  edges: Map<string, Mark>;
  // badges: short text drawn under a node (composite member names, template hit counts).
  badges: Map<string, string>;
  active: boolean;
}

export class Index {
  faults = new Map<string, Fault>();
  constructor(public b: Bundle) {
    for (const f of b.faults) this.faults.set(f.id, f);
  }
  // entryPath is users -> entry Service -> the workloads behind it.
  entryPath(entry: string): { nodes: string[]; edges: string[] } {
    const nodes = ['users', entry];
    const edges: string[] = [];
    for (const e of this.b.graph.edges) {
      if (e.kind === 'enters' && e.to === entry) edges.push(e.id);
      if (e.kind === 'selects' && e.from === entry) {
        edges.push(e.id);
        nodes.push(e.to);
      }
    }
    return { nodes, edges };
  }
}

export function highlight(ix: Index, sel: Selection): Highlight {
  const h: Highlight = { nodes: new Map(), edges: new Map(), badges: new Map(), active: sel !== null };
  const put = (m: Map<string, Mark>, id: string, mark: Mark) => {
    const old = m.get(id);
    if (!old || strength[mark] >= strength[old]) m.set(id, mark);
  };
  const markFault = (f: Fault, mark: Mark) => {
    for (const n of f.nodes) put(h.nodes, n, mark);
    for (const e of f.edges ?? []) put(h.edges, e, mark);
  };
  const markJourneys = (f: Fault) => {
    if (f.journeys.basis !== 'entry') return;
    const entry = ix.b.journeys[0]?.entry;
    if (!entry) return;
    const p = ix.entryPath(entry);
    p.nodes.forEach((n) => put(h.nodes, n, 'journey'));
    p.edges.forEach((e) => put(h.edges, e, 'journey'));
  };
  if (!sel) return h;
  switch (sel.kind) {
    case 'template': {
      const t = ix.b.templates.find((x) => x.name === sel.id);
      const count = new Map<string, number>();
      for (const id of t?.faults ?? []) {
        const f = ix.faults.get(id);
        if (!f) continue;
        markFault(f, 'hit');
        for (const n of f.nodes) count.set(n, (count.get(n) ?? 0) + 1);
      }
      for (const [n, c] of count) if (c > 1) h.badges.set(n, `×${c}`);
      break;
    }
    case 'fault': {
      const f = ix.faults.get(sel.id);
      if (!f) break;
      markJourneys(f);
      markFault(f, 'target');
      if (f.root_cause.node) put(h.nodes, f.root_cause.node, 'cause');
      break;
    }
    case 'composite': {
      const c = ix.b.composites.find((x) => x.id === sel.id);
      for (const m of c?.members ?? []) {
        const f = ix.faults.get(m.fault);
        if (!f) continue;
        const mark: Mark = m.role === 'decoy' ? 'decoy' : 'cause';
        markFault(f, mark);
        for (const n of f.nodes) {
          const prev = h.badges.get(n);
          h.badges.set(n, prev ? `${prev}, ${m.name}` : m.name);
        }
      }
      break;
    }
    case 'node':
      put(h.nodes, sel.id, 'focus');
      for (const e of ix.b.graph.edges) {
        if (e.from === sel.id || e.to === sel.id) put(h.edges, e.id, 'focus');
      }
      break;
    case 'journey': {
      const j = ix.b.journeys.find((x) => x.name === sel.id);
      if (!j) break;
      const p = ix.entryPath(j.entry);
      p.nodes.forEach((n) => put(h.nodes, n, 'journey'));
      p.edges.forEach((e) => put(h.edges, e, 'journey'));
      break;
    }
  }
  return h;
}
