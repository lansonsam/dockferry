/** 可复现的伪随机（mulberry32），让种子数据每次启动都一样 */
export function seeded(seed: number) {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

export const rnd = Math.random;
export const randInt = (min: number, max: number, r: () => number = rnd) => Math.floor(r() * (max - min + 1)) + min;
export const pick = <T>(arr: readonly T[], r: () => number = rnd): T => arr[Math.floor(r() * arr.length)];
/** 按权重挑选 */
export function weighted<T>(items: readonly (readonly [T, number])[], r: () => number = rnd): T {
  const total = items.reduce((s, [, w]) => s + w, 0);
  let x = r() * total;
  for (const [v, w] of items) {
    x -= w;
    if (x <= 0) return v;
  }
  return items[items.length - 1][0];
}

let counter = 0;
export const uid = (prefix = "") => `${prefix}${Date.now().toString(36)}${(counter++).toString(36)}${Math.floor(rnd() * 1e6).toString(36)}`;

export const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

export const uuidLike = (r: () => number = rnd) =>
  "xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx".replace(/[xy]/g, (c) => {
    const v = Math.floor(r() * 16);
    return (c === "x" ? v : (v & 0x3) | 0x8).toString(16);
  });

export const daysAgo = (d: number, h = 0) => new Date(Date.now() - d * 86400_000 - h * 3600_000).toISOString();
export const minutesAgo = (m: number) => new Date(Date.now() - m * 60_000).toISOString();
