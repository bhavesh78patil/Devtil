# 🧰 Devtil — Developer Utilities Workbench

Devtil is a local-first developer utilities app: all the small tools you reach
for every day (JSON formatting, Base64, an API client, Kubernetes log search,
scratch pads…) organised into **workspaces and tabs**, with **everything
autosaved** so you can close it and resume exactly where you left off.

It ships as a **single Go binary** with the web UI embedded — run it and it
opens in your browser. There is also a **native desktop app** (Electron, in
`desktop/`) that runs the same binary inside a real window: the UI *is* the
title bar (traffic lights inset on macOS, Mica on Windows 11), with a proper
application menu and shortcuts (`Cmd/Ctrl+T` new tab, `Cmd/Ctrl+W` close tab,
`Cmd/Ctrl+,` settings, `Cmd/Ctrl+B` sidebar, `Cmd/Ctrl+Shift+D` theme), an app
icon, remembered window geometry, and a frame that follows the UI's theme. It
picks a free port, so opening the app while `devtil` is already running in a
browser starts its own instance instead of quietly attaching to the other one.

Devtil is **local-first**: the backend binds to `127.0.0.1` only, sends **no
telemetry**, and keeps all your data on your machine. See
[SECURITY.md](SECURITY.md) for how credentials are handled.

## Download & build

**Prebuilt (recommended):** grab your platform's file from the
[latest release](../../releases/latest) — a standalone binary
(`devtil-darwin-arm64`, `devtil-darwin-amd64`, `devtil-windows-amd64.exe`,
`devtil-linux-amd64`) or the native `.dmg` / `.exe` installer. Verify against
`SHA256SUMS`.

### "Devtil is not optimized for your Mac" / "won't work with future versions of macOS"

Older releases shipped an Intel-only Mac app, which Apple Silicon Macs run
through Rosetta — and macOS 26 warns that such apps will stop working. The
desktop app is now a single **universal** build (native on Apple Silicon and
Intel) on a current Electron, so the warning goes away. If you saw it,
download the latest `Devtil-<version>-universal.dmg` and replace the app in
Applications; your workspaces and knowledge bundle are kept in the data
directory and are not touched.

### Opening on macOS (unsigned app)

Devtil isn't notarized by Apple (that needs a paid developer account), so on
first launch macOS may say **"Devtil.app is damaged and can't be opened"** or
**"cannot be opened because Apple cannot check it for malicious software"**.
The app is fine — this is just Gatekeeper blocking an un-notarized download.
Clear the quarantine flag once, then open normally:

```sh
# for the app:
xattr -dr com.apple.quarantine /Applications/Devtil.app
# or for the standalone binary:
xattr -d com.apple.quarantine ~/Downloads/devtil-darwin-arm64 && chmod +x ~/Downloads/devtil-darwin-arm64
```

(On Windows, SmartScreen may warn — choose **More info → Run anyway**.)

**Build it yourself for Windows & Mac** (needs Go 1.25):

```sh
make cross    # → dist/devtil-{darwin-arm64,darwin-amd64,windows-amd64.exe,linux-amd64}
```

**Cut a public release** — push a version tag and GitHub Actions builds and
attaches every binary + installer + checksums to a GitHub Release, using
`RELEASE_NOTES.md` as the body:

```sh
git tag v1.0.0 && git push origin v1.0.0
```

The workflow (`.github/workflows/release.yml`) can also be run manually from
the repo's **Actions** tab.

**Upload binaries to a release from your machine** — if you'd rather build
locally (or need to refresh assets on a release), use the helper script
(needs the authenticated [GitHub CLI](https://cli.github.com)):

```sh
make release TAG=v1.0.0          # build cross-platform binaries + upload to the v1.0.0 release
scripts/release.sh v1.0.0 --tag-push   # also create & push the tag (triggering CI) first
```

It runs `make cross`, writes `SHA256SUMS`, creates the release from
`RELEASE_NOTES.md` if it doesn't exist, and uploads (clobbering same-named
assets). The `.dmg`/`.exe` installers still come from CI, since they must be
built on macOS/Windows.

## Tools included

| Tool | What it does |
|---|---|
| **JSON Tools** | Pretty-format, minify, validate (with line/col errors), sort keys, escape ⇄ unescape JSON strings |
| **JSONPath** | Evaluate JSONPath expressions against a JSON document, live as you type. Supports `$`, `.key`, `['key']`, recursive descent `..key` / `..*`, wildcards, indexes incl. negative (`[-1]`), unions (`[0,2]`), slices with a step (`[1:3]`, `[::2]`), `.length`, and **filters** — `[?(@.isbn)]`, `[?(@.price < 10)]`, `==` `!=` `<` `<=` `>` `>=`, regex `=~ /re/i`, and `&&` / `||` with parentheses. Output as **matched values**, their **normalised paths**, or both; ships with a sample document and one-click examples. Pure-browser, no `eval()` and no dependencies |
| **XML ⇄ JSON** | Convert XML to JSON and back — attributes (`@attr`), text nodes (`#text`), nested elements and repeated tags (arrays) preserved; round-trips cleanly. Pure-browser, no dependencies |
| **Base64** | Encode/decode, unicode-safe, URL-safe variant, live conversion |
| **URL Tools** | Encode/decode components or full URIs, plus a URL/query-param breakdown table |
| **JWT Decoder** | Decode header & payload, human-readable `exp`/`iat`/`nbf`, expiry check |
| **API Client** | Postman-like: **multiple collections**, each with its own name, base URL, global headers and auth, shown as a **searchable request tree** in the side panel — type to filter across every collection by request name, path or method. Click a collection to open its own **collection tab** (rename, base URL, global headers, auth, Swagger import, export); click a request to open it in a **request tab**. Saved requests are complete requests — method, path, headers, body and auth — so opening one, editing it and pressing **Save** updates it in place, while **Save as…** files a copy anywhere (a small dialog picks the collection, or creates a new one). **Rename** collections and requests inline from the tree (✎), delete with confirmation. **Paste a curl command** and it becomes a saved request — headers, body, method and URL, with `-u` landing in the auth block rather than being baked into a header; anything that cannot be carried over (`-F` multipart, `-d @file`, `-o`) is named rather than silently dropped. **Swagger/OpenAPI import** targets the collection you're in and offers to name it from the document title, picking up the base URL and skipping endpoints already present. **Auth** is built in — **Basic** (RFC 7617, UTF-8 safe), **Bearer** or an **API key** as header or query param — set per request or once on the collection and inherited by every request under its base URL; each editor shows the exact header it will send. Requests are proxied through the Go backend so CORS never gets in the way, with an opt-in "skip TLS verification" for dev servers. Collections **export to JSON and import back as a new collection** — credentials are left out by default (tick a box to include them). **⤓ Download** saves the response body exactly as it arrived, with a filename from the URL and an extension the server's own content type justifies — so an API that answers in CSV, XML or PDF gives you a file, not a wall of text. A **Timing** tab breaks the call into DNS, TCP connect, TLS handshake, send, waiting (TTFB) and download, measured with `httptrace` on the Go side, so "why was that slow?" has an actual answer. Plus **History** of everything sent, click to reopen. |
| **Kube Console** | **Saved clusters** — name a connection (SSH host, port, password, context, namespace) and pick it from a dropdown instead of retyping it; agents reach the same clusters by name over MCP. Connect **over SSH with a username/password** (built-in SSH client — no keys or ssh binary needed) or use the machine's own kubeconfig, then pick a context and namespace. **Find services** lists the namespace's services with their type, ports and pod selector — click one and Devtil resolves the pods it actually fronts (people describe problems in services; logs live in pods). Or find pods directly by name/label. Then **click any container to open a terminal panel** — a MobaXterm-like grid where each panel can **tail logs live** (follow), **run any command** in that container (`kubectl exec`), **search a whole folder** (`grep -rIn` / `ls`), and be **minimized, maximized or closed** independently. Panels, their output and commands autosave and persist |
| **SSH / PuTTY** | **Fully interactive SSH terminals** — real PTYs streamed over a WebSocket into embedded [xterm.js](https://xtermjs.org/), so `vim`, `top`, `htop`, tab-completion and colours all work. **Saved hosts** are remembered — pick one from the dropdown to prefill the form (or "New host"), with a Forget option. Open **multiple sessions** (password auth) as panels in one tab; type once in the **broadcast bar** to send the same input to every session with 📡 enabled (MobaXterm-style multi-exec). **Copy** (⧉ button, `Ctrl+Shift+C`, or auto-copy on select) and **paste** (📋, `Ctrl+Shift+V`) work while plain `Ctrl+C` stays as SIGINT. Each panel minimizes, maximizes, reconnects (⟳) and closes independently; sessions survive tab switches and reconnect on reload |
| **SFTP / Files** | WinSCP-style remote file browser over SFTP (password auth): list directories, navigate in/out (folders first), and **download files to your machine** with one click. Paths and the current listing persist |
| **Kafka** | Connect to **multiple clusters** (plain, SASL/PLAIN, TLS) with a **configurable timeout (ms, default 1000)** per cluster: the console splits into **Consume** and **Produce** modes so each gets the full pane (the topic is shared between them). **List topics** populates a **topic dropdown** (type-or-pick), read messages from **latest, the beginning, or a time range** (start + optional end), **search by key and/or value** with a small query language — a bare word is still a substring, but `status:held` matches a field *inside* a JSON payload, `customer.city:Pune` follows a dotted path, `city:Pune` finds that key at any depth, `amount:>100` compares numerically, `key:` and `header.traceId:` reach the record itself, and terms combine with **AND / OR / NOT and brackets** (`status:held AND amount:>100`). Operators are upper-case, so `payment not found` is three words rather than a NOT; a JSON fragment pasted from a payload (`"status":"held"`) works as `status:held`; and a `name:value` whose name is not a field — a key like `order:120`, a URL, a non-JSON payload — is searched as plain text. 64-bit ids match exactly. A malformed query is reported instantly instead of timing out at the broker. A search **scans up to 50k messages by default** (10k–500k, from the **Scan** picker) independent of how many results you show, and says plainly when older history was left unsearched, and produce messages. Results **stream in as they are read** — messages appear while partitions are still being scanned, with a spinner, a running match count and a live elapsed timer, and the final line reports matched/scanned and the total time. Consumed messages are shown **newest-first** with each value **JSON pretty-printed**, collapsible, and openable **full-screen** (⤢ Maximize) with **Value / Headers tabs**. Produce has **Message / Headers tabs** and a **full-height value editor** that **pretty-prints JSON the moment you paste it** (with `{ } Format` / `Minify` buttons, copy, and a live readout of the payload size and whether it parses — so a broken payload reports itself before the broker does); it waits for a leader acknowledgement, and checks the topic exists first so a wrong name reports itself instead of timing out. Pure-Go client, no local Kafka tooling needed |
| **Elastic / OpenSearch** | Per-cluster connections with basic auth: one-click cluster health / indices / nodes, plus a free-form REST console for `_search` and any other endpoint, with pretty-printed responses. A **visual query builder** lists the cluster's indices, loads the selected index's mapping, and lets you add **per-field conditions** whose clause is chosen automatically from the field's schema type — `term`/`terms`/`prefix`/`wildcard` for keyword, `match`/`match_phrase` for text, `range` (`>`, `≥`, between) for numbers and dates, `true`/`false` for boolean, `exists` for anything — combine **multiple fields** with ALL (bool.must) or ANY (bool.should), and **nested** fields are auto-wrapped in a `nested` query on their path. The `_search` body is generated live as you edit, with a `_source` projection picker for the returned columns. A **find-in-result** bar searches whichever view is on screen — match count, next/previous, match-case and regex toggles, and an option to hide non-matching rows — so a value in a 30-hit response is one keystroke away. Hits render as a **table** (with a Raw JSON toggle), and the toolbar has **CSV / Excel export** plus **Copy response** — which copies the full pretty-printed JSON for any endpoint, not just searches. The index picker, query builder and body **fold away behind a ▸ Request toggle**, leaving just the method/path/Send line — and they fold themselves the first time a response comes back, so the result gets the pane instead of the request. After that the toggle is yours, remembered per console |
| **Cassandra** | CQL console against multiple connections (contact points, keyspace, auth) with a results grid, row limits, and Ctrl+Enter to run. The **query helper** lists tables from `system_schema`, shows the chosen table's **columns as checkboxes**, and generates the `SELECT … LIMIT …` for you |
| **Relational Databases** | SQL console for **Oracle, MySQL/MariaDB and PostgreSQL** — pure-Go drivers, **no DB client install required**. Pick the engine per connection; connect with separate host/port/database fields **or paste a single URL** (`jdbc:oracle:thin:@host:1521/service`, `mysql://user:pass@host:3306/db`, `postgres://user:pass@host:5432/db`, `jdbc:` variants, or a native driver DSN). A **schema** field (Oracle owner / PostgreSQL schema / MySQL database) sets *where* to query — it drives the query helper and is applied to the session (`search_path` / `CURRENT_SCHEMA`). Each tab shows its **target engine + schema**. Results grid, DML support (rows-affected), and a schema-aware **query helper**: list tables, choose columns, and the `SELECT …` (`LIMIT` / `FETCH FIRST n ROWS ONLY`) is generated |
| **App Logs** | Devtil's own diagnostic log, viewable in-app: every kubectl/ssh command it ran (secrets redacted) with duration, stdout size and stderr, every proxied HTTP call, DB/Kafka connections, and UI errors — with tail size, substring filter, auto-refresh and copy. The file lives at `<data dir>/devtil.log` (5 MB rotation) |
| **Notepad** | Autosaving scratch pads with char/word/line counts — **multiple pads as inner tabs** per notepad, auto-named from their first line, deleted only when you close them (with confirmation if non-empty). **Find / find all / replace / replace all** with a match-case toggle and wrap-around search, plus **word wrap** and monospace toggles and line operations (UPPER, lower, sort, dedupe, trim trailing space, drop blank lines) that apply to the selection or the whole pad. Keyboard: `Ctrl/Cmd+F` find, `Ctrl/Cmd+H` replace, `Enter`/`F3` next, `Shift+Enter`/`Shift+F3` previous, `Esc` close, and `Tab` indents instead of leaving the editor. **Paste minified JSON, XML or a JWT into an empty pad and it is laid out for you** (a JWT into its header, payload and signature); prose is left alone, and a paste into the middle of text you're editing is never rewritten — a **{ } Format** button does the same on demand |
| **Generators** | UUID v4 (bulk), random strings/tokens, SHA-1/256/384/512 hashes |
| **Timestamps** | Auto-detects epoch seconds/millis/date strings; converts to ISO, local, relative |
| **Regex Tester** | Live match highlighting, capture groups, match list |
| **Text Diff** | Line-by-line LCS diff with added/removed counts |
| **Code Graph** | Map a **whole workspace per git branch**: its modules, what each file defines, and what depends on what, across a monorepo or a folder of separate repositories. **Map** (modules → folders → files, copy as Mermaid), **Modules**, **Search** and **Branch review**. Switching branches needs no checkout, uncommitted work is included, and a refresh reads only files that changed. This is the same graph agents plan from over MCP — see [Code graph](#code-graph) |
| **Knowledge Graph** | Browse and edit an **Open Knowledge Format** bundle — markdown concepts with YAML frontmatter, linked into a graph. Concepts are grouped by type in a searchable, filterable list; the **graph view** is interactive — **scroll to zoom, drag the background to pan, drag a node to pin it** where you want it (pins persist), **hover a node to isolate its neighbourhood** while everything else fades, and node size tracks how many links a concept has so the hubs of a domain stand out. A **type legend** doubles as a filter, and links pointing at concepts that don't exist yet show as dashed red placeholders. Open any concept to edit its type, title, description, tags, status and markdown body, and to see what it **links to and is linked from**. **Export the whole bundle as a zip** to share or commit, and **import** someone else's — merged into yours, optionally under a folder, never overwriting your own work unless you ask. This is the same bundle `devtil mcp` gives AI agents.  The concept list is the **folder tree the bundle actually forms** (`/services`, `/tables`, `/runbooks`) with collapsible folders, per-folder counts and a type label on every concept — or grouped by type with one click, remembered either way; **search** filters the tree and opens every folder holding a match. |

## MCP — give the toolbox to an AI agent

Devtil speaks the [Model Context Protocol](https://modelcontextprotocol.io),
so any agent host can use every tool above while you work.

**It is on by default.** While Devtil is running, the MCP server is served
from the app itself over the **Streamable HTTP** transport — nothing extra to
start, no second process:

```json
{
  "mcpServers": {
    "devtil": { "type": "http", "url": "http://127.0.0.1:8347/mcp" }
  }
}
```

**Settings → MCP server** (the ⚙ button in the sidebar) shows the exact URL
for your port with a copy button, and is where you turn the server off or
narrow what it exposes. For a host that only speaks stdio, run `devtil mcp`
instead.

**42 tools — every tab in the app**, in four groups:

- **Offline utilities** — `json_format`, `jsonpath_query`, `xml_to_json`,
  `json_to_xml`, `base64`, `url_encode`, `jwt_decode`, `hash_text`,
  `uuid_generate`, `timestamp_convert`, `regex_test`, `text_diff`. No network,
  no credentials, no side effects.
- **Infrastructure** — `http_request`, `kafka_topics`, `kafka_consume`,
  `kafka_produce`, `db_query` (Oracle/MySQL/PostgreSQL), `cassandra_query`,
  `elastic_request`, `kube_contexts`, `kube_namespaces`, `kube_services`,
  `kube_pods`, `kube_logs`, `kube_exec`, `ssh_exec`, `sftp_list`, `sftp_read`.
- **Your workspace** — `api_collections` and `api_request` send the requests
  you already saved in the API Client, with the collection's base URL, global
  headers and auth applied exactly as the UI applies them (so the agent never
  handles the credentials); `notepad_list` and `notepad_read` let an agent
  read the notes you made; `devtil_logs` is Devtil's own diagnostic log, so an
  agent whose call failed can look up *why* instead of asking you.
- **Knowledge** — `okf_search`, `okf_read`, `okf_write`, `okf_delete`,
  `okf_graph`, `okf_neighbors`, `okf_log`, `okf_validate`.

The notepad tools are deliberately **read-only**: the UI autosaves your whole
workspace every few hundred milliseconds, so a write from an agent would be
lost to your next keystroke. Durable agent notes belong in the knowledge
bundle, which is file-backed and has no such conflict.

**Connections without handing over credentials.** Infrastructure tools accept
either inline connection fields or a `connection` name that resolves against
the connections you already saved in the Devtil UI. The agent names the
cluster; devtil reads the credentials from your local state file and never
returns them. `devtil_connections` lists what's available.

**Devtil never guesses which cluster you meant.** You typically have dev,
staging and prod side by side — different systems, not copies. So when an
agent doesn't say which one it wants:

- it gets the **default** you picked for that tool, if you set one;
- or the single connection, if there's only one;
- otherwise the call is **refused**, with the candidates listed and an
  instruction to ask you. The agent comes back to you rather than picking.

A connection you label **production** is never selected automatically, even
when it's the only one — an agent has to name it explicitly, which means a
human decided. Environments and the default are set per connection in
Settings, and **every result says which connection it used and how it was
chosen**, so you can see what the agent actually touched.

Tools that only observe are annotated `readOnlyHint`, so a host can
auto-approve them while still prompting for `kafka_produce`, `db_query`,
`kube_exec` and `ssh_exec`. A tool that fails reports the message in its
result rather than as a protocol error, so the model can read it and adjust.

### Controlling what agents can reach

Settings → MCP server gives you three levels of control, and every change
takes effect on the agent's next call — nothing to restart:

- **The master switch.** Off means the endpoint refuses every request.
- **Tool groups.** Untick *SSH & SFTP* and those tools vanish from
  `tools/list`; expand a group to switch off a single tool (letting an agent
  read Kafka but never produce is a one-click change). Anything hidden is
  also **refused if an agent asks for it anyway** from a cached list.
- **Connections.** Share every saved connection, or pick them individually.
  A connection you don't share is *invisible* — an agent can't even learn it
  exists, let alone use it. Label each one `development` / `staging` /
  `production`, and mark one per tool as the default an agent gets when it
  doesn't name a system.

### Kubernetes guardrails

Agents get `kube_exec` and `kube_logs`, so Devtil keeps them from reading
secrets out of a pod or changing what runs in it. This applies to agents over
MCP only; your own Kube Console is not restricted.

- **Read-only commands (default).** `kube_exec` accepts a pipeline of
  read-only programs only: `ls cat head tail grep find sort uniq cut tr wc
  stat file du df ps free uptime date id whoami hostname uname nproc netstat
  ss getent echo zcat zgrep`. Shells, `env`/`printenv`, `kill`/`pkill`, `rm`,
  `curl`, `awk`/`sed`/`jq` and anything else are refused, as are the
  dangerous options of allowed programs (`find -exec/-delete`, `sort -o`,
  `ps e`, `tail -f`, `date -s`, recursive searches from `/`, and so on).
- **The command is never interpreted.** Devtil parses it and re-quotes every
  word before it reaches `sh -c`, so `$VARS`, `$(…)`, backticks, globs,
  redirection, `;`/`&&` and quote tricks like `e''nv` can't hide anything.
- **Secret paths are off limits:** `/proc/*/environ`, `cmdline` and memory
  (only harmless `/proc` entries such as `meminfo` and `<pid>/status` are
  readable), `/var/run/secrets` and `/run/secrets`, `/etc/shadow`, `/root`,
  `.ssh`, `.aws`, `.kube`, `.env`, `*.pem`/`*.key` and similar. Devtil also
  reads the pod's spec and refuses every path where *that pod* mounts a
  Secret, a projected service-account token or a CSI secret store; if it
  can't read the spec, it refuses the command. `kube_logs` with
  `source=file` follows the same path rules.

Settings → Guardrails can switch `kube_exec` to *unrestricted*. A connection
labelled `production` stays read-only regardless.

### Keeping secrets out of answers

What a tool returns goes to the AI provider, so every answer and error passes
one filter on its way out, whichever tool it came from:

- **Credentials saved in Devtil never leave**, also not encoded, echoed by a
  server or inside an error. This cannot be switched off. Only very plain
  passwords (`postgres`) are let through, since they are ordinary words too.
- **What looks like a credential is masked**: by field, column, header or
  variable name (`password`, `apiKey`, `Set-Cookie`, `DB_PASSWORD=…`) and by
  shape (JWTs, private keys, AWS/GitHub/Slack/OpenAI-style keys,
  `scheme://user:pass@`). Settings → Guardrails can switch this part off.
- **Saved credentials go only where you saved them for.** An agent cannot name
  a saved connection and give another host, turn off its TLS, or have a
  redirect carry its headers elsewhere.
- **`ssh_exec` takes the same read-only commands** as `kube_exec`, plus
  `journalctl` and `systemctl status`, and `sftp_read` the same path rules,
  until you lift it in Settings → Guardrails.
- **Devtil's own API and cloud metadata addresses** are out of reach for the
  HTTP tools.

### Making agents actually use it

Connecting Devtil gives an agent the **ability** to use the knowledge bundle,
not the **habit**. See [AGENT_RULES.md](AGENT_RULES.md) for a drop-in block to
paste into `CLAUDE.md`, `AGENTS.md`, `.cursor/rules` or your host's equivalent
— it tells the agent to search the bundle before investigating and to write
down what it learns. The same text is in Settings with a copy button.

```
devtil mcp [-data <dir>] [-okf <dir>] [-agent <id>]   # stdio transport
  -data   data directory, used to resolve saved connections
          (default: <user config dir>/devtil)
  -okf    knowledge bundle directory (default: <data dir>/knowledge)
  -agent  serve one agent from the Agents space instead of the whole toolbox
```

### A fixed port

Coding tools store the endpoint URL, so Devtil keeps the same port across
restarts: **8347** unless you change it in Settings → Port (saved in
`<data dir>/server.json`). If that port is already taken — say a second copy
is running — Devtil uses the next free one after it and says so in the log,
rather than a random port. `-port N` on the command line still forces a port.

## Agents

The **Agents** space (switch at the top of the sidebar) is where you define
reusable specialists — a code reviewer, an on-call investigator, a Kafka
debugger — and hand them to any coding tool that speaks MCP:

- **Profile** — name, description, glyph and colour, and the agent's
  instructions in markdown. Start blank or from a template.
- **Capabilities** — which tool groups or single tools it may use, which
  saved connections it may reach, whether it has a memory, and whether it can
  read or also write the shared knowledge bundle. An agent can only *narrow*
  what Settings → MCP allows, never widen it.
- **Memory** — what the agent has learned, searchable, editable and
  forgettable.
- **Connect** — copy-paste setup for Claude Code (including a
  `.claude/agents/<id>.md` subagent), Cursor, VS Code, Windsurf and Codex.

Each agent is served at its own endpoint, `http://127.0.0.1:8347/mcp/agents/<id>`
(or `devtil mcp --agent <id>` on stdio). A tool connected there sees only that
agent's tools, receives its instructions and most recent memories on connect,
and gets `agent_load`, `memory_search`, `memory_read`, `memory_write` and
`memory_forget`. On the main `/mcp` endpoint every agent is also offered as an
MCP **prompt**, so it shows up in Claude Code's `/` menu and the prompt pickers
of other clients, and `agent_list` / `agent_load` take an `agent` argument.

### The code review team

Nine agents that work as they are. Add all of them with one click in the Agents
space; an agent you already have by the same name is left alone.

| Agent | Looks for |
|---|---|
| **Code reviewer** | Bugs, edge cases and callers the change breaks. Start with this one |
| **Requirements reviewer** | Requirements of the ticket that are missing, and features that got lost |
| **Standards reviewer** | Breaks with the project's own written rules and habits |
| **Security reviewer** | Missing access checks, injection, leaked secrets and data |
| **Architecture reviewer** | Wrong-way dependencies, broken contracts, duplication |
| **Test reviewer** | Changed behaviour that no test would catch |
| **Performance & reliability reviewer** | Work that grows with data, missing timeouts and limits, failure half way |
| **Review fixer** | Works through the open comments: fixes, tests, resolves |
| **Bug fixer** | The real cause of a bug, a test that shows it, then the smallest fix |

To use them:

1. Add your project as a workspace in the **Code Graph** tool.
2. Connect your coding tool to Devtil's main `/mcp` endpoint, pick a reviewer
   from its prompt menu (`/` in Claude Code), or **review_team** to run them all.
3. Read the comments under **Code Graph → Branch review**. Resolve them, dismiss
   them with a reason, copy them as Markdown, or run the Review fixer.

The reviewers run in your coding tool, which reads the code itself. The code
graph tells them where to look: what changed, who calls it, which tests reach it.

Comments belong to a branch and are pinned to a line, which they follow as the
file changes. A comment on a file or line that does not exist is rejected, one
you dismissed is not raised again, and text shaped like a known credential is
masked. They stay in Devtil: nothing is written to the repository or posted to a
pull request. Agents use `code_comment_add`, `code_comments` and
`code_comment_resolve`; only you can dismiss. Turn the group off under
Settings → MCP → **Review comments**.

**Creating agents from a coding tool.** Tick *Agent management* in
Settings → MCP (it ships off) and the main `/mcp` endpoint gains
`agent_save` — create an agent, or change only the fields you pass — and
`agent_delete`. They refuse unknown or ungrantable tools and groups, and they
are never available on an agent's own endpoint, so an agent cannot widen its
own toolset or spawn others. The generic `okf_write` / `okf_delete` tools
refuse anything under `/agents/` for the same reason; memories go through
`memory_write`.

**Agents and memories are OKF.** An agent is the concept
`/agents/<id>/agent.md` (`type: Agent`, instructions in the body, settings in
frontmatter) and each memory is `/agents/<id>/memory/<title>.md` linking back
to it. They appear in the Knowledge Graph, validate like any other concept and
travel with a bundle export — so a team can share agents along with what they
know. Writing a memory with the same title updates it instead of duplicating.

**Each memory can name its project**, and is then kept under
`…/memory/<project>/`. An agent working there gets those first, then the ones
that hold everywhere, then other projects'. Agents name the project by its
folder; workflow steps do not have to. Memories without one, such as those from
before this existed, hold everywhere.

**Search** takes words in any order and puts the best match first. It reads the
files each time, so there is no index, model or service behind it. It does not
know synonyms. What looks like a credential is masked before a memory is saved.

**From a terminal or script**, with or without Devtil open:

```
devtil memory search refund limit        # every agent's memories and the shared ones
devtil memory list -agent code-reviewer  # one agent's
devtil memory add "Dates" "Stored in UTC" -project shop   # shared with every agent
```

The project defaults to the repository you are in; `-global` saves for all of
them, `-full` shows whole texts and `-json` is for scripts. A workflow step
cannot be given this command.

The desktop app does not put `devtil` on your PATH. The program is inside it, on
macOS at `/Applications/Devtil.app/Contents/Resources/bin/devtil`; link to that.

### Workflows: agents run by your coding CLIs

**Agents → Workflows** lets Devtil do the starting. A workflow is a set of
steps. Each step is an agent (or just a task) run by a coding CLI that is
already installed and signed in on your computer: Claude Code, Codex, Gemini,
GitHub Copilot, Cursor, Devin, OpenCode, or a command of your own. Steps run
one after another or side by side, and each sees the results of the ones
before it. Runs count against your own plan with that CLI.

| Ready-made | Starts | What it does |
|---|---|---|
| Review new pull requests | when one is opened or gets commits | The end-to-end review below, posted on the pull request |
| Full branch review | by hand | The same for your own branch, plus tests and performance |
| Review, then fix | by hand | Review, your approval, fixes on a new branch, a second look |
| Fix a bug | by hand | Finds the cause, waits for you, writes a test that has to fail, then a fix that has to pass it |
| Plan, build, review | by hand | You say what you want and approve the plan before any code |
| Morning health check | weekdays, 08:40 | What is most worth your time in the code |

Picking one opens it in the editor and adds the agents it needs. The bug-fixing
method, the plan format and the review after a build are adapted from
[Superpowers](https://github.com/obra/superpowers) by Jesse Vincent (MIT licence).

- **Starting.** By hand (on a branch or a pull request), at a time of day,
  every so often, or on pull requests: on GitHub through `gh`
  with your sign-in, on your company's Bitbucket through the connection below.
  It leaves alone the ones that were open before you turned it on.
  Schedules run **while Devtil is open**; a missed time is made up for once.
  Each workflow has a limit per day, and *Pause schedules* stops them all.
- **Changes** happen on a copy of the repository, never in your checkout, and
  are committed to a new local branch `devtil/…`. Nothing is pushed.
- **Checks.** Give an editing step the commands that prove a change works, such
  as `go test ./...`. Devtil runs them itself, and hands what fails back to the
  agent for a few more tries. *+ Add checks* makes a step of checks alone, for a
  review: later steps get the result. *Suggest* reads them off the project. They
  run in a copy of the repository, so list the install command first if there is
  one, and changes you have not committed are not in it.
- **A test that has to fail.** Tick *The last one has to fail* on a step that
  writes a test for something not built or fixed yet. Devtil runs the checks
  before the step, where all have to pass, and again after it, where the last one
  has to fail. Tests that were red already, a missing program or a timeout do not
  count. *Fix a bug* uses this; press *Suggest* there to fill in your test command.
- **Findings** become comments under Code Graph → Branch review. A workflow
  can also post them on the pull request, in your name. Only *Review new pull
  requests* starts with that ticked; look at it before you create it.
- **Retry failed steps** keeps the steps that worked and does the rest again, on
  the same commit and on the branch with the changes so far, your own corrections
  there included. Edit the workflow first if a step's task was the problem. If
  there are new commits, it asks you to run the whole workflow instead.
- **Review quality** on the Agents page shows, for each reviewer, how many of its
  findings were accepted and how many you dismissed in the last 90 days, and which
  ones those were. The percentage appears once five are decided.
- **Notifications** from your computer tell you when a run finishes, fails or
  waits for your approval; a click opens it. The desktop app shows them also with
  its window closed on macOS. In a browser, allow them once under *CLIs &
  connections*, where you can also limit them or switch them off.
- **Spending limits** per run, day and month are under *CLIs & connections*.
  Claude Code reports its costs and is stopped mid-step at the limit. Other CLIs
  report none, so say what one call should count for; steps running side by side
  can go slightly over.
- **Activity** lists every tool an agent called through Devtil, from any coding
  tool, on which system, and whether it was refused, plus what workflows ran.
  Search it or export it. It is kept for 90 days in `<data dir>/activity`.
- **Team memory** is what one agent learned and every agent should know. An
  agent adds to it with `memory_write` and `shared: true`; you can add and
  remove notes under *Team memory*. It is stored in `/agents/_team/memory/`.
- **From a coding tool**, `flow_list`, `flow_run` and `flow_status` start a
  workflow over MCP. The group is off until you turn it on in Settings.

**The end-to-end review.** Five reviewers work side by side and a last step
gives one verdict. Besides the changes, Devtil works out and tells them:

| | From |
|---|---|
| What was asked for | The **Jira** ticket named in the branch, title, description or commits, with acceptance criteria and latest comments; the pull request, its commits and its checks |
| Impact | The code graphs of the pull request's branch **and of the branch it goes into**, whichever that is: changed signatures and removals with their callers, callers the target gained meanwhile, files changed on both sides, new module dependencies, removed tests |
| Standards | `AGENTS.md`, `CLAUDE.md`, `CONTRIBUTING.md`, style guides and similar, as they were before the change |

The requirements step checks each requirement, and that nothing which worked
before is lost. On GitHub the result is one review: comments on the lines, and
a summary. It never approves or blocks, and does not repeat what an earlier run
said. In your own workflows, the *Tell it* boxes of a step give it the same.

Two connections, under **CLIs & connections**. Devtil signs in; agents never
see the tokens. **Save and check** tells you whether it works.

| | Address | Sign-in |
|---|---|---|
| **Jira** | Cloud, or your company's own | Cloud: email and API token. Own: a personal access token with the name left empty, or user name and password |
| **Bitbucket / Stash** | Your company's own (Data Center or Server). Not bitbucket.org | An HTTP access token with the name left empty, or user name and password |

Both need `https`. If your company signs its own certificates, its root has to
be installed in the system. git fetches with its own sign-in, as it does in your
terminal. On Bitbucket, comments go on the lines the change added; those on
other lines are listed in the summary. Without Jira, reviews go by the pull
request and say so.

Six steps means six CLI sessions for each push to a pull request; the limit per
day and fewer steps keep that in check.

[SECURITY.md](SECURITY.md#workflows) says what a step can and cannot do.

## Code graph

Agents plan badly when they rediscover a codebase by listing directories. The
**Code Graph** tool gives them — and you — a map instead.

Add a workspace: a git repository, or a folder that holds several. Devtil finds
the modules (`go.mod`, `package.json`, `pom.xml`, Gradle, `pyproject.toml`,
`Cargo.toml`, `.csproj`, Composer, Bundler, Dart, SwiftPM), reads what each file
defines and imports, and links it up, across modules and across repositories.

**One graph per branch.** Pick any local or remote branch; it does not have to
be checked out. For a branch that *is* checked out, in the main folder or in a
`git worktree`, uncommitted work is included. If a workspace has several
repositories and one lacks the branch, its checked-out branch is used and the
answer says so.

**Light.** What is known about a file is stored once per content, not once per
branch, so another branch costs only the files that differ. Queries refresh the
graph themselves, so there is nothing to keep up to date. As a yardstick, a
500,000-line TypeScript monorepo generated in about 2 seconds and took 0.5 MB.
Graphs of deleted branches are dropped.

**What is stored:** names, signatures with string values blanked, line numbers
and imports, in `<data dir>/codegraph`. No source text, other than what a
reviewer quotes in a comment. Files git ignores,
vendored code and symlinks are not read, git is only ever asked to read, and
nothing goes over the network.

### From an agent

| Tool | For |
|---|---|
| `code_workspaces` | What is mapped, with branches and worktrees |
| `code_graph_generate` | Prepare or rebuild a branch's graph (the others do this as needed) |
| `code_overview` | Modules, dependencies, entry points and the most-used files; `format=mermaid` for a diagram |
| `code_search` / `code_file` | Find a symbol; outline a file and see who imports it |
| `code_references` | Definitions and uses of a symbol on that branch |
| `code_impact` | What depends on the files you mean to change, and which tests reach them |
| `code_review_guide` | A branch's changes in reading order, with what to look closer at |
| `code_compare_branches` | What merging would do to the target branch, callers added there meanwhile included |
| `code_comment_add` / `code_comments` / `code_comment_resolve` | Leave, read and resolve review comments on a branch |

Each takes `workspace` (an agent can pass its working directory, and a worktree
path selects that worktree's branch) and `branch`. Every answer names the branch
and commit it is about. Two prompts, **plan_change** and **review_branch**, put
them together; in Claude Code they appear as slash commands. The Agents space has
a matching **Planner** template.

You choose which repositories are mapped. To let agents add them too, turn on
**Add code workspaces** in Settings; it is off by default and never available on
an agent's own endpoint.

**Limits worth knowing.** Go is parsed fully; JavaScript/TypeScript, Python,
Java, Kotlin, Scala, C#, Rust, PHP, Ruby, Swift, Dart, C/C++, Protobuf and SQL are
read by a fast scanner that can miss unusual formatting. Dependencies come from
imports, so wiring done at run time (dependency injection, reflection) does not
show, nor do custom `tsconfig` path aliases other than `@/` and `~/`. References
match by name. Files over 1 MB are skipped.

## Knowledge bundles (OKF)

[Open Knowledge Format](https://github.com/GoogleCloudPlatform/knowledge-catalog/tree/main/okf)
is Google Cloud's vendor-neutral spec for representing knowledge as plain
markdown files with YAML frontmatter. Devtil implements **OKF v0.2**.

A bundle is just a directory:

```
knowledge/
  index.md                  optional root listing (declares okf_version)
  log.md                    optional chronological history
  tables/orders.md          one file per concept
  runbooks/checkout.md
```

Each concept is markdown with a frontmatter block. The **only required field
is `type`**; everything else is the producer's choice:

```markdown
---
type: Database Table
title: Orders
description: One row per completed customer order.
tags: [sales, revenue]
generated:
  by: devtil/mcp
  at: 2026-08-01T09:14:00Z
---
# Schema

| Column | Type | Description |
|---|---|---|
| `order_id` | STRING | Globally unique order identifier. |
| `customer_id` | STRING | FK to [customers](/tables/customers.md). |
```

The file path is the concept's identity, and **ordinary markdown links are
the graph** — no database, no query language, no SDK. Because it is just
markdown, a bundle renders on GitHub, diffs in a PR, and can be committed
alongside the code it describes.

Why it's here: an agent that figures out what a table means, why a topic is
partitioned the way it is, or how to recover a stuck consumer group can write
that down once instead of rediscovering it every session — and you can read,
correct and commit what it wrote.

### Sharing a bundle

Because a bundle is just files, sharing one is just sending the files. The
Knowledge Graph tool's **Export** button downloads the whole bundle as a zip;
**Import** merges someone else's into yours:

- concepts you already have are **left alone** by default — tick *overwrite*
  only if you mean it
- an optional **folder** keeps an imported bundle in its own corner
  (`/vendor/acme/…`) instead of mixing it into yours
- non-markdown files, dotfiles and anything with a `..` in its path are
  ignored, so an untrusted archive cannot write outside the bundle
- a zip made by right-clicking the bundle folder works too: the redundant
  wrapper directory is detected and stripped

You can equally well `git clone` a bundle into the knowledge directory or
commit yours alongside your code — nothing about the format needs Devtil.

## Navigation

Two levels, consistent across the app:

- **Main workspace nav** (left sidebar): workspaces, each holding tool tabs.
  Minimise it with the **☰ button** in the tab bar — the collapsed state is
  remembered.
- **Tab-specific nav** inside the bigger tools: the API client has a
  Collection/History side panel with inner request tabs, and the
  Elastic/Cassandra/Relational-DB consoles can **export results to CSV or
  Excel** (choose how many rows, default 1000, up to 10 000); every result grid — SQL, Kafka messages and Elastic `_search` hits —
  shares one treatment: **resizable columns** (drag the header edge) and
  **expand (⤢) + copy (⧉) on every cell**, so a long key or value is never
  out of reach; expanding pretty-prints JSON; the SQL editor holds **multiple queries** — select one, or just
  put the cursor on it, and Run executes only that statement;
  every Kafka/Elastic/Cassandra/SQL console has a **drag handle between its
  controls and its results** (position remembered per console, double-click to
  reset), export/copy sit on the **result's own header row**, and the
  **connections panel collapses to a rail** of clickable chips.
  Kafka/Elastic/Cassandra/Relational-DB tools have a **connections side panel**
  (add/edit/delete clusters, click one to make it active — green dot) with
  **inner console tabs** on the right, so one tool tab can hold many parallel
  queries against many clusters.

## Workspaces, tabs & autosave

**Closing a tab never deletes it.** The × on a tab only hides it — the tab
and everything inside it stay in the workspace. The sidebar shows a **tab
tree** under the active workspace: every tab (open or closed, closed ones
marked) with its **sub-tabs** — request tabs, console tabs, notepad pads,
terminal sessions, container panels — nested beneath it. From the tree you
can click to (re)open a tab or jump straight to a sub-tab, **rename** a tab
(✎ or double-click), and **delete** a tab or sub-tab permanently (with a
confirmation) — deletion only ever happens from the tree.

- Create as many **workspaces** as you like (per project, per task…). Rename
  with a double-click, delete with confirmation.
- Inside a workspace, open **tabs** — each tab is one tool instance with its
  own inputs and results. `Ctrl/Cmd+K` opens the tool picker — type to
  filter, `Enter` opens the first match. A workspace with no tab open shows
  a home screen with every tool, grouped by category, one click away.
- **Dark & light themes** — a near-black terminal canvas with a single
  signal-green accent (the same visual language as QuantDinger), or the same
  system on paper. Dark is the default; the selector in the sidebar saves
  your choice with the rest of your state.
- **Everything is autosaved** (debounced) to disk via the backend — inputs,
  outputs, API responses, request history, fetched logs, notes, cluster
  connections, console queries and results. Kill the app, reopen it later,
  and every workspace and tab is exactly as you left it. Nothing is dropped
  unless you delete it from the tab yourself. Note that connection
  credentials are stored in the local state file, encrypted with a key that
  your system's keychain holds where there is one (*Settings → Saved
  passwords*, and [SECURITY.md](SECURITY.md) for what that covers). Without
  one, treat that file as sensitive.
- State lives in `<user config dir>/devtil/state.json` (e.g.
  `~/Library/Application Support/devtil` on macOS, `%AppData%\devtil` on
  Windows, `~/.config/devtil` on Linux), written atomically with a `.bak`
  rotation so a crash mid-write never loses your data.

## Quick start (browser mode)

```sh
make build          # or: go build -o bin/devtil .
./bin/devtil        # starts on http://127.0.0.1:8347 and opens your browser
```

Flags: `-port 9000` (0 picks a free port; default is the saved port, 8347),
`-data /path/to/dir`, `-no-browser`.

## Native desktop app (Mac/Windows)

```sh
make build                  # build the Go backend first
cd desktop
npm install
npm start                   # dev: native window wrapping the local backend
npm run dist                # package a .dmg / .exe installer (electron-builder)
```

The Electron shell spawns the Go binary, waits for it to become healthy, and
opens the UI in an app window; quitting the app stops the backend. It uses the
same fixed port as browser mode, so MCP clients keep working across restarts.
On macOS `npm run dist` produces one universal (Apple Silicon + Intel) app.

### Auto-update

The desktop app checks GitHub Releases for a newer version on launch (and every
6 hours) and nudges the user — implemented with
[`electron-updater`](https://www.electron.build/auto-update) in
`desktop/updater.js`:

- **Windows** — the update downloads silently in the background and installs on
  the next restart. A true auto-update; works even for the unsigned build.
- **macOS** — Squirrel.Mac can only *install* an update when the app is signed
  with a paid Apple Developer ID (this build is only ad-hoc signed), so the app
  nudges the user and opens the release download page instead. Once real
  signing + notarization is wired up, set `MAC_CAN_SELFINSTALL = true` in
  `desktop/updater.js` and mac auto-installs too.

For the updater to work, each release must carry the update metadata
(`latest.yml` / `latest-mac.yml`, the `.blockmap`s, and the mac `.zip`) — the
release workflow attaches these automatically. **Bump `desktop/package.json`
`version` to match the release tag** (tag `v1.2.0` → version `1.2.0`) so the
running app compares versions correctly.

## Cross-compiling the backend

```sh
make cross    # dist/devtil-{darwin-arm64,darwin-amd64,windows-amd64.exe,linux-amd64}
```

## Releases via GitHub Actions

`.github/workflows/release.yml` builds everything people need to install
devtil:

- **Standalone Go binaries** for macOS (arm64 + amd64), Windows and Linux —
  download, `chmod +x`, run; the UI opens in the browser.
- **Native desktop installers** — a macOS `.dmg` and a Windows setup `.exe`
  built with Electron on real mac/windows runners (unsigned by default; add
  signing secrets to ship signed builds). Each release also carries the
  `electron-updater` metadata so installed apps auto-update (see
  [Auto-update](#auto-update)).

Push a tag like `v1.0.0` and all artifacts are attached to the GitHub
Release automatically; the workflow can also be run manually from the
Actions tab, where artifacts are downloadable from the run page.

## Architecture

```
┌────────────────────────────┐      ┌────────────────────────────────┐
│ Electron shell (desktop/)  │      │ Go binary (single, no deps)    │
│  – native Mac/Win window   │─────▶│  – serves embedded web UI      │
│  – spawns the Go backend   │      │  – /api/state  autosave store  │
└────────────────────────────┘      │  – /api/proxy  HTTP client     │
        or just a browser ─────────▶│  – /api/kube/* kubectl wrapper │
                                    │  – /api/okf/*  knowledge bundle│
┌────────────────────────────┐      │                                │
│ AI agent (any MCP host)    │─────▶│  – `devtil mcp` on stdio       │
└────────────────────────────┘      └────────────────────────────────┘
```

- **Backend** (`main.go`, `internal/`): net/http only, binds to
  `127.0.0.1` exclusively — your state, request proxy and cluster access are
  never exposed to the network.
- **Frontend** (`web/`): dependency-free vanilla JS/CSS embedded with
  `go:embed`; each tool is a small module registered in `web/js/tools.js`.
- **MCP server** (`internal/mcp/`): JSON-RPC 2.0 over stdio, calling the same
  `internal/` packages the HTTP API does — so an agent and the UI cannot
  drift apart. `internal/jsonpath/` is a Go port of the browser engine, kept
  expression-for-expression identical.
- **Knowledge bundle** (`internal/okf/`): reads and writes OKF v0.2 markdown
  bundles. Concept paths are clamped to the bundle root, so no `../` in a
  path an agent supplies can write outside it.
- **Code graph** (`internal/codegraph/`): pure Go, so the binary still
  cross-compiles; reads branches through `git cat-file` rather than checking
  them out. The review guide's reading order is inspired by
  [n8n Werk](https://github.com/n8n-io/werk), derived from the graph instead of
  written by a model.
- **Kube integration** shells out to `kubectl`, so it honours existing
  kubeconfigs, contexts and auth plugins. Two ways to reach a cluster that
  your machine can't talk to directly:
  - **SSH host** (the common jump-host/kubemaster setup): enter
    `user@host` (+ optional port) and every kubectl command runs on that
    machine. With an **SSH password** set, devtil uses its built-in Go SSH
    client (password + keyboard-interactive auth — no keys, no ssh binary
    needed). Without a password it falls back to your system `ssh` with
    key/agent auth and an optional identity file. Either way arguments are
    safely quoted for the remote shell, and contexts, namespaces and pods
    are listed from the remote host's kubeconfig. Local kubectl isn't
    needed in this mode.
  - **API server address**: passed to kubectl as `--server` (a bare IP is
    auto-prefixed with `https://`) with optional `--token` and
    `--insecure-skip-tls-verify`.

  devtil stores no cluster credentials, and if `kubectl`/`ssh` are missing
  the tool degrades gracefully with a hint.

## Adding a new tool

Register it in `web/js/tools.js`:

```js
Devtil.registerTool({
  type: "mytool", icon: "★", name: "My Tool", desc: "What it does.",
  defaults: () => ({ input: "" }),                 // persisted per tab
  render(root, tab, ctx) { /* build DOM; call ctx.save() on changes */ },
});
```

It automatically appears in the new-tab picker, and its `tab.data` is
autosaved and restored like every other tool.
