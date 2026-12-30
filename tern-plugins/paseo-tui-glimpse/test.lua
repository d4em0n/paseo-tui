local handler, open_handler
tern = {route = {link = function(fn) assert(handler == nil); handler = fn end,
    open = function(fn) assert(open_handler == nil); open_handler = fn end}}
dofile("tern-plugins/paseo-tui-glimpse/window.lua")

local count = 0
local id = 4503599627370501 -- same exact value Lua receives for a remote pane
local default_pane = {pane=id,kind="terminal",program="zsh",running={line="paseo-tui --host 127.0.0.1:6767"}}
local function check(url, expected, pane, mods, clicked, fallback)
    local p = pane or default_pane
    local cx = {session={panes=function() return {p} end}}
    if not fallback then
        cx.session.pane=function(self, i) assert(i == (clicked or id)); return p end
    end
    local result = handler({url=url,pane=clicked or id,mods=mods or {}},cx)
    if expected then
        assert(result and result.how=="glimpse" and result.path==expected,
            "expected "..expected..", got "..tostring(result and result.path))
    else
        assert(result==nil, "unexpected route "..tostring(url))
    end
    count=count+1
end
check("/opt/project/debug/work-shmlock-l3/serial.log:487-592",nil)
check("/opt/project/src/a.go:45:3",nil)
check("/opt/project/src/a.go#L10-L20",nil)
check("file:///opt/project/a%20b.txt","/opt/project/a b.txt")
check("file:///opt/project/%E6%B5%8B%E8%AF%95.txt","/opt/project/测试.txt")
check("file://localhost/opt/project/a.txt","/opt/project/a.txt")
check("file:///C:/Users/test/My%20File.txt","C:/Users/test/My File.txt")
check("C:/Users/test/a.txt:12-17",nil)
check("C:\\Users\\test\\a.txt:12-17",nil)
check("/opt/a%20b.txt:12-17",nil)
check("/opt/file.txt","/opt/file.txt",{pane=id,kind="terminal",program="/usr/local/bin/paseo-tui"})
check("/opt/file.txt","/opt/file.txt",{pane=id,kind="terminal",program="powershell",running={line='"C:\\Program Files\\paseo-tui.exe" --host x'}})
check("/opt/file.txt","/opt/file.txt",nil,nil,nil,true)
check("file:///opt/file.txt",nil,nil,{alt=true})
check("https://example.com/a",nil)
check("javascript:foo",nil)
check("file://remote.example/opt/a",nil)
check("file://user@localhost/opt/a",nil)
check("file:////server/share/a",nil)
check("//server/share/a",nil)
check("\\\\?\\C:\\Windows\\foo",nil)
check("file:///%00evil",nil)
check("file:///opt/%1bfoo",nil)
check("file:///opt/%0Afoo",nil)
check("file:///opt/%C2%80foo",nil)
check("file:///opt/%E2%80%AEfoo",nil)
check("file:///opt/%FFfoo",nil)
check("file:///opt/%253Bfoo",nil)
check("file:///opt/%zzfoo",nil)
check("file:///opt/%foo",nil)
check("file:///opt/a.txt:12",nil)
check("file:///opt/a.txt:12-17",nil)
check("file:///opt/a%23L12",nil)
check("file:///opt/a?x=1",nil)
check("/opt/evil\nfile",nil)
check("relative/a.txt",nil)
check("/opt/file.txt",nil,{pane=id,kind="terminal",program="zsh",title="paseo-tui",running={line="echo paseo-tui"}})
check("/opt/file.txt",nil,{pane=id,kind="terminal",program="zsh",running={line="ssh remote paseo-tui"}})
check("/opt/file.txt",nil,{pane=id,kind="terminal",program="zsh",running={line="paseo-tui --help && echo hi"}})
check("/opt/file.txt",nil,{pane=id,kind="terminal",program="zsh",running={line="paseo-tui --help; echo hi"}})
check("/opt/file.txt",nil,{pane=id,kind="terminal",program="paseo-tui",at_prompt=true})
check("/opt/file.txt",nil,{pane=id,kind="terminal",program="paseo-tui",exited=true})
check("/opt/file.txt",nil,{pane=id,kind="browser",program="paseo-tui"})
check("/opt/file.txt",nil,default_pane,nil,id+1)
check("/opt/file.txt",nil,default_pane,nil,id+1,true)

check("file:///opt/a.txt:12:3",nil)
check("file:///opt/a.txt%3A12%3A3",nil)
check("/opt/a.txt:12:3",nil)
check("/opt/a.txt#L12C3-L17C5",nil)
check("/opt/a.txt",nil,{pane=id,kind="terminal",program="paseo-tui",exited=0})
local function open_check(req, expected, pane, focused, host, fail_api)
    local p = pane or default_pane
    local cx = {session={focused=function() return focused or id end,
        pane=function(self, n) return n==p.pane and p or nil end},
        hosts={current=function() return host or {name="dev-linux",state="connected",panes={id}} end}}
    if fail_api then cx.hosts=nil end
    local result=open_handler(req,cx)
    if expected then
        assert(result and result.path==req.path and result.how=="glimpse"
            and result.line==nil and result.col==nil, "invalid position routing")
        -- Match Tern's open_from: only path/how change; native position and host survive.
        local native = {path=req.path,how=req.how,line=req.line,col=req.col,host=req.host}
        native.path=result.path; native.how=result.how
        assert(native.line==req.line and native.col==req.col and native.host==req.host)
    else
        assert(result==nil,"unexpected positioned route")
    end
    count=count+1
end
local req={path="/opt/project/debug/work-shmlock-l3/serial.log",line=487,col=nil,host="dev-linux",how="default",origin="link"}
open_check(req,true)
open_check({path="/opt/project/src/a.go",line=45,col=3,host="dev-linux",how="default",origin="link"},true)
open_check({path="C:/Users/test/a.txt",line=12,col=1,host="dev-linux",how="default",origin="link"},true)
open_check(req,false,{pane=id,kind="terminal",program="zsh",running={line="echo paseo-tui"}})
open_check(req,false,nil,id+1)
open_check(req,false,nil,nil,{name="other-linux",state="connected",panes={id}})
open_check(req,false,nil,nil,{name="dev-linux",state="connected",panes={id+1}})
open_check(req,false,nil,nil,{name="dev-linux",state="stalled",panes={id}})
open_check(req,false,nil,nil,nil,true)
open_check(req,false,{pane=id,kind="terminal",program="paseo-tui",exited=0})
for _,origin in ipairs({"palette","files","drop","system","cli","carly"}) do
    req.origin=origin; open_check(req,false)
end
req.origin="link"
for _,how in ipairs({"beside","below","split","tab","replace","over","preview","glimpse"}) do
    req.how=how; open_check(req,false)
end
req.how="default"
req.line=nil; open_check(req,false)
req.line=0; open_check(req,false)
req.line=-1; open_check(req,false)
req.line=1.5; open_check(req,false)
req.line=math.huge; open_check(req,false)
req.line=487; req.col=0; open_check(req,false)
req.col=nil
req.host=""; open_check(req,false)
req.host="dev-linux"; req.path="relative/file.txt"; open_check(req,false)
req.path="//network/share/a"; open_check(req,false)
req.path="/opt/project/evil\nfile"; open_check(req,false)
print(count.." mocked Tern route assertions passed")

