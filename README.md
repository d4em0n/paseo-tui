<div align="center">

# paseo-tui

**A fast, keyboard-first terminal client for [Paseo](https://github.com/getpaseo/paseo): run and steer your coding agents without leaving the terminal.**

[![CI](https://github.com/d4em0n/paseo-tui/actions/workflows/ci.yml/badge.svg)](https://github.com/d4em0n/paseo-tui/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/d4em0n/paseo-tui?sort=semver&color=a99bff)](https://github.com/d4em0n/paseo-tui/releases/latest)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)
![Platforms](https://img.shields.io/badge/platforms-macOS%20%7C%20Linux%20%7C%20Windows-555)
![Go](https://img.shields.io/github/go-mod/go-version/d4em0n/paseo-tui)

<img src="docs/demo.gif" alt="A tour of paseo-tui: an agent streaming its work, moving to a finished agent with the details panel and its syntax-highlighted edit diff, the command center jumping to an agent that asks two questions, answering them in one form, slash commands, and the settings panel" width="100%">

</div>

Paseo runs AI coding agents (Claude Code, Codex, Copilot, OpenCode, Oh My Pi, and more) in isolated workspaces
and worktrees. Its desktop app is great, but if you live in the terminal you want the same power one keystroke
away. paseo-tui gives you the desktop app's model (**projects → workspaces → agent tabs**) as a snappy TUI.
It works with your local Paseo daemon or any remote one, over SSH or the network.

> [!NOTE]
> paseo-tui is an independent, community-built client. It is not affiliated with or endorsed by the Paseo project.

## Highlights

- **Everything live.** Agent state, transcripts, permissions, questions and subagents stream from the
  daemon in real time. Nothing is polled.
- **The desktop's mental model.** A sidebar of projects and numbered workspaces with status at a glance:
  needs input, failed, working, ready to review. Agents appear as tabs on top of each workspace, with their
  model and thinking level. Group by project or by status.
- **Start work fast.** `N` opens **New workspace**: pick the project, the project directory or a fresh
  **git worktree**, the branch to start from, the provider, model and thinking level, then type the task.
  The daemon names the workspace and branch after your prompt.
- **Steer agents.** Enter steers known providers (like the native Paseo composer); unknown providers, attachments, slash commands or pending permissions queue. Ctrl+G queues explicitly. Paseo’s human steer can still replace a turn if its provider refuses steering; use Ctrl+G when interruption must never happen. Queue requires Paseo v0.18.2+. Paste images, stop a run, and switch model, thinking or mode
  mid-session (`m`). **Fork** an agent (`f`) into a new tab or workspace that starts from its chat history,
  and **rename** agents (`r`).
- **Answer in place.** Tool permissions open for review, and questions (such as Claude's
  AskUserQuestion) open as one form with every question: pick options or type your own answer.
- **Slash commands and skills.** `/` lists the agent's commands and skills, as in the desktop.
  `/clear` starts a fresh agent with the same setup, `/exit` archives it.
- **See what's happening.** Markdown transcripts with tables, collapsible thinking, tool calls with
  output, a live progress line ("⠋ Running Bash: npm test · 1:24"), and a **details panel** with
  context-window use, tokens, cost and the agent's task list.
- **Syntax-highlighted diffs.** With `v`, edits show as diffs with line numbers, tinted added and
  removed lines, and colours for the file's language; files read or written are highlighted too.
- **Subagents.** Claude Code tasks, Oh My Pi runs and delegated Paseo agents appear as a track under the
  conversation, and each can open as its own tab.
- **Find anything.** `p` fuzzy-searches every workspace *and the agents inside them*, plus actions.
  `H` opens **History**: every agent, archived ones too, restored with their worktree when you open one.
- **Plan usage.** `U` shows every provider account's limits as the desktop does: session and weekly
  windows with countdowns to their reset, a warning when the pace runs out early, credits and balances.
- **Peek at the code.** `e` opens the workspace in your editor, `F` in your file manager (ranger, yazi,
  lf or nnn), in a pane floating over the UI while agents keep streaming behind it.
- **Make it yours.** `c` opens the settings: what to show on start, the default provider, model and
  thinking level for new agents, the header, model labels, workspace numbers, keyboard hints, scroll
  speed and more. They're saved to `config.toml`, and edits to that file apply while the app runs.
- **Mouse too.** Click workspaces and tabs, drag to resize panels, select text to copy it, and scroll with
  wheel acceleration.
- **One self-contained binary** for macOS, Linux and Windows (arm64 and amd64). It doesn't even need
  Node.js installed when the Paseo app is.

## Install

### Fork development builds (recommended)

This fork distributes commit builds from [its main-branch CI](https://github.com/d4em0n/paseo-tui/actions/workflows/ci.yml).
Download the `paseo-tui-ci` artifact from a main push with successful bridge, lint, cross-build,
and native tests for your platform (the updater also checks the binary provenance step). The artifact contains these archives and `SHA256SUMS`:

| Platform | Archive |
|---|---|
| macOS, Apple Silicon | `paseo-tui_darwin_arm64.tar.gz` |
| macOS, Intel | `paseo-tui_darwin_amd64.tar.gz` |
| Linux, x86_64 / ARM64 | `paseo-tui_linux_amd64.tar.gz` / `paseo-tui_linux_arm64.tar.gz` |
| Windows, x86_64 / ARM64 | `paseo-tui_windows_amd64.zip` / `paseo-tui_windows_arm64.zip` |

Verify the archive against the manifest before extracting and installing it.
CI artifacts expire; use a recent successful main build. Do not install untrusted
pull-request artifacts. The upstream package-manager distributions are not this fork.

### Updating

```sh
paseo-tui update                  # newest eligible main-branch commit build
paseo-tui update --check          # check without installing
paseo-tui update --allow-cross-built # macOS only: opt into verified Ubuntu-built development binary
paseo-tui update --stable         # latest signed release from this fork, once available
paseo-tui update --stable --check # check the stable channel
```

On macOS, the default updater still requires successful native macOS tests.
If GitHub cannot allocate a macOS runner, explicitly opt into the development
cross-build with `paseo-tui update --allow-cross-built --check` (then omit
`--check` to install). It requires Ubuntu native tests, both Darwin test
binaries compiled on Ubuntu (not executed), all shared CI/security gates,
and a verified artifact; a failed or already-started macOS test cannot be
bypassed. The updater labels these builds as **not native macOS-tested**.
This option never applies to stable releases or automatic update notices.

The commit channel selects only verified main push CI builds from `d4em0n/paseo-tui`, never
upstream packages or pull-request builds. GitHub Actions artifact downloads may require
a logged-in GitHub CLI (`gh auth login`) or a token with read-only Actions access. The
updater verifies the artifact digest, archive checksum and binary build identity;
it replaces the executable atomically, without truncating an in-use binary.
For root-owned installations on supported Unix systems, it elevates only the final install.
A fork-specific release signing key and a published signed release are required for
stable updates; no upstream fallback. See [the fork update policy](docs/fork-updates.md).

Running fork TUI panes watch the local executable for restart prompts; these do not require GitHub polling. After a replacement
they offer **Restart this pane**; press `y` to reopen the same chat or `n` / Esc to
postpone. Press `R` or choose **Restart to update** in the command center when ready.
Unsent drafts, pending actions and open embedded editors delay restart. Other panes
and server-side agents keep running. The first install of these changes requires
one manual restart of each old pane.

### From source

Requires Go (see `go.mod`), Node.js 22.16+ and git.

```sh
git clone https://github.com/d4em0n/paseo-tui.git && cd paseo-tui
make            # the first build fetches Paseo's source to build the bridge (a few minutes)
./paseo-tui
```

### Requirements

- A **Paseo daemon** to talk to. The [Paseo desktop app](https://github.com/getpaseo/paseo) runs one for you;
  without the app, start one with `paseo daemon start` (or press `S` in paseo-tui).
- A JavaScript runtime for the embedded bridge. paseo-tui uses `node` from your `PATH`, or else the
  runtime built into the Paseo app, so nothing extra is usually needed.
- A terminal with true color and mouse support (Ghostty, kitty, WezTerm, Alacritty, iTerm2,
  Windows Terminal, …). tmux works too.

## Usage

```sh
paseo-tui                              # your local Paseo daemon (~/.paseo)
paseo-tui --host 192.168.1.20:6767     # a daemon elsewhere: host:port, tcp://, SSH, or a pairing URL
paseo-tui --home ~/.paseo-work         # another local daemon home
paseo-tui --tsp                        # experimental native Tern UI (Tern 1.0.7+)
paseo-tui --version
```

Press `?` inside the app for every shortcut.

### Experimental native Tern UI

Launch `paseo-tui --tsp` in a Tern 1.0.7+ pane, optionally with the same
`--host` or `--home` arguments. It renders native workspace navigation,
Markdown (including Mermaid/math), tool/diff cards, an editable composer and
user-selected attachment previews through Tern Surface Protocol. It keeps the
same Paseo bridge, bounded history/cache, send/queue policy and local-update
restart flow as the default UI. No webview or separate service is needed.
On terminals without the required TSP capabilities the app restores the
terminal and falls back to the normal TUI.

The native view is a focused chat, not a duplicate desktop sidebar. Existing sibling chats in the current workspace appear as native tabs above the composer; click a tab or use `Tab` / `Shift+Tab` to switch; a compact **+N** picker reveals additional tabs when the pane is narrow. The subagent pill (or `u`) opens a searchable list of the current chat’s subagents in this workspace; opening one adds a tab, and closing that tab returns to its parent without stopping any agent. Provider subagent transcripts are read-only. Each native conversation keeps its own unsent draft and attachments in memory; restart waits for drafts to be cleared or sent. Click the folder/chat chip or press `b` to open the searchable native conversation picker; `Ctrl+P` opens the full command center. Click the model chip for the native model/effort picker. Press `d` or click the context chip (when usage is reported) for the native read-only context panel. The transcript scrolls with Tern; Page Up/Down navigates message anchors, `G` returns to the latest message, and **Load earlier messages** retrieves older history. The ANSI mode retains its original sidebar and pixel-independent keyboard scrolling. Tern enhanced clipboard/file-drop works where the client delivers
supported MIME bytes or paths accessible to the machine running Paseo TUI.
Image previews are bounded and generated only from explicit draft attachments.
Untrusted transcript image URLs are not loaded automatically. Embedded
interactive terminal tools are unavailable in this experimental mode; launch
without `--tsp` for the complete keyboard-first terminal UI. Some infrequently
used forms still render as keyboard-operated dialogs.

<table>
<tr>
<td width="50%"><img src="docs/screenshot-main.png" alt="A finished agent's transcript with its task list, a syntax-highlighted edit diff with line numbers, its tabs, and the details panel with context use, cost and tasks"><br><sub><b>Workspaces and agents</b>: transcript with highlighted diffs (<code>v</code>), tabs and the details panel (<code>d</code>)</sub></td>
<td width="50%"><img src="docs/screenshot-palette.png" alt="The command center searching workspaces"><br><sub><b>Command center</b> (<code>p</code>): fuzzy search across workspaces and their agents</sub></td>
</tr>
<tr>
<td width="50%"><img src="docs/screenshot-question.png" alt="Two questions from an agent in one form, with checkboxes, radio buttons and a typed answer"><br><sub><b>Questions</b> (<code>enter</code>): every question in one form, or type your own answer</sub></td>
<td width="50%"><img src="docs/screenshot-new.png" alt="The New workspace form with project, worktree, branch, provider, model and thinking pickers"><br><sub><b>New workspace</b> (<code>N</code>): project, worktree, branch, model, prompt</sub></td>
</tr>
<tr>
<td width="50%"><img src="docs/screenshot-slash.png" alt="The slash command list above the message box, with commands and skills"><br><sub><b>Slash commands</b> (<code>/</code>): the agent's commands and skills</sub></td>
<td width="50%"><img src="docs/screenshot-settings.png" alt="The settings panel with sections for general, startup, header, tabs, sidebar and transcript"><br><sub><b>Settings</b> (<code>c</code>): saved to <code>config.toml</code> as you change them</sub></td>
</tr>
<tr>
<td width="50%"><img src="docs/screenshot-usage.png" alt="Plan usage: Claude and Codex accounts with session and weekly bars, reset countdowns, credits, a balance and an expired login"><br><sub><b>Plan usage</b> (<code>U</code>): limits, resets and credits of every account</sub></td>
<td width="50%"><img src="docs/screenshot-history.png" alt="History listing every agent with its project, workspace and provider"><br><sub><b>History</b> (<code>H</code>): every agent, archived ones too</sub></td>
</tr>
</table>

The screenshots and the GIF show made-up demo data; `make screenshots` and `make demo` record them with
[vhs](https://github.com/charmbracelet/vhs).

## Keyboard shortcuts

Single keys, as in lazygit, k9s or tig: `j` / `k` (and the arrows) move through the sidebar, `J` / `K`
scroll the transcript, and anything that stops or removes something asks first. Keys only act outside the
message box: `esc` leaves it, `i` or `enter` goes back in.

<details open>
<summary><b>Navigate</b></summary>

| Key | Action |
|---|---|
| `p` · `ctrl+p` · `:` | Command center: workspaces, agents, actions |
| `j` / `k` · `↓` / `↑` | Move through the sidebar (`home` / `end`: first / last row) |
| `{` / `}` | Previous / next workspace in tree order (works with the sidebar hidden) |
| `[` / `]` · `tab` · `1`…`9` | Previous / next agent tab, or jump to tab N (`alt+1…9` while writing) |
| `h` / `l` · `←` / `→` · `space` · `z` | Collapse / expand a project · toggle · collapse all the others |
| `o` | Group the sidebar by project or by status |
| `b` · `d` | Hide or show the sidebar · the details panel |
| `<` `>` · `,` `.` | Resize the sidebar · the details panel (or drag the dividers) |

</details>

<details open>
<summary><b>Work with agents</b></summary>

| Key | Action |
|---|---|
| `i` · `enter` | Write to the focused agent (`enter` steers/sends, `ctrl+g` explicitly queues, `alt+enter` adds a newline, `esc` leaves). When the agent waits on you, `enter` opens that instead |
| `/` | The agent's commands and skills, as in the desktop: `/` at the start of a message lists both, `/` later in a message lists skills. Type to filter, `↑` / `↓` choose, `tab` or `enter` inserts, `esc` closes |
| `/clear` · `/new` · `/exit` · `/q` | Handled by paseo-tui, as in the desktop: `/exit` archives the agent; `/clear` archives it and opens a fresh one with the same setup |
| `↑` / `↓` (in the composer) | Previous / next prompt from history |
| `ctrl+v` | Paste an image from the clipboard (pasting or dropping an image path works too) |
| `n` · `ctrl+n` | New agent in this workspace (a new tab) |
| `N` | New workspace (project directory or worktree, branch, provider, model, thinking) |
| `f` | Fork the agent: a new tab (or, via *Where*, a new workspace) with the same provider, model and mode that starts from its chat history |
| `r` | Rename the agent (its tab) |
| `m` | Agent settings: model, thinking level, mode, toggles such as Fast |
| `s` | Stop the running agent (asks; `s` again or `y` confirms) |
| `enter` · `x` | A pending tool permission: review it (the full command; `y` allows, `n` denies, `esc` decides later) · deny it straight away |
| `enter` · `x` | A pending question (e.g. Claude's AskUserQuestion): answer it in one scrollable form with every question, picking options or typing your own answer · dismiss it |
| `u` | Subagents of this agent; open one as a `↳` tab (`w` or `ctrl+w` closes it) |
| `a` | Archive the agent or the workspace, delete the agent, or remove a project (always confirms) |
| `delete` | Delete the agent permanently (asks; `fn+delete` on a Mac keyboard) |
| `H` | History, like the desktop's: every agent including archived ones, searchable; `enter` opens one, and restores it first (with its workspace or worktree) when archived |
| `U` | Plan usage, like the desktop's: each provider account's session and weekly limits, when they reset and whether the pace runs out first, credits and balances (`r` refreshes) |
| `c` | Settings: start-up view, default provider, model and thinking level for new agents, header (branch, PR, diff), model label, workspace numbers, thinking and tool output, scroll speed, keyboard hints, quit confirmation, terminal title, update check, editor and file manager. Saved to `config.toml` on every change |
| `e` | Open the workspace in your editor in a floating pane: `$VISUAL`, `$EDITOR`, else nvim or vim (`ctrl+\` hides it, `e` brings it back, quitting the editor closes it). GUI editors need their terminal mode, e.g. `VISUAL="emacs -nw"` |
| `F` | Browse the workspace's files in a floating pane with ranger, yazi, lf or nnn (the first one installed; `ctrl+\` hides it, `F` brings it back). Without one, opens the directory in Finder, Explorer or the Linux file manager |

</details>

<details>
<summary><b>View</b></summary>

| Key | Action |
|---|---|
| `J` / `K` · mouse wheel | Scroll the transcript (the wheel accelerates) |
| `ctrl+d` / `ctrl+u` · `pgdn` / `pgup` | Scroll half a page · a page |
| `g` / `G` | Top / bottom of the transcript (`G` follows new output) |
| `t` | Show / hide thinking |
| `v` | Verbose tool output: command output, and diffs and file contents with syntax highlighting |
| `alt+j` / `alt+k` · `alt+↓` / `alt+↑` | Scroll the details panel |
| `A` | Show archived agents |
| `ctrl+r` · `S` | Reload / reconnect · start the local daemon |
| `R` | Restart this pane to use an installed update |
| `?` | All shortcuts |
| `q` · `ctrl+c` | Quit (asks first; `y`, or the same key again, confirms) |

</details>

**Mouse:** click a workspace to open it, a project header to fold it, and a tab to switch (`×` or a
middle-click closes a subagent tab). Drag a `│` divider to resize. Drag over the transcript to select text;
it's copied when you let go.

## How it works

```mermaid
flowchart LR
    TUI["paseo-tui<br/><sub>Go · Bubble Tea</sub>"] <-->|"NDJSON over stdio"| Bridge["bridge<br/><sub>Paseo's client library</sub>"]
    Bridge <-->|"WebSocket"| Daemon["Paseo daemon<br/><sub>local or remote</sub>"]
    Daemon --> Agents["Claude Code · Codex · Copilot<br/>OpenCode · Oh My Pi · …"]
```

The Go program draws the interface. All communication with Paseo goes through a small **bridge**: a
JavaScript bundle built from Paseo's own client library and CLI code, embedded in the binary and started on
demand. Because it is Paseo's real client, it handles the protocol handshake, authentication, relays and
version differences exactly like the desktop app and the `paseo` CLI do. The daemon pushes updates, so the
UI reacts instantly and nothing is polled.

## Files

| What | Where |
|---|---|
| UI state per host (folded projects, panel widths, grouping, New-workspace choices) | `<config dir>/paseo-tui/state.json` |
| Settings (`c`, or edit the file: changes apply while the app runs) | `<config dir>/paseo-tui/config.toml` |
| Prompt history | `~/.local/state/paseo-tui/history.json` (`$XDG_STATE_HOME`) |
| Unpacked bridge, pasted images | `<cache dir>/paseo-tui/` |

`<config dir>` and `<cache dir>` are your OS defaults: `~/.config` and `~/.cache` on Linux,
`~/Library/Application Support` and `~/Library/Caches` on macOS, `%AppData%` and `%LocalAppData%` on Windows.

## Troubleshooting

<details>
<summary><b>"Daemon unreachable" or no workspaces</b></summary>

paseo-tui connects to `~/.paseo` by default. If your agents live in another daemon (the desktop app on
another machine, or a VM host), pass `--host host:port`. To start a local daemon without the desktop app,
run `paseo daemon start` or press `S`.
</details>

<details>
<summary><b>"no JavaScript runtime found"</b></summary>

Install Node.js 22.16+ or the Paseo desktop app; paseo-tui uses either automatically. You can also point it at
a runtime with `--node /path/to/node`.
</details>

<details>
<summary><b>Colors look off or text selection doesn't work</b></summary>

Use a terminal with true color support. paseo-tui captures the mouse for clicks and selection; most
terminals still allow native selection with `shift`+drag (`option`+drag in iTerm2).
</details>

<details>
<summary><b>Pasting images</b></summary>

`ctrl+v` reads an image from the clipboard via `wl-paste` (Wayland), `xclip` (X11), AppleScript (macOS)
or PowerShell (Windows). Pasting or dragging an image file's path works everywhere.
</details>

## Contributing

Issues and pull requests are very welcome. See **[CONTRIBUTING.md](CONTRIBUTING.md)** for the dev setup
(`make`, `make test`, `make lint`), a map of the code, and how releases work. The changes in each version
are in the **[changelog](CHANGELOG.md)**.

## Acknowledgements

- [**Paseo**](https://github.com/getpaseo/paseo) by Mohamed Boudra, the agent platform this client is built
  for; the bridge is built from its source.
- [**Charm**](https://charm.sh): Bubble Tea, Bubbles, Lip Gloss and Glamour power the interface.

## License

[Apache-2.0](LICENSE). Release binaries embed code from Paseo (also Apache-2.0); see [NOTICE](NOTICE).


### Large conversations (fork development build)

Recent messages load in small bounded pages, not by downloading the entire
session. Use **PageUp** or scroll up at the start of the transcript to load
earlier messages. Switching back to a recently viewed chat restores its
messages and scroll position from memory; unchanged chats need no history
request. Lost connections reconnect automatically while cached messages stay
visible. Use **Ctrl+R** to return to the newest page or request a reconnect.
Only a bounded history window is kept in the TUI; the daemon retains the
full conversation.

The fork's CI development archives are separate from signed stable releases and do not use upstream release credentials. See [updating](#updating) for channel details.


### Clickable files and links in Tern

The transcript emits OSC 8 terminal hyperlinks for web URLs and file paths,
including Markdown link labels, inline paths and Read/Write/Edit tool headings.
In Tern, Ctrl-click (Command-click on macOS), or use plain click if configured in
Settings → General → Links. Program links must be allowed in Settings →
Terminal → Security → Program links. Tern opens files in its native editor;
HTTP(S) links use your Tern link preference. A diagnostic suffix such as
`src/main.go:42:8`, `serial.log:487-592` or `serial.log#L487-L592` jumps to
the referenced start line in Tern on a POSIX host, for paths that need no URI
escaping. Other terminals and escaped filenames open the underlying file.

Relative file paths resolve against the selected agent's working directory,
not where paseo-tui was launched. For file links, run paseo-tui on the same
machine as the Paseo daemon (for example, in Tern's remote Linux terminal).
SSH, relay, or unmatched network-host paths stay plain text so they cannot
accidentally open an unrelated local file. HTTPS links still work.
