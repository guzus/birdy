<p align="center">
  <img src="assets/birdy-logo.svg" alt="birdy logo" width="240">
</p>

# birdy

Lightweight multi-account X/Twitter CLI. Store multiple auth tokens and rotate
between accounts automatically to spread rate-limit pressure.

One Go binary. No Node runtime, no `node_modules`, nothing to install alongside
it.

```bash
brew trust guzus/tap && brew install guzus/tap/birdy
```

birdy began as a proxy in front of the [bird](https://github.com/steipete/bird)
CLI and still speaks its output format byte-for-byte. `--bird` runs that
original engine side by side when you install it separately, which is how
birdy's own output is verified — see [`docs/MIGRATION.md`](docs/MIGRATION.md).

## First Run (Install + Open TUI)

```bash
curl -fsSL https://raw.githubusercontent.com/guzus/birdy/main/install.sh | bash && birdy account add main && birdy tui
```

`birdy account add main` will prompt you for `auth_token` and `ct0` from your X/Twitter browser session.

## Interactive TUI

Launch the full-screen terminal interface with AI-powered chat:

```bash
birdy tui
```

![birdy TUI](assets/tui.png)

The TUI features:
- **Chat** — Ask birdy to read your timeline, search tweets, post, and more via Claude or Codex
- **Deep browsing** — Say "dive deeper" and birdy will autonomously explore threads, replies, and user profiles
- **Model switching** — Press `Ctrl+T` to cycle `sonnet`, `opus`, `haiku`, and `codex`
- **Account management** — Add, remove, and view accounts with `tab`
- **Chat history** — Conversations are saved as markdown in `~/.config/birdy/chats/` (set `BIRDY_TUI_HIDE_HISTORY=1` to disable)

## Birdy Web

Birdy Web is the React interface served by `birdy host`. Its invited workspace is
built for X-hitchhiking agents: a user asks for a timeline scan, research, or a
deep dive, then chooses an available server-registered model. Claude works
inside a disposable Bird Box sandbox when configured; Codex and OpenCode Go run
on the host. Each backend can use Birdy's bounded command surface, and birdy
randomly selects one configured X account for each command.

The hosted instance is available at [birdy.guzus.xyz](https://birdy.guzus.xyz).
Access is invite-only; DM [@uncanny_guzus](https://x.com/uncanny_guzus) on X to
request an invite code.

<p align="center">
  <img src="assets/bird-box-logo.png" alt="Bird Box logo" width="180">
  <br>
  <em>Bird Box — a sandbox for X-hitchhiking agents.</em>
</p>

The web app provides:

- **Timeline scans** — open a post as soon as it arrives from home, search, or news.
  The hosted model summarizes the fetched items into cards with links to their sources.
- **Streaming chat and Deep Dive** — `/api/chat` streams model text and birdy
  tool calls to the browser over server-sent events (SSE).
- **Browser-local persistence** — chat/card history is saved in that browser's
  `localStorage`; prompts and responses still pass through the birdy host, E2B,
  and the configured model provider during a request.
- **Invite-gated access** — the browser sends the configured invite code on
  API requests. Treat it as a full service credential: it grants X data access,
  the PTY TUI, and—unless read-only mode is enabled—mutating commands. Serve the
  host over TLS, set `BIRDY_READ_ONLY=1` for public research deployments, and
  rotate the code immediately after exposure.

The lower-level `/ws` route remains available to clients that want a
PTY-backed `birdy tui` session. It is separate from the React app at `/`.

### Run locally

Build the web client, then start the Go host:

```bash
(cd web && bun install && bun run build)
BIRDY_HOST_INVITE_CODE=local-dev go run . host --addr 127.0.0.1:8787
```

Open `http://127.0.0.1:8787` and enter `local-dev`. Add at least one birdy
account first, and have Claude Code installed/authenticated for local AI chat.
When `BIRDY_E2B_TEMPLATE` and `E2B_API_KEY` are set, Claude chat is routed to
Bird Box instead of running Claude Code on the host. OpenCode Go additionally
requires the pinned `opencode` CLI and `OPENCODE_API_KEY`; its option remains
visible but disabled when the host is not configured.

### Request flow

```mermaid
flowchart LR
    Browser["Birdy Web in the browser"] -->|"invite code + JSON"| Host["birdy host"]
    Host -->|"/api/command"| Local["host birdy + bird"]
    Host -->|"/api/chat SSE"| Box["fresh E2B Bird Box"]
    Box --> Claude["Claude Code"]
    Claude -->|"birdy --strategy random"| X["X / Twitter"]
    Host -->|"host-local /api/chat"| OpenCode["OpenCode Go / DeepSeek V4 Flash"]
    OpenCode -->|"restricted birdy argv tool"| X
    Host -->|"/ws"| TUI["PTY birdy tui"]
```

Claude models use Bird Box when it is configured. Codex and OpenCode model
selections remain host-local. Each Bird Box receives only the allowlisted runtime variables,
including the complete `BIRDY_ACCOUNTS` value, and streams its result through
the host. The host requests deletion after completion, failure, disconnect, or
timeout; the sandbox TTL is the cleanup backstop if deletion cannot reach E2B.

### HTTP API

The static app at `/` and `/healthz` are public. By default, workspace API operations
authenticate with `X-Invite-Code: <code>` or `Authorization: Bearer <code>`;
the harness endpoint instead requires its own per-install bearer token. `/ws`
upgrades first, then requires the invite code in its initial auth message. JSON
bodies are decoded strictly and unknown fields are rejected. General JSON API
failures use `{"ok":false,"error":"..."}`; the harness error contract also
includes a stable error code, message, and request ID.

| Endpoint | Request | Response |
| --- | --- | --- |
| `GET /healthz` | none | `200 ok` |
| `POST /api/command` | `{"command":"search","args":["agents"]}` | JSON with `ok`, `account`, `exit_code`, `stdout`, `stderr`, and `duration_ms` |
| `POST /api/multi-command` | `{"operations":[{"id":"one","command":"news"}]}` | Ordered per-operation results; maximum 16 operations |
| `GET /api/chat/models` | none beyond invite authentication | Deterministically ordered registered models with `available` and `supports_birdy_tools`; `Cache-Control: no-store` |
| `POST /api/scan` | `{"model":"sonnet"}` (model optional) | SSE with one `source` event per completed read, source-linked `card` events, an `error` on failure, and terminal `done` |
| `POST /api/chat` | `{"messages":[{"role":"user","content":"Scan for AI agent news"}],"model":"sonnet"}`, or the single-turn `{"prompt":"…"}` | Zero or more `snapshot`, `token`, `tool_use`, or `error` SSE events; terminal `done` |
| `POST /api/harness/chat` | Versioned, bounded locally normalized visible-post context (see [Harness API](docs/HARNESS_API.md)) | Scoped-token SSE with `snapshot`, `token`, or sanitized `error`; terminal `done` |
| `GET /ws` | WebSocket auth message, then terminal input/resize messages | PTY-backed TUI stream |

In Birdy Web, **Scan Timeline** fetches Home (up to 20 posts), two searches
(crypto/DeFi and AI, up to 10 posts each), and News (up to 10 items). Up to
three reads run at a time. Open a post while the scan is running, then follow
the source links on each summary card. **Refresh scan** keeps the previous
cards visible during the next scan. If a source fails, the scan identifies it
and uses the remaining evidence.

An invited scan uses the same invite bearer as chat. It sends
a single tool-free synthesis request when at least one linked item is available.
Each card's source URLs come from those fetched items. For custom installations
using the Codex CLI, the web client keeps its existing chat-based scan because
that backend does not expose tool-free synthesis.

Example read-only calls:

```bash
curl -sS https://your-birdy-host.example/api/command \
  -H 'Content-Type: application/json' \
  -H 'X-Invite-Code: replace-with-invite-code' \
  -d '{"command":"search","args":["e2b agents"]}'

curl -N https://your-birdy-host.example/api/chat \
  -H 'Content-Type: application/json' \
  -H 'X-Invite-Code: replace-with-invite-code' \
  -d '{"prompt":"Find the strongest AI-agent signals today","model":"sonnet"}'
```

`/api/chat` takes either `prompt` (one turn) or `messages`, the whole
conversation oldest first: `user` and `assistant` turns only, ending with the
user's, at most 48 messages and 192 KiB of content in all. Anything else is a
JSON `400` before SSE begins. Every turn, assistant turns included, is treated
as untrusted client text. To let the model's prompt cache reuse the previous
request, append each new turn and resend earlier turns exactly as first sent:
put changing context (such as scan results) in the turn that introduces it,
and when a long conversation must drop old turns, drop many at once rather
than one per request. Birdy Web does this. On the Chubby backend the turns are
sent as real messages after a fixed system prompt; CLI backends receive them
flattened into one prompt.

The client model IDs are server-owned and bounded: `sonnet` (default), `codex`,
and `deepseek-flash`. `deepseek-flash` maps to the exact pinned runtime route
`opencode-go/deepseek-v4-flash`; the full runtime ID is accepted only as a
compatibility alias. The legacy explicit aliases `opus`, `haiku`, `gpt-5.4`,
and `gpt-5.4-mini` remain accepted. Unknown IDs return JSON `400`; a registered
but unconfigured model returns JSON `503`, both before SSE begins. Birdy never
falls back to a different provider. Successful streams include the canonical
`X-Birdy-Model-ID` response header.

OpenCode Web chat runs in a fresh temporary HOME/XDG tree with sharing,
auto-update, plugins, MCP, and every built-in tool denied. Its generated custom
`bash` replacement is not a shell: it parses a bounded command, requires the
exact Birdy executable plus an allowlisted Birdy subcommand, then launches argv
directly. It has a 60-second per-tool deadline and bounded output. The
OpenCode key reaches only the OpenCode process; the Birdy child receives the X
account pool and read-only flag but not provider, invite, or harness secrets.
The Chrome harness keeps its separate fixed, no-tools backend policy.

Command traffic is limited to 60 operations per minute per IP; a batch is
charged once per operation. Chat is limited to 20 requests per minute per IP.
Both command endpoints return the same native output as the CLI, including
Birdy’s enriched tweet fields for `--json-full` and its own `query-ids` report.
The two command endpoints share eight execution slots. Supported commands run
in the host's Go process. For a command response with HTTP `200`, inspect
`exit_code` for success. For chat, HTTP `200` can still contain an SSE `error`
before `done`.
Write commands are **not idempotent**: never automatically retry `tweet`,
`reply`, `follow`, `unfollow`, `bookmark`, `unbookmark`, `block`, `unblock`, `mute`, or `unmute`. Set `BIRDY_READ_ONLY=1` for a
public research deployment.

The Chrome harness endpoint is a separate security boundary. It never accepts
the web invite code, cookies, raw HTML/DOM, client-selected models, commands,
account names, or arbitrary-origin page URLs. It is disabled unless
`BIRDY_HARNESS_TOKEN_HASHES` contains per-install SHA-256 token hashes. See the
[complete request, authentication, rate-limit, and MV3 contract](docs/HARNESS_API.md).

### Host command

Run birdy as a browser-accessible service:

```bash
birdy host --addr 0.0.0.0:8787
```

birdy will print the local URL:

```text
http://127.0.0.1:8787
```

By default the site opens at the invite screen. The **Birdy Timeline** button opens the public topic directory from either the invite screen or the workspace.

#### Opening the website to visitors

Set `BIRDY_WEB_PUBLIC=1` on the web host and restart it to enable guest access. Keep `BIRDY_HOST_INVITE_CODE` configured for the invited workspace. The public scan and chat require the configured Chubby backend (`BIRDY_WEB_CHAT_BACKEND=chubby` and its existing model credentials). Remove `BIRDY_WEB_PUBLIC` and restart to return to invite-only access.

From a fresh browser, **Scan public trends** reads the News, Trending, Sports and Entertainment Explore tabs. Visitors can discuss those results with tool-free chat. **Use invite** opens the workspace for personalized timelines, account commands and share management. The terminal requires its invite. The public and invited views keep separate browser histories.

The web host allows 120 dynamic requests per IP per minute, including up to 20 combined chat/scan starts and 60 command operations. Batched commands consume one slot per operation. At most two model streams run at once per IP and 16 per host. A per-IP limit returns HTTP 429 with `Retry-After`. The separately authenticated harness has its own quotas. Limits are local to the host process.

By default the socket peer identifies the client. Behind a reverse proxy, set `BIRDY_HOST_TRUSTED_PROXIES` to the exact proxy IPs or CIDRs. For a Cloudflare Tunnel behind a trusted proxy, also set `BIRDY_HOST_CLOUDFLARE_TUNNELS` to its tunnel hop. The host uses Cloudflare’s client IP header only when both hops match. Update these settings if the ingress addresses change.

#### Optional usage counts

Set `BIRDY_WEB_STATS_DATABASE_URL` to a PostgreSQL URL to record daily usage counts; unset, nothing is recorded and nothing changes. Unless the database is reached over a private network, add `sslmode=verify-full` (or at least `sslmode=require`) to the URL. Give `BIRDY_WEB_STATS_SALT` a secret of its own, never one another service also uses, so the hashes cannot be matched across services. Once a minute the host adds, per UTC day, the answered chat, scan, visitor chat, visitor scan and command requests by engine (`web_daily`), the distinct clients as an HMAC-SHA256 of the client address cut to 16 bytes, keyed per UTC month from `BIRDY_WEB_STATS_SALT` (HMAC-SHA256(salt, `birdy-client-hash:YYYY-MM`), so the key rotates monthly by itself), marked invited or visitor (`web_clients`; without the salt only counts are kept), and the number of enabled accounts with the rate limits recorded in this process (`web_pool`). No address, prompt, answer, account name or credential is stored. The tables must already exist (the host creates none), and its database role needs only `SELECT`, `INSERT` and `UPDATE` on them. A database failure is logged without the URL and that minute's counts are dropped; requests are never affected. Both variables are removed from the environment at start, so no child process sees them. The writer never deletes (its role needs no `DELETE`), so the 35-day retention of `web_clients` is the database owner's job: on the hosted site the owner's daily job deletes them, and a self-hosted instance with its own stats database must do the same, for example daily `DELETE FROM web_clients WHERE day < (now() AT TIME ZONE 'UTC')::date - 35`. Rate limits hit by child processes (the CLI tools a direct chat model runs) are not counted.

Notes:
- Set invite code with `--invite-code` or `BIRDY_HOST_INVITE_CODE`.
- For public deployments, set `BIRDY_READ_ONLY=1`.
- Set `BIRDY_HOST_ALLOWED_ORIGINS` when exposing the WebSocket TUI publicly.

### Share a birdy-web conversation

Authenticated birdy-web users can publish the active conversation as a read-only
snapshot from the **Share** button. A share is not live access: later messages,
the host invite code, account credentials, tool state, and internal conversation
IDs are never included.

The browser encrypts each allowlisted snapshot with a fresh AES-GCM key. The host
stores only ciphertext under `~/.config/birdy/shares/`; the decryption key stays
after `#` in the share URL, so it is not sent to the host or reverse proxy. Anyone
who receives the full link can view and copy the snapshot. Links expire after
seven days and the creator can revoke the most recent link from the Share dialog.
Each local conversation also gets a separate opaque 256-bit replacement token,
so creating a new snapshot atomically retires its older link without sending the
local conversation ID. Storage is capped at 200 active encrypted snapshots;
expired and corrupt entries are swept during creation. Revocation prevents new
opens, but a view already in flight may finish and saved copies cannot be erased.

## Deploy on Railway

This repo now includes a Railway-ready container setup:
- `Dockerfile`
- `scripts/entrypoint-railway.sh`
- `.env.railway.example`

### 1. Create service

Create a Railway service from this repo. Railway will detect and build the `Dockerfile`.

### 2. Use or build the Bird Box template

The maintained template is public. From another E2B team, use its full
namespaced production reference:

```bash
BIRDY_E2B_TEMPLATE=binggis-default-team/bird-box:production
```

Publishing exposes only the software image; callers still supply their own E2B,
model-provider, and X credentials at runtime.

The repository includes a source-controlled E2B template builder. It
cross-compiles birdy for Linux, starts from E2B's default base image, installs a
checksummed Node 22.23.1 runtime, and bakes in the pinned Claude Code and bird
CLIs. Go and Node.js must be available on the build host, and the builder
refuses a dirty worktree by default so the binary remains traceable to a commit.

```bash
npm ci --prefix e2b-runner
E2B_API_KEY=e2b_replace-with-api-key \
  npm --prefix e2b-runner run template:build
```

The builder creates a new immutable build, launches it for a smoke test, and
moves the `bird-box:production` tag only after `birdy`, `claude`, and `bird`
all work on `PATH` as E2B's non-root sandbox user. Set
`BIRDY_E2B_TEMPLATE_NAME` or `BIRDY_E2B_PROMOTION_TAG` to override those two
names.

`bird-box:production` is a movable release pointer. For strict rollback and
repeatability, set Railway's `BIRDY_E2B_TEMPLATE` to the immutable build target
printed by the builder (`bird-box:<build_id>`).

### 3. Add required variables

Set these in Railway Variables:

```bash
# Required: invite code users enter in the browser
BIRDY_HOST_INVITE_CODE=replace-with-long-random-secret

# Optional: enable only the scoped Chrome harness endpoint. Values are
# SHA-256 hashes of independently generated per-install bearer tokens.
# BIRDY_HARNESS_TOKEN_HASHES={"install-id":"64-lowercase-hex-characters"}
# Harness v2 receives bounded normalized visible-post text from the extension;
# it needs no X account pool and never fetches X content server-side.
# BIRDY_HARNESS_BACKEND=claude-code
# BIRDY_HARNESS_MODEL=sonnet
# Alternative exact route (no automatic fallback):
# BIRDY_HARNESS_BACKEND=opencode
# BIRDY_HARNESS_MODEL=opencode-go/deepseek-v4-flash
# Also enables the normal Birdy Web `deepseek-flash` option. Remove the key to
# back out that option; Claude Sonnet remains the default.
# OPENCODE_API_KEY=replace-with-opencode-go-key
# Set only when a trusted edge overwrites X-Forwarded-For.
# BIRDY_HARNESS_TRUST_PROXY=1

# Recommended for public deployments: disable write actions
BIRDY_READ_ONLY=1

# Optional: lock websocket origins to specific public domains
# BIRDY_HOST_ALLOWED_ORIGINS=https://your-domain.example,https://<railway-domain>

# Optional: hide/disable PTY TUI chat history. Birdy Web conversations remain
# in each browser's localStorage.
BIRDY_TUI_HIDE_HISTORY=1

# Required: X/Twitter accounts as JSON (single line)
BIRDY_ACCOUNTS=[{"name":"main","auth_token":"x_auth_token_here","ct0":"x_ct0_here"}]

# Required: bird-box remote Claude execution (powered by E2B)
E2B_API_KEY=e2b_replace-with-api-key
BIRDY_E2B_TEMPLATE=bird-box:production

# For Claude Code AI chat, configure one auth method
CLAUDE_CODE_OAUTH_TOKEN=replace-with-claude-code-oauth-token
# or
# ANTHROPIC_API_KEY=replace-with-anthropic-api-key
# or
# ANTHROPIC_AUTH_TOKEN=replace-with-anthropic-auth-token
```

For Birdy Web chat through Chubby, set `BIRDY_WEB_CHAT_BACKEND=chubby`,
`CHUBBY_BASE_URL` (required; there is no default) to the reachable Chubby v1 endpoint, and `CHUBBY_API_KEY` to
a dedicated server-side direct service key. Set `CHUBBY_MODEL` to a tool-capable
model allowed by the key, or use `auto`. On a private TLS relay, mount the
public CA certificate and point `CHUBBY_CA_FILE` to it. Configure the key as
a runtime secret. The web host calls Chubby directly, streams the response,
and executes public X reads locally. E2B and Claude OAuth are optional for
this backend. The Chrome harness retains its separate backend setting.

New web conversations use the default reported by `/api/chat/models`. With
an explicitly selected Claude Sonnet model on Chubby, saved Sonnet chats keep
their model ID. An authenticated `POST /api/chat` should produce streamed text
and a final `done` event. An `error` event indicates the chat failed even
when the HTTP request returned 200.

#### Managed briefings (optional, off by default)

The briefing (`/api/scan`) can instead run as a Chubby managed agent: Chubby's
worker calls two read-only tool endpoints on the web host, and the agent writes
the cards. Birdy relays each source as its tool step completes and accepts only
cards that cite posts this run's own tool steps returned.

- `BIRDY_SCAN_MANAGED`: unset (off), `trial` (tool endpoints live; only an
  invited request with `X-Birdy-Scan-Engine: managed` uses the agent), or `on`
  (every briefing). Off, the tool endpoints answer 404.
- `BIRDY_SCAN_TOOL_SECRET_PUBLIC`, `BIRDY_SCAN_TOOL_SECRET_INVITED`: random
  values of at least 32 characters, one per tool. Each endpoint answers 404
  while its secret is unset.
- `BIRDY_SCAN_AGENT_PUBLIC`, `BIRDY_SCAN_AGENT_INVITED`: the agent IDs.

`POST /api/scan-tools/public` takes `{"tab": ...}` (the four Explore tabs);
`POST /api/scan-tools/invited` takes `{"source": ...}` (`home`, `crypto`, `ai`,
`news`). Both require the `X-Birdy-Tool-Key` header and read each source at most
once a minute. Register each agent once, with the same environment as the web
host, using an exact `CHUBBY_MODEL`:

```bash
birdy scan-agent register --kind public --host https://your-birdy-host.example
birdy scan-agent register --kind invited --host https://your-birdy-host.example
```

It stores the tool secret in Chubby, registers the tool, creates the agent
(6 model steps, 4096 output tokens, 180 s, $5 per run by default) and prints
the IDs. A run's budget must cover the hold Chubby places for each model
step, sized to that step's request. At most three managed briefings
run at once; beyond that, or when a run cannot start, the briefing falls back
to the direct path. A briefing whose viewer disconnects, or that pauses for
attention, is cancelled.

#### Managed chat (trial, off by default)

An invited chat can instead be answered by a Chubby managed agent that calls
`birdy_command` on the web host, so the X account pool stays in Birdy. Birdy
keeps one managed session per conversation and sends each turn as one run, so
the conversation's earlier turns stay in Chubby's prompt cache.

- `BIRDY_CHAT_MANAGED`: unset (off), `trial` or `on`. Public visitors always
  keep the direct path.
  - `trial`: only an invited request with `X-Birdy-Chat-Engine: managed` uses
    the agent, and if it cannot, the chat gets an error saying why, never a
    direct answer.
  - `on`: managed is the default for invited chats (`X-Birdy-Chat-Engine:
    direct` opts out). It falls back to the direct path only when managed
    cannot start: the key, agent or tool secret is missing, another model is
    selected, the breaker is open, no slot is free, the conversation is still
    answering, or Chubby refuses the session or run before anything was
    sent. Once a run may exist or any text was sent, a failure is an error,
    never a second answer.
  - The response's `X-Birdy-Chat-Engine` header names the engine that
    answered, and `X-Birdy-Chat-Fallback` the reason when on mode fell back.
- `BIRDY_CHAT_TOOL_SECRET`: a random value of at least 32 characters, different
  from the briefing tools' secrets. Without it, or with the mode off,
  `POST /api/chat-tools/invited` answers 404.
- `BIRDY_CHAT_AGENT`: the agent ID.
- `BIRDY_CHAT_CHUBBY_API_KEY`: a Chubby service key of its own for managed
  chat (sessions, runs, events and `chat-agent register`), with the same
  `CHUBBY_BASE_URL` and `CHUBBY_CA_FILE`. Required: there is no fallback to
  `CHUBBY_API_KEY`, so a chat that exhausts its budget cannot pause the
  briefings, or the reverse.

The tool takes `{"command": ..., "args": [...]}` and applies the direct chat's
command allowlist and argument rules. It serves only tool steps of chat runs
the same web process is running, at most 8 reads per answer, with output under
60 KiB and the pool's cookies and the tool secret removed. Register once, with
the web host's environment and an exact `CHUBBY_MODEL`:

```bash
birdy chat-agent register --host https://your-birdy-host.example
```

Defaults: 8 model steps, 4096 output tokens, 300 s, low reasoning effort, $1
per answer (Chubby holds each step's estimated cost against it, about
$0.10–0.30 a step). The conversation map is
in memory: after a restart, an edited or regenerated turn, or a conversation
idle for 6 hours, the next turn starts a new session whose first input carries
the browser's history. A stop on the chat key's budget pauses managed chats for
a while; an answer that only reached its own budget fails alone.
`birdy chat-bench --url <host>` (with `BIRDY_BENCH_INVITE`) runs fixed prompts
through both engines and prints the timings, tool rounds and answers as JSON;
`--prompts 1,3,6` runs only the search-heavy ones.

Every invited chat logs `[chat-engine] engine=managed|direct mode=…
fallback=<reason>|- failed=<reason>|- detail="…"`, and once per UTC day the
process logs `[chat-daily] day=… managed=… direct=… fallbacks=…
fallback_reasons=breaker:1,no-slot:2 breaker_trips=… managed_failed=…
managed_cost_usd=… requested_direct=… public=…` (since its start or the last
summary; a restart starts it over, so the per-request lines are the record).
Each managed answer also logs `[chat-managed]` with its run, session
(new/resume), timings, tool rounds and cost.

The agent's system prompt is the direct chat's plus a search discipline
(several phrasings before concluding, then read the thread, within the read
cap). A prompt change takes effect as a new agent version: rerun register with
`--agent-id <BIRDY_CHAT_AGENT> --tool-id <tool>`, which creates and deploys
it. New conversations get it; running sessions keep the version they began on.

### 4. Add persistent volume

Mount a Railway volume at:

```text
/data
```

This preserves:
- `~/.config/birdy/accounts.json`
- `~/.config/birdy/state.json`
- `~/.config/birdy/chats/`
- `~/.config/birdy/shares/` (encrypted, expiring web conversation snapshots)

### Bird Box container contract

bird-box is birdy's isolated Claude execution feature, backed by E2B.
`BIRDY_E2B_TEMPLATE` must identify a custom E2B template with `birdy`, `claude`,
and the underlying `bird` CLI already on `PATH`. Use `bird-box:<build_id>` for
an immutable pin, or a movable version tag such as `bird-box:production`. The
web host does not install these binaries or Node.js inside a running container.

Each Claude chat request gets a fresh bird-box container. The host forwards only
Claude authentication plus `BIRDY_ACCOUNTS` and `BIRDY_READ_ONLY`; the E2B API
key and birdy invite code never enter the sandbox. Output streams through the
existing SSE endpoint. The host immediately requests sandbox deletion after
completion, failure, disconnect, or timeout; the default seven-minute sandbox
TTL is the cleanup backstop if that request cannot reach E2B. Since rotation
state is ephemeral, Claude inside bird-box uses `birdy --strategy random`
instead of restarting round-robin at the first account.

The command, sandbox, and E2B request timeouts can be overridden with
`BIRDY_E2B_COMMAND_TIMEOUT_MS`, `BIRDY_E2B_SANDBOX_TIMEOUT_MS`, and
`BIRDY_E2B_REQUEST_TIMEOUT_MS`. The sandbox timeout must cover command startup,
execution, and cleanup. The two E2B request handshakes, command timeout, and
cleanup timeout must also fit inside the remaining web request deadline, which
the Go host passes to the runner internally; invalid combinations fail before
creating a sandbox.

### 5. Deploy and open

After deploy, open your Railway public URL and enter your invite code:

```text
https://<your-service-domain>
```

### Railway notes

- Keep this service at `1` replica so account rotation and persisted rate-limit
  state remain coherent. Browser conversations remain client-side.
- The container uses Node 22 + the Claude Code CLI. Node is there because Claude
  Code is a Node application, not because birdy needs it.
- Rotate `BIRDY_HOST_INVITE_CODE` if it leaks.

## How it works

birdy sits in front of the `bird` CLI. When you run a bird command through birdy, it:

1. Picks an account from your stored credentials using a rotation strategy
2. Injects the `AUTH_TOKEN` and `CT0` environment variables
3. Forwards the command to `bird`
4. Tracks usage per account for smart rotation

## VPN routing (`--vpn`)

X's bot detection blocks by IP, so rotating auth tokens across several accounts
from one machine still trips Cloudflare after ~30 lookups. `--vpn` routes each
call through a SOCKS5 endpoint (NordVPN's service credentials work out of the
box), with per-invocation server selection so you can rotate exits as well as
accounts.

```bash
# One-time setup
birdy vpn set --user <NORDVPN_SERVICE_USERNAME> --pass <NORDVPN_SERVICE_PASSWORD>
birdy vpn pool add us9876.nordvpn.com               # add as many as you want
birdy vpn pool add jp14.nordvpn.com

# Per-invocation
birdy --vpn user-tweets @handle                     # random server from pool
birdy --vpn-server us9876.nordvpn.com whoami        # pin specific exit
birdy vpn test                                      # show the egress IP
birdy vpn status                                    # config (password masked)
```

How it works: birdy dials the SOCKS5 endpoint directly and hands the resulting
dialer to Go's HTTP transport, so every request for that invocation egresses
through the exit. `-v` prints which one it picked.

The `--bird` path is the exception. Node's `fetch` honours neither SOCKS5 nor
the proxy environment variables, so routing it needs a local HTTP CONNECT
bridge and a userspace `undici` (`birdy vpn install-deps`). None of that is
involved unless you explicitly combine `--bird` with `--vpn`.

NordVPN service credentials are different from your account login — find them in the NordVPN dashboard under **Services → NordVPN → Set up NordVPN manually**.

## Install

### Homebrew

```bash
brew trust guzus/tap                 # Homebrew refuses to load third-party taps until trusted
brew install guzus/tap/birdy
```

The tap-qualified name is the whole install: it taps `guzus/homebrew-tap` on the
way in, so there is no separate `brew tap` step. Upgrades are plain
`brew upgrade birdy` once the formula is installed.

Trusting is not optional. Homebrew 6 raises `Refusing to load formula
guzus/tap/birdy from untrusted tap guzus/tap` on install, and `brew trust`
resolves a tap you have not added yet, which is why it comes first.

The short `brew install birdy` is not offered: with no tap prefix Homebrew
resolves it against homebrew-core, where birdy is not published.

### Script



```bash
curl -fsSL https://raw.githubusercontent.com/guzus/birdy/main/install.sh | bash
```

Requires the [GitHub CLI](https://cli.github.com) (`gh`). To install a specific version, pass it as an argument: `... | bash -s v0.2.0`

### Alternatives

```bash
# From source (requires Go)
go install github.com/guzus/birdy@latest

# Build locally
git clone https://github.com/guzus/birdy.git && cd birdy && make build

# Maintainer verification
make verify
```

`go install` gives you the same single binary as any other route — birdy needs
nothing else to run.

A git clone additionally vendors bird under `third_party/@steipete/bird/`. That
copy is a build-time and verification input — `scripts/gen-features.mjs`
generates from it and `scripts/diff-engines.sh` compares against it — not
something birdy runs.

## Updating

```bash
birdy update            # download and install the latest release
birdy update --check    # report whether one exists, change nothing
```

`update` refuses to touch a binary a package manager owns. Installed through
Homebrew, it tells you to run `brew upgrade birdy` instead — overwriting the
Cellar copy would leave brew's manifest describing a file that is no longer
there, and its next upgrade would silently undo the update.

Downloads are checked against the release's published SHA-256 before anything
is installed, and the swap is atomic, so an interrupted update leaves the
existing binary in place.

## Prerequisites

- The installer places a single binary. Nothing else is unpacked and no Node
  runtime is required.
- [Claude Code](https://claude.ai/claude-code) (`claude` CLI) or [Codex CLI](https://github.com/openai/codex) (`codex` CLI) — required for the interactive TUI (`birdy tui`)

Optional:
- `BIRDY_TUI_CODEX_MODEL` — override the Codex model used by the `codex` TUI slot (default: `gpt-5.4-mini`)

To force a specific bird binary, set `BIRDY_BIRD_PATH=/path/to/bird`.

## Quick start

```bash
# Add accounts (you'll be prompted for auth_token and ct0)
birdy account add personal
birdy account add work
birdy account add alt

# Or pass credentials directly
birdy account add bot --auth-token "xxx" --ct0 "yyy"

# Restrict a specific account to read-only bird commands
birdy account update bot --read-only

# Now use bird commands through birdy - accounts rotate automatically
birdy read 1234567890
birdy search "golang"
birdy home
birdy mentions
birdy activity 1234567890 --types likes,reposts --json

# See which account was used with --verbose
birdy -v home

# Use a specific account
birdy --account personal whoami

# Check rotation status
birdy status

# List accounts
birdy account list
```

### Without accounts (`--no-cookie`)

`read` and `search` can go through Birdy's hosted public post API instead of
X: no account, no cookies, and no accounts file is read.

```bash
birdy read 20 --no-cookie --plain
birdy read https://x.com/jack/status/20 --no-cookie --json
birdy search "codex" --no-cookie -n 20
BIRDY_NO_COOKIE=1 birdy read 20          # --no-cookie=false overrides the env
```

- The API returns only a post's ID, text and author, so output shows those
  (and the post URL). Counts, dates and media are left out, not shown as
  zeros: `--json` carries `id`, `text` and `author`; `--json-full` adds `url`
  and `"source": "birdy-public"`.
- `search --no-cookie` searches Birdy's public post cache (posts the server
  has verified as public), not X search; `-n` goes up to 100.
- A 404 means the post is not in the public cache or X refused it (deleted,
  protected, or not visible without an account). A 429 shows the server's
  Retry-After (60 requests a minute per IP).
- Other commands refuse the flag. `--account`, `--bird` and `--vpn` do not
  apply, and filters such as `--min-likes` are refused.
- `--api-url URL` (or `BIRDY_PUBLIC_API_URL`) points at another Birdy
  instance: https, or http on localhost. The default is
  `https://birdy.guzus.xyz`.

## Scrape

`birdy scrape` collects tweets from profiles, lists, searches, and tweet URLs
in one command. It accepts mixed targets, structured search filters,
Latest+Top ranking, and JSON, flat, or CSV export. Results are deduplicated
before output.

```bash
# Profile, search, and tweet URLs in one run
birdy scrape https://x.com/nasa https://x.com/search?q=moon --max-items 50

# Bulk handles
birdy scrape --handle elonmusk --handle nasa -n 100

# Structured filters compile to X advanced-search syntax
birdy scrape --from nasa --since 2026-01-01 --min-likes 100 --filter media

# Combined Latest + Top search, spreadsheet output
birdy scrape --search "AI lang:en" --sort both --output csv

# Engagement modes
birdy scrape --mode replies https://x.com/nasa/status/2090197889947451524
birdy scrape --mode quotes --id 2090197889947451524
```

`--mode` accepts `auto` (default), `tweet`, `search`, `profile`,
`profile-replies`, `profile-media`, `profile-likes`, `list`, `replies`,
`quotes`, `thread`, `retweeters`, and `favoriters`. `--output` is `json`
(default), `flat` (nested JSON plus spreadsheet columns), or `csv`.

Bare words are search terms (`birdy scrape AI`). Use `--handle nasa` or
`@nasa` when the target is a profile.

## Multi-fetch

`birdy multi-fetch` runs a manifest of read operations concurrently across
the account pool and writes one file per op — the shape a scheduled
pipeline wants (one CLI call, N handles + searches + news):

```bash
birdy multi-fetch --manifest m.json --output-dir /tmp/bird --aggregate /tmp/bird.json
```

```json
{
  "operations": [
    {"id": "OpenAI",    "args": ["user-tweets", "@OpenAI", "-n", "20", "--json", "--plain"]},
    {"id": "search-ai", "args": ["search", "AI announcement", "-n", "50", "--json", "--plain"]},
    {"id": "news",      "args": ["news", "--ai-only", "-n", "40", "--json", "--plain"]}
  ],
  "concurrency": 8
}
```

Operations use the native Go engine in-process. An explicit `--bird` or an
option supported only by the legacy CLI selects the subprocess. Operation IDs
must be unique and contain no path separators. The ID `_report` is reserved.

**Rate limits.** Accounts are pre-assigned by the rotation strategy, and a
long manifest can exhaust one account's quota before its tail is reached. A
rate-limited op (HTTP 429) records the 429 against its account. A read
is retried once on a different account that is not inside its 15-minute 429
cooldown (`--retry-rate-limited N`, default 1; `--rate-limit-delay 2s` to
pause first). The 429 stamps are saved, so with `--strategy quota-aware` the
*next* run's first picks avoid accounts that are still cooling. A
`BIRDY_ACCOUNTS`-only store is ephemeral, so there the stamps only inform the
current run's retries.

**Report.** `<output-dir>/_report.json` (or `--report <path>`) is always
written, even when ops fail, so a consumer can tell a quiet handle from a
rate-limited one instead of reading `[]` for both:

```json
{
  "ops": [{"id": "OpenAI", "status": "ok", "ok": true, "account": "alt2", "engine": "native",
           "attempts": 2, "duration_ms": 812, "bytes": 18342}],
  "summary": {"total": 127, "ok": 113, "failed": 14, "rate_limited": 12, "not_found": 1,
              "timeout": 0, "error": 1, "retried": 2, "wall_ms": 16712, "concurrency": 8}
}
```

`status` is one of `ok | rate_limited | not_found | timeout | error`
(`timeout` needs `--op-timeout`). The closing log line breaks the same counts
out — `multi-fetch: 127 ops, 113 ok, 14 failed (12 rate_limited, 1 not_found,
1 error), 2 retried, 16712ms wall (concurrency=8)` — and keeps
`multi-fetch: N ops, N ok, N failed` as its prefix. On failure the per-op file
still gets `[]` unless `--empty-on-fail=false`, which also fails the command.

**Aggregate.** `--aggregate <file>` joins every successful op into one
document, bucketed by command: `user-tweets` → `accounts.<id>`, `search` →
`searches.<id>`, `news` → `news` (elements concatenated), anything else →
`other.<id>`. `meta` carries `generated_at` (RFC 3339 UTC), the report
summary as `ops`, `failed_ops` (`[{id, status}]`, including ok ops whose
output was not valid JSON), and `rate_limited_ops`. Map keys are sorted, so
the shape is stable.

## Following Overlap

Find accounts followed by at least N accounts from a seed set:

```bash
birdy following-overlap elonmusk sama --min 2
```

The default output is tab-separated:

```text
2	@example	Example Account	1000000 followers	elonmusk,sama
```

Use `--json` for scripts, `--max-pages N` for a bounded sample, and `--page-size N` to tune pagination. By default, birdy fetches all following pages for each seed account and rotates through configured birdy accounts just like normal forwarded bird commands.

## Daemon (`birdy daemon`)

`birdy daemon` keeps auth and rotation state warm in a long-lived HTTP
server so an agent loop that issues many follow-up queries skips process
start-up on every call. `POST /run` takes `{"args": [...]}` and returns the
command's exit code and output; `birdy daemon --help` has the full contract.

`GET /health` is the liveness and quota view a wrapper should poll:

```json
{"ok": true, "accounts": 4, "uptime_seconds": 918, "served": 37,
 "cache_hits": 12, "cache_size": 5,
 "accounts_cooling": 1, "accounts_ready": 3, "cooldown_seconds": 900,
 "degraded": false,
 "accounts_detail": [
   {"name": "main", "cooling": true, "cooldown_remaining_seconds": 412,
    "last_rate_limited_at": "2026-09-06T09:41:07Z"},
   {"name": "alt1", "cooling": false, "cooldown_remaining_seconds": 0,
    "last_rate_limited_at": ""}]}
```

`ok` is liveness only and stays `true` while the daemon answers. An account is
`cooling` for `cooldown_seconds` (the 15-minute `QuotaCooldown`) after its
last 429; `degraded` is `true` when no account is ready — every enabled
account is cooling, the same state `birdy budget` prints as `hot`. Disabled
accounts are listed with `"disabled": true` and count as neither ready nor
cooling. Names and timestamps only; credentials never appear.

## Account management

```bash
birdy account add <name>        # Add account (interactive or with --auth-token/--ct0)
birdy account add <name> --read-only
birdy account list              # List all accounts with access mode + usage stats
birdy account update <name>     # Update credentials for an account
birdy account update <name> --read-only
birdy account update <name> --read-write
birdy account remove <name>     # Remove an account
```

Use `--read-only` on add or update to keep a specific account available for reads while blocking mutating bird commands like `tweet`, `reply`, `follow`, `unfollow`, `bookmark`, `unbookmark`, `block`, `unblock`, `mute`, and `unmute`. Use `--read-write` to lift that restriction.

## Rotation strategies

Control how birdy picks the next account with `--strategy` / `-s`:

| Strategy | Description |
|---|---|
| `round-robin` (default) | Cycles through accounts in order |
| `least-recently-used` | Picks the account used longest ago |
| `least-used` | Picks the account with the fewest total uses |
| `random` | Picks a random account |

```bash
birdy -s least-used search "rust"
birdy -s random home
```

Every strategy passes over an account for six hours after X answers it with
"this account is temporarily locked": only logging in at x.com unlocks it, so
retrying sooner repeats the refusal. `birdy account update <name>` with fresh
cookies puts it back at once, and `-a <name>` still selects it. When X refuses
search for an account, birdy says so by name:

```
Error: X restricted search for account main (LatestTabSrpDenySuspendedUsers)
Error: X restricted search for account alt1 (locked: log in at x.com to unlock)
```

The first is X's restriction on that account's search alone; its other
commands, `trend` included, keep working.

## Native Go engine

birdy serves these commands itself, in Go, with no Node.js and no `bird` binary:

`read` `thread` `replies` `search` `home` `user-tweets` `bookmarks`
`list-timeline` `whoami` `about` `likes` `followers` `following`
`tweet` `reply` `follow` `unfollow` `bookmark` `unbookmark` `block` `unblock`
`blocked` `mute` `unmute` `muted`
`check` `mentions` `query-ids` `lists` `activity` `news` (also available as
`trending`) `trend`

`trend` opens one story from `news`. A story item's `id` is
`twitter://trending/<id>` (plain trends carry a `twitter://search/...` id
instead, which `trend` rejects); pass that id, the bare number, or the
`https://x.com/i/trending/<id>` URL and you get the posts on the story's page,
with the output modes and filters `search` has:

```bash
birdy news --json -n 5 | jq -r '.[].id'          # twitter://trending/2129860205487788303
birdy trend twitter://trending/2129860205487788303 -n 20 --json
```

It reads the story page (X's `AiTrendById` query), not search, so it works on
an account X has shut out of search. The page carries about 50 posts and
`trend` does not page past them.

The CLI, hosted command endpoints, daemon, and batch workflows use the same
native command selection. The release ships as a single Go binary.

`--bird` still runs the original engine when you install bird separately
(`npm install -g @steipete/bird`). It is how birdy's output is checked against
the engine it replaced — see [`docs/MIGRATION.md`](docs/MIGRATION.md).

`query-ids` is the one command that deliberately does not match bird's output:
bird's reports bird's cache, its path and its feature overrides, and birdy has
a separate resolver with a different cache and a different override mechanism
(`BIRDY_<OPERATION>_QUERY_ID`). Printing bird's shape would describe a file
birdy never reads. See [`COMPATIBILITY.md`](COMPATIBILITY.md).

Posting, replying, following, bookmarking, blocking and muting are served natively, and
they inherit the same guards as the bird path: `BIRDY_READ_ONLY=1` and per-account
`read_only` are enforced before the engine is chosen, so making a command
native is never a way around them. None of the write commands retry — a
timed-out post may have landed, and a duplicate is worse than a reported
failure. Media upload is not implemented, so a post carrying `--media` still
falls back to bird rather than silently dropping the attachment.

`bookmark`, `block`, `unblock`, `mute` and `unmute` have no bird counterpart. `bookmark` takes one
or more tweet ids or URLs, like `unbookmark`; the others take a
handle or numeric user id, like `follow`:

```bash
birdy bookmark https://x.com/user/status/1234567890123456789
birdy block @spammer
birdy unblock 1876543210987654321
birdy mute @noisy
```

`blocked` and `muted` list the users an account blocks or mutes. They are also
birdy-only, and take the paging flags `followers` does. Each account has its own
lists, so with several accounts enabled they require `--account` instead of
rotating. `multi-fetch` needs it too, and a daemon serves them only when started
as `birdy --account <name> daemon`. `--all` fetches 200 users a page unless `-n`
says otherwise:

```bash
birdy --account main blocked -n 50
birdy --account main muted --all --json
```

`whoami` resolves the account behind the current credentials, which is also what
lets `likes` match bird's signature — bird's `likes` takes no handle and reads
the authenticated account's likes.

Output is byte-identical to bird's for `--plain` and `--no-emoji`, because the
birdy skill and TUI read the human-readable form. `--json` matches key-for-key
and in key order, with the narrow exceptions listed in
[COMPATIBILITY.md](COMPATIBILITY.md#the-bird-passthrough-and-removing-it)
(U+2028/U+2029 escaping, rare `article` body shapes, `query-ids`). Verified by
diffing both engines against live X.

Force the bird path when you need it:

```bash
birdy --bird read <id>       # this invocation
BIRDY_USE_BIRD=1 birdy home  # everything in this shell
```

`birdy <command> --help` (or `birdy help <command>`) prints the flags the
native engine accepts for that command, birdy's global flags, and examples.
The list is derived from the same table the native parser uses, so a flag that
appears there is one the engine serves; a flag that does not is not. Help is
answered in-process and never forwarded — it works on a runner with no
accounts configured and no bird installed.

A command carrying a flag the native path does not implement (for example,
`search --all` or `tweet --media`) is never silently ignored. It is
routed to the bird CLI instead: with bird installed it runs there; without
bird the command fails with `bird CLI not found` rather than returning an
answer to a different question.

```bash
birdy search --help      # the flags the native engine takes for search
birdy -v search golang   # prints which engine served the command
```

### Richer JSON (`--json-full`) and post-fetch filters

`--json` is a byte-for-byte contract with bird and never changes. When you
need more than bird emitted, `--json-full` prints the exact `--json` object
with extra keys **appended after** the existing ones — a `--json` consumer that
ignores unknown keys reads it unchanged, and the shared key prefix keeps its
order. Nested `quotedTweet` / `repostedTweet` objects are enriched the same way.

| Key | Meaning |
|---|---|
| `url` | `https://x.com/<handle>/status/<id>` — stop rebuilding it downstream |
| `createdAtIso` | `createdAt` re-expressed as RFC 3339 UTC; omitted when the legacy date is missing or unparsable |
| `viewCount`, `quoteCount`, `bookmarkCount` | X's extra counters; always present, `0` when X omitted the value |
| `lang` | X's language tag; omitted when absent |
| `isRepost`, `isReply`, `isQuote` | relation flags |

It is accepted by `read`, `thread`, `replies`, `search`, `home`, `user-tweets`,
`bookmarks`, `list-timeline`, `likes` and `mentions`. `user-tweets` keeps its
`{tweets, nextCursor}` envelope above one page.

The list commands (everything above except `read`) also take engagement and
time filters. They apply **after** the fetch and before rendering, in text and
JSON modes alike, and never fetch more to make up the difference — `-n` still
bounds what is requested from X.

```bash
birdy search "golang" -n 50 --min-likes 100 --since 24h --json-full
birdy user-tweets naval --min-retweets 10 --since 2026-09-01
birdy home --min-views 10000 --since 2026-09-05T00:00:00Z
```

- `--min-likes`, `--min-retweets`, `--min-views <n>` — non-negative integers.
  A view count X did not report counts as `0`.
- `--since <value>` — a duration relative to now (`24h`, `90m`, `7d`, `2w`),
  an RFC 3339 timestamp, or `YYYY-MM-DD` (UTC midnight). A tweet whose
  `createdAt` is missing or unparsable is **dropped** when `--since` is set: a
  filter that quietly keeps what it cannot judge is not a filter.

A bad value (`--min-likes ten`, `--since yesterday`) fails the command rather
than running unfiltered.

The same view is available to Go callers as `tweet.FullTweet` via
`ReadFull`, `SearchFull` and `UserTimelineFull` (see below).

## Go library (`pkg/tweet`)

For a public post by ID or X status URL, set `NoCookie: true`. Birdy serves a fresh cached post or fetches it from X on a cache miss.

```go
reader, err := tweet.NewReader(tweet.ReaderOptions{NoCookie: true})
if err != nil {
    return err
}
post, err := reader.Read(ctx, "https://x.com/jack/status/20")
if err != nil {
    return err
}
fmt.Println(post.Text, post.Author.Username, post.URL())
```

Import `github.com/guzus/birdy/pkg/tweet`. This mode returns the public post ID, text, and author. Other `Tweet` fields retain their zero values. The SDK reads no account files or cookies. A missing public post returns HTTP 404 through `*tweet.PublicPostError`. For a 429, `tweet.IsRateLimited(err)` reports true and `PublicPostError.RetryAfter` gives the server's suggested wait. Pass `tweet.ReaderOptions{}` for the native account-backed reader. `ReaderOptions.PublicAPIURL` selects another instance, and
`tweet.SearchPublic(ctx, opts, query, limit)` searches the public post cache
(at most `tweet.MaxPublicSearch` posts).

Embed birdy in a Go service to read tweets without shelling out to the CLI or
running `birdy host`. Reads are implemented **natively in Go** against X's
GraphQL API, so this path needs no Node.js and no bird CLI.

```go
import "github.com/guzus/birdy/pkg/tweet"

client, err := tweet.NewMonitoringClient(tweet.MonitoringOptions{
    // Accounts come from BIRDY_ACCOUNTS + ~/.config/birdy/accounts.json by
    // default, or pass AccountsJSON to supply them from your own config.
    Strategy: "quota-aware", // the default
    // Restrict reads to this pool when other stored accounts are reserved for
    // posting. Unknown names fail at construction.
    AccountPool: []string{"reader-1", "reader-2"},
})

t, err := client.Read(ctx, "https://x.com/SpaceX/status/2084912076502282341")
for _, m := range t.Media {
    fmt.Println(m.Type, m.DownloadURL()) // videos resolve to the mp4, not the thumbnail
}

// ReadPost returns the strict monitoring shape for one exact post, including
// its structured reply, quote, and repost relations.
post, err := client.ReadPost(ctx, t.ID)
fmt.Println(post.InReplyToStatusID, post.QuotedTweet, post.RepostedTweet)

// Conversations come back flat; ancestry lives in InReplyToStatusID.
thread, err := client.Thread(ctx, t.ConversationID)
parents := tweet.AncestorChain(thread, t.ID) // root-first, target excluded

// Poll posts, quotes, and reposts without invoking bird/Node. Reposts carry an
// explicit relation rather than requiring an "RT @" text heuristic.
timeline, err := client.UserTimeline(ctx, "@thsottiaux", tweet.UserTimelineOptions{
    Limit: 100,
})
for _, post := range timeline.Tweets {
    fmt.Println(post.ID, post.RepostedTweet != nil)
}

// Replies are a separate profile Posts & Replies stream with an independent cursor.
replies, err := client.UserReplies(ctx, "@thsottiaux", tweet.UserTimelineOptions{
    Limit: 100,
})

profile, err := client.UserProfile(ctx, "@thsottiaux")
if profile.Followers != nil {
    fmt.Println(*profile.Followers)
}

// Save profile.ID once. Subsequent one-page polls need only UserTweets.
page, err := client.UserTimelineByID(ctx, profile.ID, tweet.UserTimelineOptions{
    MaxPages: 1,
})
fmt.Println(len(page.Tweets), page.NextCursor)

// A following-graph reconciliation is safe only when Complete is true.
following, err := client.Following(ctx, "1953337039510003712", tweet.FollowingOptions{
    PageSize: 100,
    MaxPages: 20,
})
if !following.Complete {
    log.Printf("skip reconciliation; resume cursor: %s", following.NextCursor)
}
```

Notes:

- **No Node required.** `internal/xapi` speaks X's GraphQL API directly, using
  the same auth a browser session does: X's public web bearer token plus your
  `auth_token` cookie and `ct0` CSRF token.
- A `Client` is safe for concurrent use and holds rotation state in memory, so
  it works on a read-only filesystem (Cloud Run, scratch containers). Account
  selection reserves in-flight calls atomically, so synchronized readers spread
  across the pool instead of all choosing the same stale usage snapshot.
- Passing `Options.AccountsJSON` builds an ephemeral store that never writes to
  disk. Useful when credentials come from your own secret manager.
- `MonitoringOptions.AccountPool` is an allowlist over the configured store.
  Selection and rotation never leave that pool; this keeps read automation away
  from accounts reserved for posting. It lives on the new monitoring
  constructor so the frozen `Options` layout remains source-compatible.
- The default strategy is `quota-aware`, which avoids accounts that recently
  returned a 429 or a rate-limit error inside an HTTP-200 GraphQL envelope.
  `tweet.IsRateLimited(err)` exposes that classification to callers.
- Cancelling the context aborts the in-flight request.
- `tweet.ExtractTweetID` parses status URLs and bare IDs, rejecting anything
  that is not a tweet reference.
- Timeline and following cursors are opaque X values. Forward them unchanged;
  do not parse them or infer chronology from them. The one exception is X's own
  end-of-list sentinel on a user list: a Bottom cursor whose leading component
  is `0` (`0|2087029644107709401`) means there is nothing after this page, the
  same thing v1.1 says with `next_cursor_str: "0"`. It is consumed, not
  forwarded — following it returns an empty page and another `0|` cursor with a
  changed suffix, indefinitely. `NextCursor` is empty at a real end of list.
- `Following` keeps one selected account for the entire page walk, preserves
  X's order, and de-duplicates overlapping user IDs. `Complete` is true only
  after a walk starting without a cursor reaches X's terminator. A `MaxPages`
  cap returns the collected users with `Complete=false` and `NextCursor`; an X
  or transport failure returns an error instead of a partial snapshot.
- Any following list of a few hundred accounts contains some X will not render:
  suspended, deactivated, or hidden from the reading account. They are still
  members, so they are returned with `Unavailable: true` and **only `ID` set** —
  no username, name, or counts. Diff snapshots by ID, treat these as still
  followed, and keep whatever identity you already stored for them rather than
  overwriting it with the blanks. Their id is recovered from X's timeline entry
  key; on the rare shape where even that is missing, the page errors rather
  than quietly shrinking the list into a false unfollow.
- Following-user descriptions and counts are pointers: `nil` means X omitted
  the value, while a pointer to zero or an empty string means it was reported.
- `UserTimeline` reads X's Posts tab; it does not promise replies. `UserReplies`
  reads the profile Posts & Replies timeline, filtering to the target author's
  replies and excluding other authors and reposts. Target-authored conversation
  ancestors remain available for ingestion. Use `UserRepliesWithContinuity`
  when backfilling: only its `ContinuityAnchorIDs` can establish chronological
  overlap or checkpoint selection. These are standalone unpinned posts
  and module items explicitly marked primary by X (`dispensable: false`).
  Unknown module metadata never proves continuity. Its limit bounds
  scanned entries, so an empty filtered page can still have a continuation
  cursor. Follow that cursor during backfills. Old Latest Search cursors are
  incompatible; discard them when upgrading and retain your deduplication IDs.
  The two streams have independent cursors and should be merged by tweet ID and
  `CreatedAt`.
- If you already store the numeric X user ID, use `UserTimelineByID` or
  `UserTimelineFullByID` to skip the handle lookup on each poll. Both check
  the outer author ID on every returned post, so a saved ID follows the same
  account through a rename. Pass the page's `NextCursor` in `Cursor` to resume.
  The handle methods continue to interpret all-digit handles as handles.
- Timeline results use `TimelineTweet`, which embeds the frozen `Tweet` type and
  adds `RepostedTweet` only on this new monitoring surface. Existing unkeyed
  `Tweet` literals therefore continue to compile unchanged.
- `ReadPost` returns that same monitoring shape for one exact tweet and fails
  closed when a present quote or repost relation is malformed. Legacy `Read`
  retains its existing return type and behavior.
- `UserTimeline` fails the whole read when one post on the page cannot be read.
  The usual cause is a subscriber-only post, which X serves only as a
  `TweetPreviewDisplay` teaser; if that post is pinned, every read of the
  profile fails. `UserTimelineSkippingUnreadable` (and
  `UserTimelineFullSkippingUnreadable`) opt in per call: such a post, or one
  that quotes or reposts it, is left out of `Tweets` and listed in `Skipped`
  with a reason (`preview-only`, `quotes-preview-only`,
  `reposts-preview-only`; `quotes-unavailable` or `reposts-unavailable` for a
  quote or repost of a post X will not show, such as a deleted one; or
  `unreadable` for any other shape birdy cannot read). `NextCursor` resumes
  after skipped posts too, so record them. Any other malformed quote or
  repost relation still fails the read.
  `UserTimelineByIDSkippingUnreadable` and `UserTimelineFullByIDSkippingUnreadable`
  apply the same policy when polling by ID.
- `ReadFull`, `SearchFull` and `UserTimelineFull` return `FullTweet` — the
  `--json-full` view: `Tweet`'s fields in `Tweet`'s order, then `URL`,
  `CreatedAtISO`, `ViewCount`, `QuoteCount`, `BookmarkCount`, `Lang`,
  `IsRepost`, `IsReply`, `IsQuote`. It is a new type, not fields on `Tweet`,
  because `Tweet` and `TimelineTweet` are frozen; `FullTweet.Tweet()` projects
  back to the frozen shape.
- `ReadProfiled` and `SearchProfiled` return `ProfiledTweet`, which embeds
  `Tweet` and adds `AuthorProfileImageURL` (`authorProfileImageUrl` in JSON).
  The photo comes from the same X response, including current `avatar` and
  legacy profile-image fields; there are no extra per-author requests.
  Missing photos stay empty/omitted. Quoted and reposted posts use the same
  profiled shape. Consumers should validate remote image URLs before rendering.
  Existing `Author`, `Tweet`, and CLI JSON contracts are unchanged.
- A timeline `Limit` is a target capped at 200, not a truncation boundary. The
  full terminal response page is returned, so the slice may exceed `Limit` but
  `NextCursor` never skips entries X over-delivered on that page.
- Missing or moved collection roots are errors. Only a recognized, present
  collection with zero entries is treated as an empty timeline/following list.
- `UserProfile` exposes the native handle lookup's identity and counts. Nil
  count pointers mean X omitted a value; a pointer to zero is a reported zero.

### Scope

`pkg/tweet` covers single tweets, conversations, bounded post and reply streams,
profiles, and complete-or-explicitly-incomplete following snapshots. This is
narrower than the CLI on purpose: only contracts needed by embedded readers are
exported, since every exported identifier is frozen by semver.

Widening it is incremental work — the engine already exists, what is missing is
the deliberate decision to commit to each signature. See
[`COMPATIBILITY.md`](COMPATIBILITY.md).

### Benchmarks

Reads used to run through the bird CLI, a Node program spawned per call. They now
run in-process in Go. Here is what that actually changed.

Both paths wait on X's API, which takes **~1.5s and varies between calls by more
than the two implementations differ from each other**. Benchmarking against the
live API measures network weather, not code. So the numbers below isolate the
work each client does that is *not* waiting on X: for Go, the full client path
(build query → HTTP → decode) against a local server; for bird, process spawn
plus module load, measured by running it with a missing argument so it exits
before opening a socket.

| | bird (Node subprocess) | `pkg/tweet` (Go, in-process) | |
| --- | --- | --- | --- |
| Per-call overhead, excluding network | 80.6 ms | **0.43 ms** | ~190× |
| Memory per in-flight read | 60 MB resident | **0.29 MB** allocated | ~200× |
| 32 concurrent reads | 374 ms, ~1.9 GB resident | one process, pooled connections | |
| Decode a 50-tweet conversation | — | 0.27 ms (180 MB/s) | |
| Runtime dependency | Node + `@steipete/bird` | **none** | |
| **End-to-end vs live X** | **~1.5 s** | **~1.5 s** | **parity** |

**Read the last row before quoting the first.** Per-request latency is
unchanged, because X dominates it. If you make one read and wait, this work
bought you nothing measurable.

What it does buy: no Node in the image, and headroom under concurrency. Node's
spawn cost amortizes across cores (129 ms/op at N=1 falls to 11.7 ms/op at
N=32), so throughput alone is survivable — the binding constraint is memory. At
32 in-flight reads the subprocess model wants ~1.9 GB resident, which exceeds a
default Cloud Run instance; the Go path serves the same load from one process
with a pooled connection.

The honest framing is that this is not *Go vs Node*. It is *in-process call vs
subprocess per request*. An in-process Node library would land in much the same
place. The language is incidental; the process boundary was the cost.

Reproduce, including hardware and versions:

```bash
./scripts/bench-go-vs-bird.sh          # hermetic; no rate-limit budget spent
./scripts/bench-go-vs-bird.sh --live   # adds the end-to-end row against real X
```

Measured on an Apple M5 Pro, go1.26.5, node v26.5.0. Go figures come from
`go test -bench` over `internal/xapi`, so `go test ./internal/xapi/ -bench=.`
reproduces them directly.

### Query IDs

X's GraphQL persisted-query hashes rotate. `internal/xapi` tries each known
`TweetDetail` id in turn and reports a clear error when all are rejected. If X
rotates faster than this repo updates, override without a release:

```bash
export BIRDY_TWEET_DETAIL_QUERY_ID=<current-hash>
```

`trend`'s `AiTrendById` id comes from X's newer Relay web client, which birdy's
bundle discovery does not read yet. If it rotates, set
`BIRDY_AI_TREND_BY_ID_QUERY_ID` until a release carries the new one.

## Getting auth tokens

You need two cookies from an active X/Twitter web session:

1. Open X/Twitter in your browser and log in
2. Open Developer Tools (F12) > Application > Cookies > `https://x.com`
3. Copy the values of `auth_token` and `ct0`

Repeat for each account you want to add.

## GitHub Actions / CI

In CI environments where there's no interactive terminal, set the `BIRDY_ACCOUNTS` env var with a JSON array of accounts:

```bash
export BIRDY_ACCOUNTS='[{"name":"bot1","auth_token":"xxx","ct0":"yyy","read_only":true},{"name":"bot2","auth_token":"aaa","ct0":"bbb"}]'
birdy -v read 1234567890
```

When `BIRDY_ACCOUNTS` is set and no accounts file exists on disk, birdy runs in ephemeral mode — accounts are loaded from the env var and nothing is written to disk.

If an accounts file also exists, env accounts are merged in (overriding any file account with the same name).

### GitHub Actions example

Store the JSON as a repository secret named `BIRDY_ACCOUNTS`, then use it in your workflow:

```yaml
- name: Read a tweet
  env:
    BIRDY_ACCOUNTS: ${{ secrets.BIRDY_ACCOUNTS }}
  run: birdy -v read 1234567890
```

See [`.github/workflows/example.yml`](.github/workflows/example.yml) for a full workflow.

## Config location

Accounts are stored in `~/.config/birdy/accounts.json` with `0600` permissions (owner-only read/write). Rotation state is tracked in `~/.config/birdy/state.json`.

## Compatibility

birdy follows semantic versioning. [`COMPATIBILITY.md`](COMPATIBILITY.md) states
exactly which surfaces that covers — `pkg/tweet`, command and flag names,
`--json` output, and the account store schema — and which it deliberately does
not, most importantly birdy's behavior against X's unversioned GraphQL API.

It also covers what the ongoing [port from bird to native Go](#native-go-engine)
does and does not promise: command names and output survive the port, so
dropping the Node.js dependency is not a breaking change.

## License

MIT
