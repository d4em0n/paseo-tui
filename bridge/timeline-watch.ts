// The TUI uses one selected chat subscription. The UI owns the displayed cache;
// its last applied cursor is supplied on every selection, so a freshness check
// never claims rows that the UI has already evicted or has not actually seen.
export type Cursor = { epoch: string; seq: number };
type Json = Record<string, unknown>;
type Update = { type: string; payload: Json };
type Page = { agentId: string; epoch: string; window: { maxSeq: number }; startCursor: Cursor | null; endCursor: Cursor | null; hasOlder: boolean; hasNewer: boolean; reset: boolean; entries: { seqStart: number; seqEnd: number; item: unknown }[] };
type Observation = {
  ready: Promise<unknown>;
  release(): Promise<void>;
  subscribe(observer: { snapshot(value: unknown): void; update(message: any): void; error(error: unknown): void }): unknown;
};
export type TimelineClient = {
  observeTimeline(ids: string[], options?: { cursors?: Record<string, Cursor> }): Observation;
  fetchAgentTimeline(id: string, options: { direction: "before"; cursor?: Cursor; limit: number; projection: "projected"; timeout: number }): Promise<Page>;
};
export const PAGE_SIZE = 24;
const PAGE_BYTES = 8 * 1024 * 1024;
const BUFFER_BYTES = 4 * 1024 * 1024;
const BUFFER_EVENTS = 512;
const TIMEOUT = 15000;
const errorText = (error: unknown) => error instanceof Error ? error.message : String(error);
const sameCursor = (a: Cursor | null, b: Cursor | null) => !!a && !!b && a.epoch === b.epoch && a.seq === b.seq;
const cursorOf = (p: Json): Cursor | null => typeof p.epoch === "string" && Number.isSafeInteger(p.seq) && Number(p.seq) >= 0 ? { epoch: p.epoch, seq: Number(p.seq) } : null;

// Request a strict last page with `before` and no cursor. The pinned daemon's
// `tail` page can expand across all source rows spanned by an interleaved tool.
// A before page with no cursor and wholeTurns omitted does not expand that way.
function displayPage(page: Page) {
  const retained: Page["entries"] = [];
  let bytes = 0;
  for (let i = page.entries.length - 1; i >= 0; i--) {
    const row = page.entries[i];
    const size = Buffer.byteLength(JSON.stringify(row.item));
    if (bytes + size > PAGE_BYTES) {
      // Pinned hosts already cap individual timeline items (~64/256 KiB).
      // A pathological oversized object is still represented, not silently lost.
      if (!retained.length) retained.push({ ...row, item: { type: "notification", level: "warning", message: "A very large history item was omitted from the terminal view." } });
      break;
    }
    retained.push(row);
    bytes += size;
  }
  retained.reverse();
  return {
    items: retained.map(row => row.item),
    positions: retained.map(row => ({ start: row.seqStart, end: row.seqEnd })),
    start: retained.length ? { epoch: page.epoch, seq: retained[0].seqStart } : page.startCursor,
    hasOlder: page.hasOlder || retained.length < page.entries.length,
  };
}

type Desired = { agentId: string; generation: number; cursor: Cursor | null };
type Session = {
  desired: Desired; client: TimelineClient; subscription: Observation | null;
  cursor: Cursor | null; ready: boolean; fetching: boolean; revision: number; pending: boolean;
  buffer: { message: Update; bytes: number }[]; bytes: number; dropped: Cursor | null; unpositioned: boolean;
  timer: ReturnType<typeof setTimeout> | null; failures: number;
};

export class TimelineWatcher {
  private desired: Desired | null = null;
  private generation = -1;
  private client: TimelineClient | null = null;
  private active: Session | null = null;
  private readonly emit: (msg: Json) => void;
  private readonly retryMs: number;
  constructor(emit: (msg: Json) => void, retryMs = 1000) { this.emit = emit; this.retryMs = retryMs; }

  setClient(client: TimelineClient | null): void {
    if (this.client === client) return;
    if (this.active && this.desired) this.desired.cursor = this.active.cursor;
    this.stop();
    this.client = client;
    this.activate();
  }

  select(agentId: string, generation: number, cursor: Cursor | null): void {
    if (!Number.isSafeInteger(generation) || generation <= this.generation) return;
    this.generation = generation;
    this.stop();
    this.desired = { agentId, generation, cursor };
    this.activate();
  }

  unselect(generation: number): void {
    if (!Number.isSafeInteger(generation) || generation <= this.generation) return;
    this.generation = generation;
    this.desired = null;
    this.stop();
  }

  private stop(): void {
    const s = this.active;
    this.active = null;
    if (!s) return;
    if (s.timer) clearTimeout(s.timer);
    void s.subscription?.release().catch(() => {});
  }

  private current(s: Session): boolean { return this.active === s && this.client === s.client; }
  private send(s: Session, message: Json): void {
    if (this.current(s)) this.emit({ ...message, agentId: s.desired.agentId, watchGen: s.desired.generation });
  }

  private activate(): void {
    if (!this.client || !this.desired) return;
    const s: Session = { desired: this.desired, client: this.client, subscription: null,
      cursor: this.desired.cursor, ready: false, fetching: false, revision: 0, pending: false,
      buffer: [], bytes: 0, dropped: null, unpositioned: false, timer: null, failures: 0 };
    this.active = s;
    this.subscribe(s);
  }

  private subscribe(s: Session): void {
    if (!this.current(s)) return;
    if (s.timer) { clearTimeout(s.timer); s.timer = null; }
    // Deactivate callbacks from a previous subscription before releasing it.
    const old = s.subscription;
    s.subscription = null;
    void old?.release().catch(() => {});
    s.ready = false;
    s.revision++;
    s.buffer = []; s.bytes = 0; s.dropped = null; s.unpositioned = false;
    const cursor = s.cursor;
    let sub: Observation;
    try {
      sub = s.client.observeTimeline([s.desired.agentId], cursor ? { cursors: { [s.desired.agentId]: cursor } } : undefined);
      s.subscription = sub;
    } catch (error) {
      this.retry(s, error, true);
      return;
    }
    let first = true;
    const currentSub = () => this.current(s) && s.subscription === sub;
    sub.subscribe({
      snapshot: (value) => {
        if (!currentSub()) return;
        const timelines = (value as { timelines?: Record<string, string> })?.timelines;
        // A later restoration may carry the original cursor, not our latest live cursor.
        const fresh = first && sameCursor(cursor, s.cursor) && timelines?.[s.desired.agentId] === "current";
        first = false;
        this.sync(s, fresh);
      },
      update: (message: Update) => {
        if (!currentSub() || message.payload.agentId !== s.desired.agentId) return;
        if (message.type === "agent.timeline.replacement") {
          s.ready = false; s.revision++; s.buffer = []; s.bytes = 0; s.dropped = null; s.unpositioned = false;
          this.sync(s, false);
        } else if (message.type === "agent_stream") {
          this.live(s, message);
        }
      },
      error: (error) => { if (currentSub()) this.retry(s, error, true); },
    });
    void sub.ready.catch(error => { if (currentSub()) this.retry(s, error, true); });
  }

  private retry(s: Session, error: unknown, resubscribe: boolean): void {
    if (!this.current(s)) return;
    if (s.timer) {
      if (!resubscribe) return;
      clearTimeout(s.timer); s.timer = null;
    }
    s.ready = false;
    if (resubscribe) {
      const old = s.subscription;
      s.subscription = null;
      s.revision++;
      void old?.release().catch(() => {});
    }
    this.send(s, { type: "timeline_status", error: errorText(error) });
    const delay = Math.min(30000, this.retryMs * 2 ** Math.min(s.failures++, 5));
    s.timer = setTimeout(() => {
      s.timer = null;
      if (!this.current(s)) return;
      if (resubscribe) this.subscribe(s);
      else this.sync(s, false);
    }, delay);
  }

  private enqueue(s: Session, message: Update): void {
    const bytes = Buffer.byteLength(JSON.stringify(message.payload));
    s.buffer.push({ message, bytes }); s.bytes += bytes;
    while (s.buffer.length > BUFFER_EVENTS || s.bytes > BUFFER_BYTES) {
      const removed = s.buffer.shift()!; s.bytes -= removed.bytes;
      const pos = cursorOf(removed.message.payload);
      if (pos) s.dropped = pos;
      else if ((removed.message.payload.event as Json)?.type === "timeline") s.unpositioned = true;
    }
  }

  private live(s: Session, message: Update): void {
    if (!s.ready) { this.enqueue(s, message); return; }
    const p = message.payload;
    const timeline = (p.event as Json)?.type === "timeline";
    const pos = cursorOf(p);
    if (timeline && pos && s.cursor) {
      if (pos.epoch === s.cursor.epoch && pos.seq <= s.cursor.seq) return;
      if (pos.epoch !== s.cursor.epoch || pos.seq !== s.cursor.seq + 1) {
        s.ready = false;
        this.enqueue(s, message);
        this.sync(s, false);
        return;
      }
    }
    if (timeline) s.cursor = pos;
    let event = p.event;
    if (timeline && Buffer.byteLength(JSON.stringify(event)) > PAGE_BYTES) {
      event = { type: "timeline", item: { type: "notification", level: "warning", message: "A very large live item was omitted from the terminal view." } };
    }
    this.send(s, { type: "event", event, timestamp: p.timestamp, cursor: timeline ? pos : undefined });
  }

  private sync(s: Session, fresh: boolean): void {
    if (!this.current(s) || !s.subscription) return;
    if (s.timer) return;
    if (s.fetching) { s.pending = true; return; }
    s.ready = false;
    s.fetching = true;
    if (!fresh) this.send(s, { type: "timeline_syncing" });
    const revision = s.revision;
    const run = async () => {
      if (!fresh) {
        // Page count and wire exposure both stay small. If host-side rejection is
        // size related, subsequent retries reduce the requested count further.
        const limit = Math.max(1, PAGE_SIZE >> Math.min(s.failures, 4));
        const page = await s.client.fetchAgentTimeline(s.desired.agentId, { direction: "before", limit, projection: "projected", timeout: TIMEOUT });
        if (!this.current(s) || revision !== s.revision) return;
        if (page.agentId !== s.desired.agentId || page.hasNewer) throw new Error("Unexpected history page");
        const pos = { epoch: page.epoch, seq: page.window.maxSeq };
        // If the current cache has exactly this head, leave the UI and scroll alone.
        if (!sameCursor(s.cursor, pos)) {
          this.send(s, { type: "history", ...displayPage(page), cursor: pos });
        }
        s.cursor = pos;
      }
      if (!this.current(s) || revision !== s.revision) return;
      s.failures = 0;
      // The snapshot covers all positioned events up to its head. Replay only
      // later ones, in arrival order, using sequence gaps to repair races.
      if (s.unpositioned || (s.dropped && (!s.cursor || s.dropped.epoch !== s.cursor.epoch || s.dropped.seq > s.cursor.seq))) {
        s.unpositioned = false; s.dropped = null;
        s.pending = true;
        return;
      }
      const pending = s.buffer;
      s.buffer = []; s.bytes = 0; s.dropped = null; s.unpositioned = false;
      s.ready = true;
      this.send(s, { type: "timeline_ready", cursor: s.cursor });
      for (const { message } of pending) {
        // Legacy unpositioned updates during synchronization cannot be reconciled
        // safely. Revalidate the page rather than replaying a possibly covered delta.
        if ((message.payload.event as Json)?.type === "timeline" && !cursorOf(message.payload)) {
          s.ready = false; s.pending = true;
          continue;
        }
        this.live(s, message);
      }
    };
    void run().catch(error => { if (revision === s.revision) this.retry(s, error, false); }).finally(() => {
      s.fetching = false;
      if (this.current(s) && s.pending && !s.timer) {
        s.pending = false;
        this.sync(s, false);
      }
    });
  }

  async older(agentId: string, generation: number, start: Cursor): Promise<unknown> {
    const s = this.active;
    if (!s || !this.current(s) || s.desired.agentId !== agentId || s.desired.generation !== generation || !s.ready || s.cursor?.epoch !== start.epoch) throw new Error("Chat is still updating; retry when connected");
    const revision = s.revision;
    const page = await s.client.fetchAgentTimeline(agentId, { direction: "before", cursor: start, limit: PAGE_SIZE, projection: "projected", timeout: TIMEOUT });
    if (!this.current(s) || revision !== s.revision || !s.ready) throw new Error("Chat changed while loading older messages");
    if (page.reset || page.epoch !== start.epoch) {
      this.sync(s, false);
      throw new Error("History changed; refreshing the latest messages");
    }
    const result = displayPage(page);
    if (page.agentId !== agentId || (result.start && result.start.seq >= start.seq)) throw new Error("Unexpected older history page");
    return result;
  }
}
