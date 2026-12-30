local handler
tern = {route = {link = function(fn) assert(handler == nil); handler = fn end}}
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
check("/opt/project/debug/work-shmlock-l3/serial.log:487-592","/opt/project/debug/work-shmlock-l3/serial.log:487-592")
check("/opt/project/src/a.go:45:3","/opt/project/src/a.go:45:3")
check("/opt/project/src/a.go#L10-L20","/opt/project/src/a.go#L10-L20")
check("file:///opt/project/a%20b.txt","/opt/project/a b.txt")
check("file:///opt/project/%E6%B5%8B%E8%AF%95.txt","/opt/project/测试.txt")
check("file://localhost/opt/project/a.txt","/opt/project/a.txt")
check("file:///C:/Users/test/My%20File.txt","C:/Users/test/My File.txt")
check("C:/Users/test/a.txt:12-17","C:/Users/test/a.txt:12-17")
check("C:\\Users\\test\\a.txt:12-17","C:\\Users\\test\\a.txt:12-17")
check("/opt/a%20b.txt:12-17","/opt/a b.txt:12-17")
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
print(count.." mocked Tern route assertions passed")
