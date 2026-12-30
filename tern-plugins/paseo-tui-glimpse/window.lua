-- Window-only route: keep links on their originating Tern host and never
-- change the behavior of other panes, HTTP(S) links, or built-in commands.
local function executable(s)
    if type(s) ~= "string" then return false end
    local name = s:match("([^/\\]+)$")
    return name ~= nil and (name == "paseo-tui" or name:lower() == "paseo-tui.exe")
end

local function command_is_tui(line)
    if type(line) ~= "string" then return false end
    -- Only direct invocations; do not match grep/echo/ssh/other commands.
    -- Conservative rejection of compound commands rather than guessing
    -- which child is still running.
    if line:find("%c") or line:find("[;&|<>`$]") then return false end
    line = line:match("^%s*(.-)%s*$")
    local first = line:match('^"([^"]+)"%s') or line:match('^"([^"]+)"$')
        or line:match("^'([^']+)'%s") or line:match("^'([^']+)'$")
        or line:match("^(%S+)")
    return executable(first)
end

local function is_tui_pane(cx, id)
    if type(id) ~= "number" then return false end
    -- Pane identity is supplied by Tern; never use the focused pane or title.
    local pane
    if type(cx.session.pane) == "function" then
        pane = cx.session:pane(id)
    else
        for _, p in ipairs(cx.session:panes()) do
            if p.pane == id then pane = p; break end
        end
    end
    if not pane or pane.pane ~= id then return false end
    if pane.kind and pane.kind ~= "terminal" and pane.kind ~= "agent" then return false end
    if type(pane.exited) == "number" or pane.exited == true or pane.at_prompt == true then return false end
    if type(pane.running) == "table" and type(pane.running.line) == "string" then
        return command_is_tui(pane.running.line)
    end
    return executable(pane.program)
end

local function safe(s)
    if type(s) ~= "string" or #s == 0 or #s > 4096 then return false end
    if s:find("%c") then return false end
    -- Unicode control/format characters which can conceal a destination.
    if s:find("\194[\128-\159]") or s:find("\226\128[\170-\174]")
        or s:find("\226\129[\166-\169]") then return false end
    return utf8.len(s) ~= nil
end

local function percent_decode(s)
    -- Reject invalid percent escapes, then decode exactly once.
    if s:gsub("%%(%x%x)", ""):find("%%") then return nil end
    local decoded = s:gsub("%%(%x%x)", function(h) return string.char(tonumber(h,16)) end)
    if not safe(decoded) or decoded:find("%%%x%x") then return nil end
    return decoded
end

local function absolute(s)
    return s:match("^/[^/]") ~= nil or s:match("^%a:[/\\][^/\\]") ~= nil
end

local function file_target(url)
    if not safe(url) then return nil end
    local path
    if url:sub(1,7) == "file://" then
        local authority, encoded = url:match("^file://([^/]*)(/.*)$")
        if not authority or (authority ~= "" and authority:lower() ~= "localhost") then return nil end
        if encoded:find("[?#]") then return nil end
        path = percent_decode(encoded)
        if not path then return nil end
        -- Literal filename suffixes in a file URI must not be reparsed
        -- as line/range references. Fall back to native link handling.
        if path:match(":%d+$") or path:match(":%d+%-%d+$") or path:find("[?#]") then return nil end
        if path:match("^/%a:[/\\]") then path = path:sub(2) end
    elseif absolute(url) then
        -- In scheme-less Tern links the suffix is part of the reference.
        -- Keep :line[:col], :line-line and #Lline-Lline intact.
        path = percent_decode(url)
    else
        return nil
    end
    if not path or not safe(path) or not absolute(path) then return nil end
    -- Refuse UNC/network shares, Windows device paths or ambiguous
    -- absolute paths after decoding.
    if path:match("^[/\\][/\\]") or path:find("\\\\", 1, true) then return nil end
    return path
end

tern.route.link(function(link, cx)
    if type(link) ~= "table" or (link.mods and link.mods.alt) then return nil end
    local path = file_target(link.url)
    if not path or not is_tui_pane(cx, link.pane) then return nil end
    -- Tern's route.link Path decision treats the string as a literal path
    -- and creates a fresh Open without a position. Let native link parsing
    -- resolve the suffix and supply its line/column to route.open instead.
    if absolute(link.url) and (path:match(":%d+$") or path:match(":%d+%-%d+$")
        or path:match("#L%d+[^/\\]*$")) then return nil end
    -- Tern handles native file placement on the clicked pane's own host.
    -- Don't run commands, transfer files, or take focus ourselves.
    return { path = path, how = "glimpse" }
end)

local function positive_integer(n)
    return type(n) == "number" and n > 0 and n < 2^53 and n == math.floor(n)
end

-- Tern v1.0.4 and v1.0.7 focus the clicked pane before native link-origin
-- file opens, then route.open preserves the resolved Open.line and .col
-- when its Path decision changes only placement. Refuse if the exact
-- focused pane, live TUI, current host, and file position cannot be proved.
tern.route.open(function(req, cx)
    if type(req) ~= "table" or req.origin ~= "link" or req.how ~= "default" then return nil end
    if not positive_integer(req.line) or (req.col ~= nil and not positive_integer(req.col)) then return nil end
    if not safe(req.path) or not absolute(req.path) or req.path:match("^[/\\][/\\]") then return nil end
    if not safe(req.host) then return nil end
    local ok, matched = pcall(function()
        local id = cx.session:focused()
        if type(id) ~= "number" or not is_tui_pane(cx, id) then return false end
        local host = cx.hosts:current()
        if type(host) ~= "table" or host.name ~= req.host or host.state ~= "connected"
            or type(host.panes) ~= "table" then return false end
        for _, pane in ipairs(host.panes) do
            if pane == id then return true end
        end
        return false
    end)
    if not ok or not matched then return nil end
    -- Pass the resolved path unchanged. Tern retains line, col, and host.
    return { path = req.path, how = "glimpse" }
end)
