import assert from "node:assert/strict";
import test from "node:test";
import { bytes, duration, inOrder, parseChannels, tone } from "../src/format.ts";

test("bytes", () => {
  assert.equal(bytes(0), "0 B");
  assert.equal(bytes(1536), "1.5 KiB");
  assert.equal(bytes(1024 * 1024 - 1), "1.0 MiB");
  assert.equal(bytes(25 * 1024 ** 3), "25 GiB");
});
test("duration", () => {
  assert.equal(duration(0), "1 s");
  assert.equal(duration(90), "2 min");
  assert.equal(duration(3700), "1 h 2 min");
});
test("channels", () => {
  assert.deepEqual(parseChannels(" #a, #b key\n#c ,"), [{ name: "#a" }, { name: "#b", key: "key" }, { name: "#c" }]);
});
test("tone", () => {
  assert.equal(tone({ status: "waiting_network", needs_attention: true }), "bad");
  assert.equal(tone({ status: "waiting_network", needs_attention: false }), "wait");
});
test("queue order", () => {
  const l = [{ id: "a", priority: 0, position: 1 }, { id: "b", priority: -1, position: 2 }, { id: "c", priority: 0, position: 3 }, { id: "d", priority: 1, position: 4 }];
  assert.equal(inOrder(l).map((d) => d.id).join(""), "dacb");
});
