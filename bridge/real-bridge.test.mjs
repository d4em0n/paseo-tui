// Integration harness for the actual bundled bridge and the pinned daemon.
// It seeds synthetic in-memory timeline rows (not a user session), injects a
// TCP disconnect between bridge and daemon, and instruments page requests.
import test from "node:test";
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { createInterface } from "node:readline";
import net from "node:net";
import { mkdtemp, rm } from "node:fs/promises";
import { hostname, tmpdir } from "node:os";
import path from "node:path";
import { pathToFileURL } from "node:url";
const root = path.resolve(import.meta.dirname, "..");
const upstream = path.resolve(process.env.PASEO_SRC || path.join(root, ".paseo-src"));
const fromPaseo = (p) => import(pathToFileURL(path.join(upstream,p)).href);

test("real daemon + bundled bridge: 70 MB history, paging, freshness, live and reconnect", { timeout: 90000 }, async () => {
  const { createTestPaseoDaemon } = await fromPaseo("packages/server/dist/server/server/test-utils/paseo-daemon.js");
  const { MockLoadTestAgentClient } = await fromPaseo("packages/server/dist/server/server/agent/providers/mock-load-test-agent.js");
  const { DaemonClient } = await fromPaseo("packages/client/dist/daemon-client.js");
  const { WebSocket } = await fromPaseo("node_modules/ws/wrapper.mjs");
  const home = await mkdtemp(path.join(tmpdir(), "paseo-tui-integration-"));
  const d = await createTestPaseoDaemon({ isDev: true, agentClients: { mock: new MockLoadTestAgentClient() } });
  let client, child, proxy;
  const sockets = new Set();
  try {
    client = new DaemonClient({ url: `ws://127.0.0.1:${d.port}/ws`, clientId: "tui-test-writer", webSocketFactory: url => new WebSocket(url), reconnect: {enabled:false} });
    await client.connect();
    const a = await client.createAgent({ provider:"mock", cwd:home, title:"Huge synthetic chat", model:"ten-second-stream" });
    const b = await client.createAgent({ provider:"mock", cwd:home, title:"Small synthetic chat", model:"ten-second-stream" });
    const manager = d.daemon.agentManager;
    // The projection's source-span expansion is exercised by a long-running
    // tool that started before 1,100 large intervening messages.
    const n = 1100;
    const text = "x".repeat(64*1024);
    const tool = (status) => ({ type:"tool_call", callId:"long-running", name:"synthetic", status, detail:{type:"plain_text",text:"test"} });
    const items = [tool("running"), ...Array.from({length:n}, (_,i) => ({type:"user_message",text:`row ${i} ${text}`,messageId:`msg-${i}`})), tool("completed")];
    await manager.timeline.append({agentId:a.id},items.map(item=>({item})));
    await manager.timeline.append({agentId:b.id},[{item:{type:"user_message",text:"small",messageId:"b1"}}]);
    const requests = [];
    const fetch = manager.fetchTimeline.bind(manager);
    manager.fetchTimeline = async (agentId, options) => {
      const page = await fetch(agentId,options);
      requests.push({agentId,options, count:page.rows.length});
      return page;
    };
    let connections = 0;
    proxy = net.createServer(socket => {
      connections++;
      const dest = net.connect(d.port,"127.0.0.1");
      sockets.add(socket); sockets.add(dest);
      socket.pipe(dest).pipe(socket);
      socket.on("error",()=>dest.destroy()); dest.on("error",()=>socket.destroy());
      socket.on("close",()=>{sockets.delete(socket);dest.destroy();});
      dest.on("close",()=>{sockets.delete(dest);socket.destroy();});
    });
    await new Promise((resolve,reject)=>proxy.listen(0,"127.0.0.1",resolve).once("error",reject));
    const port = proxy.address().port;
    child = spawn(process.execPath,[path.join(root,"bridge/dist/paseo-bridge.mjs"),"--host",`127.0.0.1:${port}`], {
      env:{...process.env,PASEO_HOME:path.join(home,"client-home"),PASEO_AGENT_ID:"",PASEO_WORKSPACE_ID:""},stdio:["pipe","pipe","pipe"]
    });
    let stderr = "";
    child.stderr.on("data", c=>stderr=(stderr+c).slice(-8000));
    const messages = [];
    const waiters = new Set();
    createInterface({input:child.stdout}).on("line",line=>{
      const m = JSON.parse(line); messages.push(m);
      for(const waiter of [...waiters]) if (waiter.predicate(m)) { waiters.delete(waiter); waiter.resolve(m); }
    });
    const next = (predicate, after=0) => {
      const found=messages.slice(after).find(predicate); if(found)return Promise.resolve(found);
      return new Promise((resolve,reject)=>{
        const waiter={predicate, resolve:m=>{clearTimeout(timer);resolve(m);}};
        const timer=setTimeout(()=>{waiters.delete(waiter);reject(new Error(`Bridge timeout; last messages: ${JSON.stringify(messages.slice(-4).map(m=>({type:m.type,state:m.state,error:m.error,message:m.message,agentId:m.agentId,watchGen:m.watchGen})))}; stderr: ${stderr}`));},20000);
        waiters.add(waiter);
      });
    };
    let id=0;
    const send=(op,fields={})=>{
      const requestId=++id, after=messages.length;
      child.stdin.write(JSON.stringify({id:requestId,op,...fields})+"\n");
      return next(m=>m.type==="res" && m.id===requestId,after).then(m=>{assert.equal(m.ok,true,m.error);return m.data;});
    };
    assert.equal((await next(m=>m.type==="connected")).daemonHostname, hostname());
    await next(m=>m.type==="agents" && m.agents.some(x=>x.id===a.id));
    let mark=messages.length;
    await send("watch",{agentId:a.id,watchGen:1});
    const first=await next(m=>m.type==="history"&&m.watchGen===1,mark);
    await next(m=>m.type==="timeline_ready"&&m.watchGen===1,mark);
    assert.equal(first.items.length,24);
    assert.equal(first.cursor.seq,n+2);
    assert.equal(first.hasOlder,true);
    assert.equal(requests.at(-1).options.direction,"before");
    assert.equal(requests.at(-1).count,24);
    const older=await send("older",{agentId:a.id,watchGen:1,start:first.start});
    assert.equal(older.items.length,24);
    assert.equal(older.positions.at(-1).end,first.start.seq-1);
    mark=messages.length;
    await send("watch",{agentId:b.id,watchGen:2});
    await next(m=>m.type==="timeline_ready"&&m.watchGen===2,mark);
    const before=requests.length;
    mark=messages.length;
    await send("watch",{agentId:a.id,watchGen:3,cursor:first.cursor});
    await next(m=>m.type==="timeline_ready"&&m.watchGen===3,mark);
    assert.equal(requests.length,before,"unchanged cached chat does not request history");
    assert(!messages.slice(mark).some(m=>m.type==="history"&&m.watchGen===3));
    mark=messages.length;
    await manager.appendTimelineItem(a.id,{type:"assistant_message",text:"LIVETEST",messageId:"live1"});
    const live=await next(m=>m.type==="event"&&m.event?.item?.text==="LIVETEST",mark);
    assert.equal(live.cursor.seq,n+3);
    mark=messages.length;
    for (const socket of sockets) socket.destroy();
    await next(m=>m.type==="conn"&&m.state==="disconnected",mark);
    await manager.appendTimelineItem(a.id,{type:"user_message",text:"DURING-OFFLINE",messageId:"offline1"});
    const recovered=await next(m=>m.type==="history"&&m.watchGen===3&&m.items?.some(i=>i.text==="DURING-OFFLINE"),mark);
    assert.equal(recovered.cursor.seq,n+4);
    await next(m=>m.type==="timeline_ready"&&m.watchGen===3,mark);
    assert.equal(connections,2,"one reconnect, no parallel socket");
    assert(!requests.some(r=>r.options?.limit===0 || r.count>24),"all requests bounded");
    // The real mock provider holds an actual running tool in one turn. A
    // normal TUI send must steer that turn, not cancel/restart it; Ctrl+G's
    // explicit queue must wait. No sourceAgentId/impersonation is used.
    const steering = await client.createAgent({provider:"mock",cwd:home,title:"Steering regression",model:"ten-second-stream"});
    mark=messages.length;
    await send("watch",{agentId:steering.id,watchGen:4});
    await next(m=>m.type==="timeline_ready"&&m.watchGen===4,mark);
    mark=messages.length;
    const initial=await send("send",{agentId:steering.id,text:"hold a running shell tool call for 7000ms"});
    assert.equal(initial.requestedBehavior,"steer");
    const running=await next(m=>m.type==="event"&&m.watchGen===4&&m.event?.item?.type==="tool_call"&&m.event.item.status==="running",mark);
    const turn=(await client.fetchAgent(steering.id)).agent.activeTurn?.turnId;
    assert.ok(turn,"original turn running");
    const follow=await send("send",{agentId:steering.id,text:"stay in this turn"});
    assert.equal(follow.requestedBehavior,"steer");
    assert.equal((await client.fetchAgent(steering.id)).agent.activeTurn?.turnId,turn,"steer preserves active turn");
    const injected=await next(m=>m.type==="event"&&m.watchGen===4&&m.event?.item?.type==="user_message"&&m.event.item.text==="stay in this turn",mark);
    const queued=await send("send",{agentId:steering.id,text:"run only after this turn",behavior:"queue"});
    assert.equal(queued.requestedBehavior,"queue");
    assert.equal(queued.deliveryStatus,"queued");
    assert.equal((await client.fetchAgent(steering.id)).agent.activeTurn?.turnId,turn,"queue preserves active turn");
    const completed=await next(m=>m.type==="event"&&m.watchGen===4&&m.event?.item?.callId===running.event.item.callId&&m.event.item.status==="completed",mark);
    assert.ok(completed);
    assert(messages.indexOf(injected)<messages.indexOf(completed),"steer arrived before the original tool finished");
    const delivered=await next(m=>m.type==="event"&&m.watchGen===4&&m.event?.item?.type==="user_message"&&m.event.item.text==="run only after this turn",mark);
    assert(messages.indexOf(delivered)>messages.indexOf(completed),"queued prompt dispatched only after tool completion");
    assert(!messages.slice(mark).some(m=>m.watchGen===4&&m.event?.type==="turn_canceled"),"normal send never canceled the mock foreground tool");
    console.log("Verified mid-tool native steering, original turn and tool completion, explicit queue receipt.");
    console.log(`Verified ${n} × 64 KiB user rows, interleaved tool, ${requests.length} bounded requests, one reconnect.`);
  } finally {
    if(child){child.stdin.end(); child.kill("SIGTERM");}
    for(const socket of sockets)socket.destroy();
    if(proxy) await new Promise(resolve=>proxy.close(resolve));
    if(client)await client.close();
    await d.close();
    await rm(home,{recursive:true,force:true});
  }
});
