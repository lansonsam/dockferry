type TrafficPoint = { t: number; up: number; down: number };
type Frames = { real: TrafficPoint[]; receivedAt: number };

export function padPoints(existing: TrafficPoint[], maxPoints: number): TrafficPoint[] {
  const trimmed = existing.slice(-maxPoints);
  if (trimmed.length >= maxPoints) return trimmed;
  const anchor = trimmed.length > 0 ? trimmed[0].t : 0;
  const missing = maxPoints - trimmed.length;
  const pad = Array.from({ length: missing }, (_, i) => ({
    t: anchor - (missing - i) * 1000,
    up: 0,
    down: 0,
  }));
  return [...pad, ...trimmed];
}

export function mergeFrames(prev: Frames, incoming: TrafficPoint[], live: boolean, maxPoints: number, receivedAt: number): Frames {
  if (!incoming.length) return prev;
  const ordered = live ? [...prev.real, ...incoming] : [...incoming, ...prev.real];
  const unique = new Map(ordered.map((p) => [p.t, p]));
  const sorted = [...unique.values()].sort((a, b) => a.t - b.t);
  const latest = sorted[sorted.length - 1].t;
  const real = sorted.filter((p) => latest - p.t <= maxPoints * 1000).slice(-maxPoints);
  return { real, receivedAt: latest > (prev.real.at(-1)?.t ?? 0) ? receivedAt : prev.receivedAt };
}
