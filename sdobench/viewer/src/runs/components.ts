import type { Graph } from '../lib/bundle';

// The one normalizer of component names for the run graph: sdobench observes
// "deployment/api", operators say "Deployment/api", the catalog's nodes are
// "deploy/api" (or a label). Kind is matched case-insensitively.
const kinds: Record<string, string> = {
  deployment: 'deploy',
  deployments: 'deploy',
  deploy: 'deploy',
  'deployment.apps': 'deploy',
  statefulset: 'sts',
  statefulsets: 'sts',
  sts: 'sts',
  'statefulset.apps': 'sts',
  daemonset: 'ds',
  daemonsets: 'ds',
  ds: 'ds',
  service: 'svc',
  services: 'svc',
  svc: 'svc',
};

export function nodeOf(graph: Graph, component: string | undefined): string | null {
  if (!component) return null;
  const ids = new Set(graph.nodes.map((n) => n.id));
  if (ids.has(component)) return component;
  const parts = component.split('/');
  const name = parts[parts.length - 1];
  if (parts.length >= 2) {
    const k = kinds[parts[0].toLowerCase()];
    if (k && ids.has(`${k}/${name}`)) return `${k}/${name}`;
  }
  const byLabel = graph.nodes.filter((n) => n.label === name);
  return (byLabel.find((n) => n.kind !== 'service') ?? byLabel[0])?.id ?? null;
}
