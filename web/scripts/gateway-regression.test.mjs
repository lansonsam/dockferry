import test from "node:test";
import assert from "node:assert/strict";
import { missingDirectRules } from "../lib/setup-rules.ts";
import { mergeFrames, padPoints } from "../lib/ws/live-frames.ts";
import { AUTO_EXCLUDE, matchedNodes } from "../lib/group-candidates.ts";

test("未启用、反向和任意一步中断后都只补缺失规则", () => {
  const wanted = missingDirectRules([]).map((r) => ({ ...r, enabled: true, invert: false, outbound: "direct" }));
  assert.equal(wanted.length, 3);
  for (let stop = 0; stop <= wanted.length; stop++) {
    const existing = [...wanted.slice(0, stop), ...wanted.map((r) => ({ ...r, enabled: false })), ...wanted.map((r) => ({ ...r, invert: true }))];
    const missing = missingDirectRules(existing);
    assert.equal(missing.length, 3 - stop);
    assert.deepEqual(missingDirectRules([...existing, ...missing.map((r) => ({ ...r, enabled: true, invert: false, outbound: "direct" }))]), []);
  }
});

test("客户端时间领先不挤掉回填，重复帧不刷新接收时间", () => {
  for (const size of [60, 300]) {
    const points = Array.from({ length: size }, (_, i) => ({ t: (i + 1) * 1000, up: 1, down: 2 }));
    const last = { ...points.at(-1), up: 0 };
    const prev = mergeFrames({ real: [], receivedAt: 0 }, [last], true, size, 9999999999);
    assert.equal(padPoints(prev.real, size).length, size);
    const filled = mergeFrames(prev, points, false, size, 99999999999);
    assert.equal(filled.real.length, size);
    assert.equal(filled.real[0].up, 1);
    assert.equal(filled.real.at(-1).up, 0);
    assert.equal(filled.receivedAt, prev.receivedAt);
  }
});

test("自动池排除费用和提示标签，保留手选与精确筛选", () => {
  const names = ["2x", "3X", "5倍", "10x", "倍率", "到期", "官网", "流量", "剩余", "星链", "南非", ...Array.from({ length: 234 }, (_, i) => "HK " + i)];
  const nodes = names.map((name) => ({ name, enabled: true }));
  const g = { type: "urltest", filter: ".*", excludeFilter: AUTO_EXCLUDE, members: ["HK 0", "3X"] };
  assert.deepEqual(matchedNodes(g, nodes), names.slice(-233, -209));
  assert.equal(matchedNodes({ ...g, filter: "^HK" }, nodes).length, 233);
});
