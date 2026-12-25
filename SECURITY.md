# Security & Privacy

Devtil is a **local-first** developer tool. It is designed so your data and
credentials stay on your machine.

## How Devtil handles your data

- **Localhost only.** The backend binds exclusively to `127.0.0.1` — it is
  never reachable from your network. The API (state, request proxy, SSH/DB
  clients) cannot be accessed by other machines.
- **No telemetry.** Devtil makes **no** outbound calls of its own. The only
  network requests are the ones *you* trigger: the API client hitting the URL
  you type, the SSH/SFTP/Kafka/DB/Elastic clients connecting to the hosts you
  configure, the Jira and Bitbucket you connect, and the coding CLIs and `gh` that a workflow you set up runs.
  Nothing is sent to the author. A CLI sends code to its own provider, as it
  does when you run it yourself.
- **No embedded secrets.** The repository contains no credentials, keys, or
  tokens. CI builds are unsigned by default and use no secrets unless you add
  your own signing certificates.

## Where credentials live

Connection details you enter — SSH passwords, saved hosts, Kafka SASL
credentials, database passwords, bearer tokens — are saved with the rest of
your workspace state so sessions can resume, on your own machine at:

- macOS: `~/Library/Application Support/devtil/state.json`
- Windows: `%AppData%\devtil\state.json`
- Linux: `~/.config/devtil/state.json`

Only your user account can read it, and **the credentials in it are encrypted**
(AES-256-GCM) with a key your system keeps: the login keychain on macOS, data
protection on Windows, the keyring on Linux through `secret-tool`. The Jira and
Bitbucket tokens are treated the same. Existing files are converted when Devtil
starts. *Settings → Saved passwords* shows whether it is on, and why if not:
without a keychain Devtil keeps working and the file stays in plain text.

- It protects the file, wherever a copy ends up: a backup, a synced folder, a
  tool that reads it. It does **not** protect against a program running as you,
  which can ask the system for the key as Devtil does.
- What is encrypted is found by the name of the field, plus passwords in
  addresses and private keys. A secret pasted into a note, a request body or a
  script stays readable, and so do copies made before this.
- If the key is lost, for instance because the keychain was reset, enter the
  passwords again. Everything else in the file is untouched.
- An older version of Devtil cannot decrypt them. Switch encryption off before
  going back to one.

The file is never committed to git (the app writes it outside any repo), and is
only ever sent from the browser tab to the local backend over `127.0.0.1`.

If you would rather not persist a password, clear the field before closing —
or delete the connection/session, which removes it from state.

## Giving an AI agent access (MCP)

Devtil's MCP server is **enabled by default** and served from the running app
at `http://127.0.0.1:<port>/mcp` (Streamable HTTP). `devtil mcp` serves the
same tools over stdio for hosts that need it. Either way this is a real grant
of capability, not a read-only integration — be deliberate about it.

What the agent **can** do: everything the tools do. Run SQL, produce to a
Kafka topic, `kubectl exec` into a pod, run a command over SSH, send an HTTP
request from your machine to any host you can reach.

What the agent **cannot** do: read your credentials. When it references a
saved connection by name, devtil looks the credentials up from your local
state file, uses them, and returns only the result. Passwords, tokens and
SASL secrets are never included in a tool's response, and `devtil_connections`
lists names and hosts only. Every answer and error is checked for them on its
way out, and for what looks like any other credential, such as a password
column or a token in a log. A saved credential is only ever sent to the host
it was saved for, and the HTTP tools cannot call Devtil's own API. An agent that passes connection fields *inline*
is, of course, using whatever it was given.

Devtil marks tools that only observe with MCP's `readOnlyHint` so a host can
auto-approve them. `kafka_produce`, `db_query`, `cassandra_query`,
`kube_exec`, `ssh_exec`, `http_request` and the `okf_*` writers are **not**
marked read-only — keep the approval prompt on for those, and point the agent
at non-production connections while you are getting a feel for it.

**What you control.** Settings → MCP server switches the whole server off,
hides individual tool groups or single tools, and restricts which saved
connections agents may name. A hidden tool is refused even if an agent asks
for it from a cached list, and an unshared connection is invisible rather
than merely unusable. Changes apply to the agent's next call.

**Which system gets touched.** Devtil does not let an agent pick between your
clusters. If it doesn't name one, devtil uses the default you set, or the only
candidate — and otherwise refuses, listing the options and telling the agent
to ask you. Label a connection **production** and it is never selected
automatically, even as the sole candidate: an agent must name it explicitly,
which means a human decided. Every tool result records which connection was
used and how it was chosen, so a transcript shows what was actually touched.

**How the HTTP endpoint is protected.** It rides on the same
localhost-only listener as the rest of Devtil, so it is not reachable from
your network. It also validates the `Origin` header and rejects anything that
did not come from this machine — that is the DNS-rebinding protection the MCP
spec requires, and it stops a page on the internet from driving your tools
through your browser.

**What agents did is written down.** Each tool call is recorded with who made
it, the system, the arguments and the outcome, under *Workflows → Activity* and
in `<data dir>/activity`. Credentials in arguments are masked and results are
left out. Statements and messages an agent sent are in it, so treat it like a
log. No tool lets an agent read it, but it is a plain file: a program running as
you could change it. What a coding tool does by itself is not in it.

**What masking cannot do.** Credentials that are not saved in Devtil are found
by name and shape. A password in a column called `note`, or one that a query
splits or encodes on purpose, is not. Give agents accounts that cannot read
secrets in the first place, and do not share connections they do not need.
Masking covers what goes through Devtil, not files a coding tool reads itself.

**Memories** are plain files that travel with a knowledge export, so what looks
like a credential is masked before Devtil saves one. That does not reach back:
look through what was saved by earlier versions before you share it.

**What it does not have** is authentication: any process already running as
you on your machine can call it, exactly as it could already call
`/api/ssh/exec` or read `state.json`. That is the same trust boundary the rest
of Devtil has always had. If you don't want that surface at all, switch the
server off in Settings — the stdio transport (`devtil mcp`) opens no port and
talks only to the process that launched it.

**Knowledge bundles.** `okf_*` tools read and write markdown under the bundle
directory only; concept paths are normalised and clamped to the bundle root,
so a path containing `../` cannot write elsewhere on disk. Treat the bundle as
agent-authored content: review it before committing it, the same as any other
generated file.

## Workflows

A workflow makes Devtil start coding CLIs with nobody watching, and what they
read, such as a pull request, may be written to mislead them. So:

- **Reading is the default.** A step edits only if you allow it, on a copy of
  the repository, on a new branch that is never pushed. It runs only the
  commands you list; shells, `env`, `kill`, `git`, `gh`, `curl` and similar
  cannot be listed. Devtil never passes a flag that skips permissions.
- **Few environment variables are passed on**: the basics, the CLI's own, and
  names you add under *CLIs*. A CLI needs its own key to work.
- **An agent's Devtil tools are its own**, minus those that change things
  unless you allow that for the step. A run reaches only its own project and
  branch, through an address that stops working when the step ends.
- **Agent settings in a pull request** (`.claude`, `.mcp.json`, `.codex`, …)
  are set aside, so it cannot configure its own reviewer. Pull requests from
  forks are skipped unless you include them, and cannot write memories.
  Instruction files that a pull request changes, such as `CLAUDE.md`, are set
  aside too, and it is judged by the standards from before it.
- **Jira is read by Devtil, not by agents.** They get the ticket's text and
  never the token, which is kept in `<data dir>/flows/jira.json`, encrypted
  and readable only by you. Devtil only reads from Jira, only over https.
  Your company's Bitbucket is handled the same way (`bitbucket.json`); there
  Devtil also writes comments, if the workflow posts.
  Tickets are not looked up for pull requests from forks, whose authors could
  name any ticket, nor when the result is posted on a public repository.
- **Secrets are masked** in everything Devtil tells a CLI, in logs, in results
  and in what is posted. Agents cannot create or change workflows.

What this does not cover:

- **A posted review can repeat what a ticket says** to everyone who can see
  the pull request, and the CLI's provider receives the ticket's text.
- **How well a CLI is confined is up to the CLI.** Claude Code is kept to
  its folder. So is Codex in a reading step; in an editing one it can read the
  rest of the disk, except places known to hold keys and passwords. The others
  follow their own rules, and Devtil cannot limit a command of your own.
- **A command or check you allow runs code from the repository** as you.
  `npm test` does whatever the tests say, also those an agent just wrote.
  Checks get only basic environment variables, and never run for forks. Be careful with branches you did not write.
- Masking works by pattern and can miss a secret.

The API and MCP endpoint answer only to requests addressed to this computer,
and refuse those that a web page from elsewhere makes.

## Logs

Devtil writes a diagnostic log (`<data dir>/devtil.log`, viewable in the **App
Logs** tool). It is careful with secrets:

- HTTP request query strings are dropped from the log (they can carry tokens).
- `kubectl --token` values are redacted.
- SSH/DB/Kafka passwords are never written to the log — only the host and
  command are recorded.

## Reporting a vulnerability

Please open a GitHub issue for non-sensitive reports, or contact the
maintainer privately for anything that could put users at risk. Include steps
to reproduce and the affected version.
