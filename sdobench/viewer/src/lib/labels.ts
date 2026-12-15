// Human labels for the stable ids in the bundle. The data keeps its ids
// (fault_type, location, family); every place that shows them goes through here.

export type Option = { value: string; label: string };

export const FAULT_TYPE: Option[] = [
  { value: 'unavailable', label: 'Errors or outage' },
  { value: 'wrong', label: 'Wrong results' },
  { value: 'intermittent', label: 'Comes and goes' },
  { value: 'slow', label: 'Slow' },
  { value: 'exhausted', label: 'Runs out of a resource / hits a limit' },
];

export const LOCATION: Option[] = [
  { value: 'data', label: 'Data or storage' },
  { value: 'config', label: 'Configuration' },
  { value: 'process', label: 'Running process' },
  { value: 'link', label: 'Connection between components' },
  { value: 'entry', label: 'Front door / entry point' },
  { value: 'delivery', label: 'Rollout or deployment' },
  { value: 'dependency', label: 'External dependency or credentials' },
  { value: 'platform', label: 'Kubernetes / node' },
];

export const FAMILY: Option[] = [
  { value: 'bad-change', label: 'Someone pushed a bad change' },
  { value: 'environment', label: 'The environment changed: node pressure, network trouble, a rotated credential' },
  { value: 'latent', label: 'Hidden until something triggers it' },
];

const lookup = (opts: Option[]) => (v: string) => opts.find((o) => o.value === v)?.label ?? v;
export const faultTypeLabel = lookup(FAULT_TYPE);
export const locationLabel = lookup(LOCATION);
export const familyLabel = lookup(FAMILY);

// Short forms for the tags in a list row, where the full label is too long.
export const SHORT_FAMILY: Record<string, string> = { 'bad-change': 'Bad change', environment: 'Environment', latent: 'Latent' };
export const shortFamily = (v: string) => SHORT_FAMILY[v] ?? v;

export const cap = (s: string) => (s ? s[0].toUpperCase() + s.slice(1) : s);
