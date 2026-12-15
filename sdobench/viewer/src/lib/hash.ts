import type { Selection } from './highlight';

// A selection lives in the URL hash so it can be linked to and survives a
// reload: #fault=<instance id>, #template=<name>, #composite=<id>,
// #node=<graph node id>, #journey=<name>.
const kinds = ['fault', 'template', 'composite', 'node', 'journey'] as const;

export function toHash(sel: Selection): string {
  return sel ? `#${sel.kind}=${encodeURIComponent(sel.id)}` : '';
}

export function fromHash(hash: string): Selection {
  const m = /^#([a-z]+)=(.+)$/.exec(hash);
  if (!m || !(kinds as readonly string[]).includes(m[1])) return null;
  try {
    return { kind: m[1], id: decodeURIComponent(m[2]) } as Selection;
  } catch {
    return null;
  }
}
