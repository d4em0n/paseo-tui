# Paseo TUI file glimpses

Optional **window-only** Tern plugin. Ctrl-clicking a file hyperlink from a running Paseo TUI opens Tern's temporary file glimpse overlay instead of a new split. Click outside or press Esc to dismiss. Hold Alt as well to use Tern's normal link handling. Web links and other panes are untouched.

## Install (Windows viewer of remote Linux)

In a **local Windows PowerShell**, not a terminal on the remote Linux host:

```powershell
git clone --depth 1 --branch fix/large-session-reliability https://github.com/d4em0n/paseo-tui.git paseo-tui-glimpse-src
tern plugin install .\paseo-tui-glimpse-src\tern-plugins\paseo-tui-glimpse
```

For an existing installation of 0.1.0, update the source and replace the plugin:

```powershell
git -C .\paseo-tui-glimpse-src pull --ff-only
tern plugin install .\paseo-tui-glimpse-src\tern-plugins\paseo-tui-glimpse --force
```

Tern loads this plugin on the viewer; it applies to remote panes in that viewer too. No change to the remote Paseo daemon is needed. If the plugin is not loaded, use Tern's Reload Plugins command. Do not change the Program links security setting.

To remove it: `tern plugin remove paseo-tui-glimpse`.

The plugin routes only explicit file links whose exact originating pane is positively identified as running `paseo-tui`; unrecognized command wrappers and ambiguous filenames safely keep native handling. It does not read files, run commands, use the network, or change the focused pane. Tern performs file opening on the originating pane's host. For positioned file links, Tern parses the line/range first and the plugin changes only the file placement. If its originating TUI pane or host cannot be positively identified, the native open is preserved. Exact native line positioning in the glimpse requires testing against the installed viewer.

## Regression test

From the repository root, run `lua tern-plugins/paseo-tui-glimpse/test.lua` using Lua 5.4. Tests stub Tern's route registration and pane lookup; they do not exercise a native viewer.

API references: [window routes](https://docs.stencil.so/tern/reference/api-window.html), [placement and routing](https://docs.stencil.so/tern/guides/routing.html), [window/host architecture](https://docs.stencil.so/tern/concepts/architecture.html).
