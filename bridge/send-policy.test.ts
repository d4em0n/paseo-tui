import test from "node:test";
import assert from "node:assert/strict";
import { chooseSendBehavior, assertSendSupported } from "./send-policy.ts";

test("ordinary sends steer known built-in providers, never omit behavior", () => {
  for (const provider of ["codex", "claude", "pi", "omp", "opencode"]) {
    assert.equal(chooseSendBehavior({ provider }, "continue"), "steer");
  }
});
test("unknown or explicitly non-steering provider safely queues", () => {
  assert.equal(chooseSendBehavior({ provider: "external" }, "continue"), "queue");
  assert.equal(chooseSendBehavior(undefined, "continue"), "queue");
  assert.equal(chooseSendBehavior({ provider: "codex", capabilities:{supportsActiveTurnSteering:false} }, "continue"), "queue");
  assert.equal(chooseSendBehavior({ provider: "external", capabilities:{supportsActiveTurnSteering:true} }, "continue"), "steer");
});
test("pending approval, provider slash command and explicit queue do not steer", () => {
  const codex = { provider: "codex" };
  assert.equal(chooseSendBehavior({ ...codex,pendingPermissions:[{id:"permission"}] }, "continue"), "queue");
  assert.equal(chooseSendBehavior(codex, " /model"), "queue");
  assert.equal(chooseSendBehavior(codex, "continue", "queue"), "queue");
  assert.equal(chooseSendBehavior(codex, "look at this image", undefined, true), "queue");
  assert.equal(chooseSendBehavior(codex, "continue", "steer"), "steer");
  assert.throws(()=>chooseSendBehavior(codex,"continue","interrupt"), /Not sent:/);
});
test("queue requires the host feature and never silently downgrades to interrupt", () => {
  assert.doesNotThrow(()=>assertSendSupported("steer", undefined));
  assert.doesNotThrow(()=>assertSendSupported("queue", {nonAgentMessageQueue:true}));
  assert.throws(()=>assertSendSupported("queue", {}), /Not sent:/);
  assert.throws(()=>assertSendSupported("queue", {nonAgentMessageQueue:false}), /Not sent:/);
});
