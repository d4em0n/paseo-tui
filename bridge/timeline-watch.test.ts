import test from "node:test";
import assert from "node:assert/strict";
import { TimelineWatcher, PAGE_SIZE } from "./timeline-watch.ts";

const wait = () => new Promise(resolve => setImmediate(resolve));
const delay = (ms: number) => new Promise(resolve => setTimeout(resolve, ms));
const cursor = (seq: number, epoch = "e") => ({ epoch, seq });
const item = (n: number) => ({ type: "user_message", text: `message ${n}` });
const update = (agentId: string, seq: number, epoch = "e") => ({
  type: "agent_stream",
  payload: { agentId, epoch, seq, event: { type: "timeline", item: item(seq) }, timestamp: "2026-12-30T00:00:00Z" },
});
function defer<T>() {
  let resolve!: (value: T) => void, reject!: (err: Error) => void;
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}
class Subscription {
  ready = Promise.resolve();
  listener: any;
  released = false;
  subscribe(listener: any) { this.listener = listener; }
  release() { this.released = true; return Promise.resolve(); }
  snapshot(value = {}) { this.listener.snapshot(value); }
  update(message: any) { this.listener.update(message); }
}
class FakeClient {
  fetches: any[] = [];
  subs: Subscription[] = [];
  head = 20000;
  epoch = "e";
  pending: ReturnType<typeof defer<any>>[] = [];
  pause = false;
  observeTimeline(ids: string[], options?: any) {
    assert.equal(ids.length, 1);
    const sub = new Subscription();
    Object.assign(sub, { ids, options });
    this.subs.push(sub);
    return sub;
  }
  page(agentId: string, options: any) {
    assert(options.limit > 0 && options.limit <= PAGE_SIZE);
    assert.equal(options.direction, "before");
    assert.equal(options.projection, "projected");
    const end = options.cursor ? options.cursor.seq - 1 : this.head;
    const start = Math.max(1, end - options.limit + 1);
    return {
      agentId, epoch: this.epoch, window: { maxSeq: this.head },
      startCursor: end >= start ? cursor(start, this.epoch) : null,
      endCursor: end >= start ? cursor(end, this.epoch) : null,
      hasOlder: start > 1, hasNewer: end < this.head, reset: false,
      entries: Array.from({ length: Math.max(0, end - start + 1) }, (_, i) => ({ seqStart: start+i, seqEnd: start+i, item: item(start+i) })),
    };
  }
  fetchAgentTimeline(agentId: string, options: any) {
    this.fetches.push({ agentId, options });
    const page = this.page(agentId, options);
    if (!this.pause) return Promise.resolve(page);
    const d = defer<any>();
    this.pending.push(d);
    return d.promise;
  }
  latest() { return this.subs.at(-1)!; }
}
function setup() {
  const messages: any[] = [];
  const c = new FakeClient();
  const w = new TimelineWatcher(m => messages.push(m), 2);
  w.setClient(c);
  return { messages, c, w };
}

test("huge history fetch is server-bounded; older page adjacent; unchanged A/B/A does not fetch on return", async () => {
  const { messages, c, w } = setup();
  w.select("A", 1, null);
  c.latest().snapshot();
  await wait();
  const h = messages.find(m => m.type === "history");
  assert.equal(h.items.length, PAGE_SIZE);
  assert.equal(h.cursor.seq, c.head);
  assert.equal(h.hasOlder, true);
  const older: any = await w.older("A", 1, h.start);
  assert.equal(older.items.length, PAGE_SIZE);
  assert.equal(older.positions.at(-1).end, h.start.seq - 1);
  const before = c.fetches.length;
  w.select("B", 2, null);
  c.latest().snapshot();
  await wait();
  w.select("A", 3, h.cursor);
  c.latest().snapshot({ timelines: { A: "current" } });
  await wait();
  assert.equal(c.fetches.length, before+1);
  assert.equal(messages.filter(m => m.type === "history" && m.agentId === "A").length, 1);
  assert.equal(messages.at(-1).watchGen, 3);
  w.setClient(null);
});

test("late old fetch, rapid switch and out of order commands cannot overwrite latest selection", async () => {
  const { messages, c, w } = setup();
  c.pause = true;
  w.select("A", 1, null);
  const a1 = c.latest(); a1.snapshot();
  w.select("B", 2, null);
  const b = c.latest(); b.snapshot();
  w.select("A", 3, null);
  const a2 = c.latest(); a2.snapshot();
  w.unselect(2);
  w.select("C", 1, null);
  assert.equal(c.subs.length, 3);
  assert(a1.released && b.released && !a2.released);
  for (const i of [1,0,2]) {
    const req = c.fetches[i];
    c.pending[i].resolve(c.page(req.agentId, req.options));
    await wait();
  }
  a1.update(update("A", c.head+1));
  b.update(update("B", c.head+2));
  assert.deepEqual(messages.filter(m => m.type === "history").map(m => [m.agentId,m.watchGen]), [["A",3]]);
  assert(!messages.some(m => m.type === "event"));
  w.setClient(null);
});

test("live overlapping rows are filtered, gaps recover via bounded snapshot, no replay duplicates", async () => {
  const { messages, c, w } = setup();
  c.pause = true;
  const head = c.head;
  w.select("A", 1, null);
  const a = c.latest(); a.snapshot();
  a.update(update("A", head-1)); // already covered by the snapshot
  a.update(update("A", head+1)); // after it
  a.update(update("A", head+1)); // duplicate
  c.pending[0].resolve(c.page("A", c.fetches[0].options));
  await wait();
  assert.deepEqual(messages.filter(m => m.type === "event").map(m => m.cursor.seq), [head+1]);
  c.head += 3;
  a.update(update("A", c.head)); // missing head+2
  assert.equal(c.fetches.length, 2);
  c.pending[1].resolve(c.page("A", c.fetches[1].options));
  await wait();
  assert.equal(messages.filter(m => m.type === "event").length, 1);
  assert.equal(messages.filter(m => m.type === "history").at(-1).cursor.seq, c.head);
  a.update(update("A", c.head+1));
  assert.deepEqual(messages.filter(m => m.type === "event").map(m => m.cursor.seq), [head+1,c.head+1]);
  w.setClient(null);
});

test("replacement invalidates in-flight fetch; a failed request retries without clearing history", async () => {
  const { messages, c, w } = setup();
  c.pause = true;
  w.select("A", 1, cursor(c.head));
  const a = c.latest(); a.snapshot({ timelines: { A: "behind" } });
  a.update({ type:"agent.timeline.replacement", payload:{agentId:"A",epoch:"new"} });
  c.pending[0].resolve(c.page("A", c.fetches[0].options));
  await wait();
  assert(!messages.some(m => m.type === "history"));
  assert.equal(c.fetches.length, 2);
  c.pending[1].reject(new Error("Transport is closed"));
  await delay(20);
  assert(messages.some(m => m.type === "timeline_status"));
  assert(!messages.some(m => m.type === "history"));
  assert.equal(c.fetches.length, 3);
  c.epoch = "new";
  c.pending[2].resolve(c.page("A", c.fetches[2].options));
  await wait();
  assert.equal(messages.filter(m => m.type === "history").at(-1).cursor.epoch, "new");
  w.setClient(null);
});

test("reconnect uses last delivered cursor; stale old client messages cannot affect it", async () => {
  const { messages, c, w } = setup();
  w.select("A", 1, null); c.latest().snapshot();
  await wait();
  const a = c.latest();
  a.update(update("A", c.head+1));
  w.setClient(null);
  const next = new FakeClient();
  next.head = c.head+1;
  w.setClient(next);
  assert.deepEqual((next.latest() as any).options.cursors.A, cursor(next.head));
  next.latest().snapshot({ timelines: { A: "current" } });
  await wait();
  assert.equal(next.fetches.length, 0);
  a.update(update("A", next.head+1));
  assert.equal(messages.filter(m => m.type === "event").length, 1);
  next.latest().update(update("A", next.head+1));
  assert.equal(messages.filter(m => m.type === "event").length, 2);
  w.setClient(null);
});

test("buffer overflow cannot silently accept a missing delta", async () => {
  const { messages, c, w } = setup();
  c.pause = true;
  w.select("A", 1, null);
  c.latest().snapshot();
  const oldHead = c.head;
  for (let i=1; i<=800; i++) c.latest().update(update("A", oldHead+i));
  c.pending[0].resolve(c.page("A", c.fetches[0].options));
  await wait();
  assert.equal(c.fetches.length, 2);
  c.head += 800;
  c.pending[1].resolve(c.page("A", c.fetches[1].options));
  await wait();
  assert.equal(messages.filter(m => m.type === "event").length, 0);
  assert.equal(messages.filter(m => m.type === "history").at(-1).cursor.seq, c.head);
  w.setClient(null);
});
