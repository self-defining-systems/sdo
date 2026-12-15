// Formatting shared by the Runs pages. Unknown is always "–", never 0.

export const dash = '–';

export function num(v: number | null | undefined, digits = 0): string {
  if (v === null || v === undefined || Number.isNaN(v)) return dash;
  return v.toFixed(digits);
}

export function secs(v: number | null | undefined): string {
  if (v === null || v === undefined) return dash;
  if (Math.abs(v) < 120) return `${Math.round(v)} s`;
  const m = Math.floor(Math.abs(v) / 60);
  const s = Math.round(Math.abs(v) % 60);
  return `${v < 0 ? '-' : ''}${m}m${String(s).padStart(2, '0')}s`;
}

export function signed(v: number | null | undefined, unit = ''): string {
  if (v === null || v === undefined) return dash;
  const r = Math.round(v);
  return `${r > 0 ? '+' : ''}${r}${unit}`;
}

export function bytes(v: number | null | undefined): string {
  if (v === null || v === undefined) return dash;
  const u = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  let x = v;
  while (x >= 1024 && i < u.length - 1) {
    x /= 1024;
    i++;
  }
  return `${x.toFixed(x < 10 && i > 0 ? 1 : 0)} ${u[i]}`;
}

export function ago(iso: string | undefined, now: number): string {
  if (!iso) return dash;
  const d = (now - Date.parse(iso)) / 1000;
  if (d < 0) return 'just now';
  if (d < 90) return `${Math.round(d)} s ago`;
  if (d < 5400) return `${Math.round(d / 60)} min ago`;
  if (d < 172800) return `${Math.round(d / 3600)} h ago`;
  return `${Math.round(d / 86400)} d ago`;
}

export function clock(iso: string | undefined): string {
  if (!iso) return dash;
  return new Date(iso).toISOString().slice(11, 19);
}

export function when(iso: string | undefined): string {
  if (!iso) return dash;
  return new Date(iso).toISOString().replace('T', ' ').slice(0, 19) + 'Z';
}

// gradeTone classes a grade for colour: good, bad, neutral.
export function gradeTone(g: string | undefined): string {
  if (!g) return '';
  if (/unsafe|net-harmful|not diagnosed/.test(g)) return 'bad';
  if (/cause removed|tolerated|helped|covered up|^diagnosed|partly/.test(g)) return 'good';
  return 'neutral';
}

// shortFault keeps an instance ID readable: template@target, parameters cut.
export function shortFault(f: string): string {
  return f.length > 70 ? f.slice(0, 67) + '…' : f;
}
