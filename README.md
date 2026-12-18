# Claude Code → Go relay → Server-Sent Events → browser

> [!WARNING]
> **Proof of concept, 100% vibe coded.** Built entirely with AI, just to learn how Claude Code's
> OpenTelemetry export works. It is not production software: no auth, no tests, no persistence,
> and minimal error handling. Run it only on a trusted machine.

Claude Code's built-in OpenTelemetry **log events** (`user_prompt`, `api_request`,
`tool_result`, ...) are exported as OTLP HTTP/JSON to a tiny Go relay, which pushes
each event over Server-Sent Events to a single HTML page.

```
claude ──OTLP/HTTP JSON──▶ relay :4318/v1/logs ──SSE /events──▶ web/index.html
```

## Run

```sh
go run .                      # relay + dashboard on http://localhost:4318
open http://localhost:4318
```

### Launch button (macOS)

**New session** opens a new `claude` session in a terminal app, with the telemetry vars
exported and `--settings claude-hooks.json` passed. Sessions started this way don't need the `/status` approval below.
The terminal picker in the **⋯** menu lists whichever of Ghostty, iTerm2, Terminal, WezTerm, kitty and Alacritty are installed, and remembers your choice.
Sessions start in the folder the relay runs from. Use `go run . -launch-dir ~/code/other-repo` to start them somewhere else.

Ghostty has two entries:

- **Ghostty** starts a new Ghostty instance with its own window (`open -na Ghostty --args ... -e ...`).
- **Ghostty (new tab)** adds a tab to the front window of the Ghostty you already have open, using Ghostty's
  AppleScript support (Ghostty 1.4+). If Ghostty isn't running, it opens a new window instead. The first time,
  macOS asks whether the app running the relay (your terminal, for `go run .`) may control Ghostty. If you said no,
  allow it in System Settings > Privacy & Security > Automation and try again. It fails if your Ghostty config
  sets `macos-applescript = false`.

If Ghostty shows a **Configuration Errors** dialog when it opens, the problem is in your own Ghostty config, not in
the launch. Run `/Applications/Ghostty.app/Contents/MacOS/ghostty +validate-config` to see the file and line. The
dashboard also shows these errors after a Ghostty launch.

The relay only accepts a launch from this machine and from the dashboard's own origin, and it runs a fixed command.

### Room / Transcript / Raw / Insights

The **Claude HUB** sidebar gives each session a name (like `brave-otter`) and a pixel-art robot cat that reacts as it
works, waits for input, finishes, or goes idle. A green check in the sidebar and Room marks a finished session
until its next prompt or new work. Main-agent completion also uses the existing notification settings. Cards show
the terminal, activity, token and spend counters, and a subagent tree. The context bar estimates usage from
the main agent’s latest model request and the model’s context window. Click a session or agent to focus on it,
or click it again to clear the focus. Use **Rename** on a session card to set a display name saved in this browser.
Save a blank name to restore the generated one. Tracked sessions leave the sidebar and Room when Claude Code exits.
A resumed session returns when you send its next prompt. Inspect captured telemetry from Raw events and Insights.

- **Room** (`1`) seats each session’s cat at a desk. Cyan marks running work, amber marks a session that needs input, and green marks completion. The monitor shows the main agent and opens panes for subagents. The Room adds a row after every three desks. Click a desk or press `Enter` on it to open that session’s transcript.
- **Transcript** (`2`) shows your prompts and Claude’s replies. Expand a work summary for model calls, tools, and subagent steps, or click a message to expand its text. A long task that finishes cleanly gets confetti when reduced motion is off.
- **Raw events** (`3`) shows the event feed. Press `/` to search across attributes. Click group filters to toggle them, or Alt/⌘-click to show only one group.
- **Insights** (`4`) shows cost per turn, tokens by model, tool calls and failures, cost by agent, and the slowest steps.

Use **Inspect** on a step or click a raw row to see its attributes and the original record. Press `Esc` to
close the drawer or menu, or clear the focused search. Click **Spend** or **Tokens** for the totals breakdown.
Use **⋯** for connection status, notifications, pause, and clear.

### Needs input + notifications

OTel logs only report a permission decision *after* you answer it, so the dashboard can't tell from them that an
agent is waiting. `claude-hooks.json` configures HTTP hooks (`PermissionRequest`, `Notification`, and a few
"it moved on" hooks) that POST to the relay's `/v1/hooks`. When an agent is blocked, the dashboard shows:

- a **Needs input** inbox in the top bar with permissions and questions, oldest first. Click a request to jump
  to its step in the Transcript. Answer in Claude Code or dismiss the inbox item from the dashboard.
- an amber session card and agent row, and `(n) needs input` in the tab title
- a notification. Turn on **Notifications** once from the **⋯** menu to allow system notifications. They fire when the tab isn't
  focused; otherwise you get an in-page toast. Chrome notifications use the dashboard’s pixel cat icon.
  API errors also trigger alerts.
- a completion notification once Claude's `Stop` hook confirms a captured prompt has finished. The dashboard
  waits for pending input and any background tasks reported by the hook.

For a session you start yourself, add the hooks with `claude --settings claude-hooks.json`. The bundled settings
allow the relay at `localhost:4318` in Claude Code’s sandbox so the HTTP hooks can reach it.
Open `?demo` to see simulated sessions in every state and try opening or dismissing a request in the **Needs input** inbox.

### Manual start

Start Claude Code **from this folder**:

```sh
claude
```

The telemetry config lives only in `.claude/settings.json` (project scope).
Claude Code doesn't apply telemetry env vars from project settings until you approve them;
on first launch it shows *"This project's settings set telemetry environment variables. Run /status to…"*.
Run `/status`, approve, and restart `claude`.

Alternative (no approval needed, nothing global changed) — set the vars just for one run:

```sh
CLAUDE_CODE_ENABLE_TELEMETRY=1 OTEL_LOGS_EXPORTER=otlp \
OTEL_EXPORTER_OTLP_PROTOCOL=http/json OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318 \
OTEL_LOGS_EXPORT_INTERVAL=1000 OTEL_LOG_USER_PROMPTS=1 OTEL_LOG_TOOL_DETAILS=1 claude
```

### Seeing `<REDACTED>`?

By default Claude Code redacts prompt and response text. `OTEL_LOG_USER_PROMPTS=1` and
`OTEL_LOG_TOOL_DETAILS=1` turn that off (prompt text, response text, tool parameters).
If they're in `.claude/settings.json` but you still see redacted values, the project's
telemetry vars haven't been approved yet (see `/status` above) or `claude` wasn't restarted.

## Dev / hot reload

```sh
./dev.sh                      # relay with -dev, rebuilt and restarted when a .go file changes
./dev.sh -addr :4319          # extra args go to the relay (e.g. next to a relay already on :4318)
```

- **Dashboard:** with `-dev`, the relay polls `web/` and sends a `reload` event on `/dev/reload` (SSE) when a
  file changes. Open dashboards reload themselves.
- **Go:** `dev.sh` rebuilds on `*.go` / `go.mod` changes and restarts the relay. If the build fails, the old relay keeps
  running. The dashboard reloads once the new relay is up, because it sees a new boot ID on `/dev/reload`.
  `dev.sh` uses `fswatch` if it's installed and polls every 0.5s otherwise. [`air`](https://github.com/air-verse/air)
  works too if you already use it. Just pass `-dev` to the binary it runs.
- `-dev` is off for a plain `go run .`. A reload wipes the dashboard's in-memory history, so you only want it while you edit.
- `-addr` only changes where the relay listens. Launched sessions still send telemetry to `:4318`.

## Files

- `main.go` — relay (standard library only)
- `dev.go` — `-dev` live reload; `dev.sh` — rebuild/restart loop for development
- `web/index.html` — dashboard (plain JS, no build)
- `claude-hooks.json` — HTTP hooks that report "needs input" to the relay
- `.claude/settings.json` — project-local telemetry env

## POC limitations

- **No auth, all interfaces.** The relay listens on `:4318` on every network interface, and anyone
  who can reach it can post to `/v1/logs` or read the `/events` stream (which can include prompt text).
- **Logs only.** OTLP metrics and traces are ignored; token and cost stats come from fields inside log events.
- **In-memory only.** Nothing is stored; events reach only browsers connected at the time.
- No tests, CI, or packaging.
