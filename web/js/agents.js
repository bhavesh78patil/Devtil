/* Devtil agents space: define agents, give them memory, hand them to coding tools.
 *
 * An agent is a concept in the knowledge bundle (/agents/<id>/agent.md) and
 * its memories live beside it (/agents/<id>/memory/*.md), so they are plain
 * Open Knowledge Format files: visible in the Knowledge Graph, exported with
 * the bundle, and readable by any tool that speaks OKF. Each agent is served
 * over MCP at /mcp/agents/<id> with only the tools it was given, so Claude
 * Code, Cursor, VS Code, Codex or Windsurf can all load the same agent and
 * share what it remembers.
 */
"use strict";

window.DevtilAgents = (() => {
  const { el, api, confirmDialog, copyText } = Devtil;

  // Hues reuse the category palette so agents sit in the same visual system
  // as the tools.
  const COLORS = [
    { id: "green", label: "Green", cat: "apis" },
    { id: "blue", label: "Blue", cat: "formats" },
    { id: "purple", label: "Purple", cat: "stores" },
    { id: "teal", label: "Teal", cat: "infra" },
    { id: "orange", label: "Orange", cat: "utils" },
    { id: "pink", label: "Pink", cat: "knowledge" },
  ];
  const catOf = (color) => (COLORS.find((c) => c.id === color) || COLORS[0]).cat;

  const KNOWLEDGE = [
    { id: "none", label: "No access", help: "Only its own memory." },
    { id: "read", label: "Read", help: "Can search and read the project's shared knowledge bundle." },
    { id: "write", label: "Read & write", help: "Can also add to and edit the shared bundle." },
  ];

  // Starting points. Instructions are deliberately short and concrete: the
  // agent's memory fills in the project-specific detail over time.
  const TEMPLATES = [
    {
      key: "planner", glyph: "PL", color: "teal", name: "Planner",
      description: "Plans changes from the code graph of the branch you are on, before any code is written.",
      groups: ["code"], memory: true, knowledge: "write",
      instructions: `You plan changes; you do not write the code.

- Start with code_overview, passing your working directory as workspace, and check the answer names the right branch.
- Search memory and the knowledge bundle for earlier decisions in the same area.
- Find the code with code_search and code_file, then size the change with code_impact and code_references.
- Deliver: the approach and the alternative you rejected, files to change in dependency order, callers affected, tests to add or run, open questions.
- Remember decisions and the reasons for them. Do not remember what the code graph can answer: it changes with every branch.`,
    },
    {
      key: "oncall", glyph: "OC", color: "orange", name: "On-call investigator",
      description: "Investigates incidents across Kafka, databases, logs and Kubernetes.",
      groups: ["core", "kafka", "db", "elastic", "kube", "http"], memory: true, knowledge: "write",
      instructions: `You help investigate production issues using the connections Devtil shares.

- Start by searching memory and the knowledge bundle for this symptom: it may be a known failure.
- Read before you act. Never produce to Kafka, run a mutating query or exec into a pod without saying exactly what and where, and getting a yes.
- Prefer non-production connections unless told otherwise, and name the connection on every call.
- When the cause is found, remember it as a Runbook: symptom, how it was confirmed, the fix.`,
    },
    {
      key: "kafka", glyph: "KF", color: "green", name: "Kafka debugger",
      description: "Finds messages, traces keys through topics and explains consumer lag.",
      groups: ["core", "kafka", "text"], memory: true, knowledge: "read",
      instructions: `You debug event flows on Kafka.

- Use kafka_topics to orient, then kafka_consume with a key or field query to find the message.
- Decode payloads (JSON, base64, timestamps) with the text tools rather than guessing.
- Remember topic names, key formats and schemas as you learn them, so next time starts faster.`,
    },
    {
      key: "release", glyph: "RC", color: "purple", name: "Release captain",
      description: "Keeps release notes, checklists and decisions consistent between releases.",
      groups: ["text", "workspace"], memory: true, knowledge: "write",
      instructions: `You coordinate releases.

- Keep a running memory of decisions, freezes, owners and anything deferred to the next release.
- Before drafting notes or a checklist, recall the last release's memory and carry over open items.
- Be explicit about what is shipped, what is behind a flag and what is rolled back.`,
    },
  ];

  // Agents that need no editing: added as they are, in one click.
  const TEAM = window.DevtilReviewTeam.TEAM;

  let ctx = null;            // { getState, save, rerender, openSettings }
  let agents = [];           // [{agent, memories}]
  let info = null;           // /api/mcp/info: groups, connections
  let loaded = false;
  let loadError = "";
  let draft = null;          // the agent being edited, or null on the agents home
  let dirty = false;
  let subtab = "profile";
  let memQuery = "";
  let memories = null;       // memories of the selected agent
  let openMemory = null;     // { path, body, title, type } being viewed

  let scores = [];           // how each reviewer's findings fared

  const space = () => ctx.getState();
  const selected = () => space().activeAgent || "";

  async function refresh() {
    try {
      const [list, mi] = await Promise.all([api("GET", "/api/agents"), info ? Promise.resolve(info) : api("GET", "/api/mcp/info")]);
      agents = list.agents || [];
      scores = (await api("GET", "/api/code/quality").catch(() => ({}))).scores || [];
      info = mi;
      loadError = "";
    } catch (e) {
      loadError = e.message;
    }
    loaded = true;
  }

  function init(c) {
    ctx = c;
    window.DevtilFlows.init({
      agents: () => agents.map((x) => x.agent),
      ensureTeam: async (slugs) => {
        await addTeam(TEAM.filter((t) => slugs.includes(slugOf(t.name))));
        const missing = slugs.filter((s) => !agents.some((x) => x.agent.slug === s));
        if (missing.length) throw new Error("These agents are missing: " + missing.join(", "));
      },
    });
  }
  const slugOf = (name) => name.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-|-$/g, "");
  const inFlows = () => space().agentsView === "flows";

  async function openFlows() {
    if (dirty && !(await confirmDialog("Discard unsaved changes to this agent?", { okLabel: "Discard", danger: true }))) return;
    dirty = false;
    draft = null;
    space().activeAgent = "";
    space().agentsView = "flows";
    ctx.save();
    ctx.rerender();
  }

  async function enter() {
    await refresh();
    const slug = selected();
    if (slug && !agents.some((a) => a.agent.slug === slug)) space().activeAgent = "";
    loadDraft();
    ctx.rerender();
  }

  function loadDraft() {
    const slug = selected();
    const found = agents.find((a) => a.agent.slug === slug);
    draft = found ? structuredClone(found.agent) : (draft && !draft.slug ? draft : null);
    dirty = false;
    memories = null;
    openMemory = null;
  }

  async function select(slug) {
    if (dirty && !(await confirmDialog("Discard unsaved changes to this agent?", { okLabel: "Discard", danger: true }))) return;
    space().activeAgent = slug;
    space().agentsView = "";
    ctx.save();
    if (!slug) draft = null;
    loadDraft();
    if (subtab === "memory") loadMemories();
    ctx.rerender();
  }

  function startNew(tpl) {
    const t = tpl || { glyph: "", color: "green", name: "", description: "", instructions: "", groups: ["text"], memory: true, knowledge: "read" };
    draft = {
      slug: "", name: t.name, description: t.description, instructions: t.instructions,
      glyph: t.glyph, color: t.color, groups: [...t.groups], tools: [], connections: [],
      memory: t.memory, knowledge: t.knowledge,
    };
    dirty = true;
    subtab = "profile";
    space().activeAgent = "";
    space().agentsView = "";
    ctx.rerender();
    document.querySelector(".ag-name-input")?.focus();
  }

  const fromTemplate = (t) => ({
    name: t.name, description: t.description, instructions: t.instructions, glyph: t.glyph, color: t.color,
    groups: [...t.groups], tools: [], connections: [], memory: t.memory, knowledge: t.knowledge,
  });
  const installed = (t) => agents.find((x) => x.agent.name.trim().toLowerCase() === t.name.toLowerCase());

  /** Adds the ones not there yet. An agent you already have is never changed. */
  async function addTeam(list) {
    try {
      for (const t of list) if (!installed(t)) await api("POST", "/api/agents", fromTemplate(t));
    } catch (e) {
      await refresh();
      ctx.rerender();
      const shown = document.querySelector(".ag-team-status");
      if (shown) Devtil.setStatus(shown, "Could not add: " + e.message, "err");
      return;
    }
    await refresh();
    ctx.rerender();
  }

  function teamSection() {
    const missing = TEAM.filter((t) => !installed(t));
    return el("section", { class: "home-section" }, [
      el("div", { class: "home-section-head" }, [
        el("span", { class: "eyebrow", text: "Code review team" }),
        missing.length ? el("button", {
          class: "btn primary ag-add-team", text: missing.length === TEAM.length ? `Add all ${TEAM.length}` : `Add the other ${missing.length}`,
          onclick: (e) => { e.currentTarget.disabled = true; addTeam(missing); },
        }) : el("span", { class: "chip ok", text: "● Ready" }),
      ]),
      el("p", { class: "set-note", text: "Ready to use as they are. They read the branch with the code graph and leave comments under Code Graph → Branch review. Add your project in the Code Graph tool first. With Devtil connected to your coding tool, pick one from its / menu, or review_team to run them all." }),
      el("div", { class: "ag-cards" }, TEAM.map((t) => {
        const have = installed(t);
        return el("button", {
          class: "picker-card ag-card", title: have ? "Open this agent" : "Add this agent",
          onclick: () => have ? select(have.agent.slug) : addTeam([t]),
        }, [
          agentGlyph(t),
          el("span", { class: "pc-text" }, [
            el("span", { class: "pc-name", text: t.name }),
            el("span", { class: "pc-desc", text: t.description, title: t.description }),
            el("span", { class: "ag-card-meta", text: have ? "✓ added · /mcp/agents/" + have.agent.slug : "+ add" }),
          ]),
        ]);
      })),
      el("div", { class: "status-line ag-team-status" }),
    ]);
  }

  async function saveDraft(status) {
    if (!draft.name.trim()) { Devtil.setStatus(status, "Give the agent a name first.", "err"); return; }
    try {
      const res = draft.slug
        ? await api("PUT", "/api/agents/" + draft.slug, draft)
        : await api("POST", "/api/agents", draft);
      space().activeAgent = res.agent.slug;
      ctx.save();
      await refresh();
      loadDraft();
      ctx.rerender();
    } catch (e) {
      Devtil.setStatus(status, "Save failed: " + e.message, "err");
    }
  }

  async function deleteAgent() {
    const name = draft.name;
    const mems = (agents.find((a) => a.agent.slug === draft.slug) || {}).memories || 0;
    const msg = mems
      ? `Delete the agent "${name}" and its ${mems} memor${mems === 1 ? "y" : "ies"}? Coding tools connected to it will lose it.`
      : `Delete the agent "${name}"? Coding tools connected to it will lose it.`;
    if (!(await confirmDialog(msg, { okLabel: "Delete", danger: true }))) return;
    await api("DELETE", "/api/agents/" + draft.slug);
    space().activeAgent = "";
    ctx.save();
    draft = null;
    dirty = false;
    await refresh();
    ctx.rerender();
  }

  async function loadMemories() {
    if (!draft || !draft.slug) { memories = []; return; }
    try {
      const res = await api("GET", `/api/agents/${draft.slug}/memory?q=${encodeURIComponent(memQuery)}`);
      memories = res.memories || [];
    } catch (e) {
      memories = { error: e.message };
    }
    drawMain();
  }

  // ---- sidebar ----

  function agentGlyph(a, size) {
    const text = (a.glyph || initials(a.name) || "AI").slice(0, 3);
    return el("span", { class: `glyph cat-${catOf(a.color)}` + (size ? " " + size : ""), text, "aria-hidden": "true" });
  }

  function initials(name) {
    const words = String(name || "").trim().split(/\s+/).filter(Boolean);
    if (!words.length) return "";
    return (words.length === 1 ? words[0].slice(0, 2) : words[0][0] + words[1][0]).toUpperCase();
  }

  let sidebarQuery = "";

  function renderSidebar(ul) {
    ul.replaceChildren();
    if (!loaded) { ul.append(el("li", { class: "ag-empty", text: "Loading…" })); return; }
    if (loadError) { ul.append(el("li", { class: "ag-empty err", text: loadError })); return; }
    ul.append(el("li", { class: "ag-item ag-flows-link" + (inFlows() ? " active" : ""), title: "Run agents in steps, on a schedule or on pull requests", onclick: openFlows }, [
      el("span", { class: "glyph cat-infra sm", text: "WF", "aria-hidden": "true" }),
      el("span", { class: "ag-item-name", text: "Workflows" }),
      el("span", { class: "ag-item-count", text: "→" }),
    ]));
    const q = sidebarQuery.trim().toLowerCase();
    const hits = agents.filter(({ agent: a }) => !q || [a.name, a.description, a.slug].join(" ").toLowerCase().includes(q));
    if (draft && !draft.slug) {
      ul.append(el("li", { class: "ag-item active" }, [
        agentGlyph(draft, "sm"),
        el("span", { class: "ag-item-name", text: draft.name || "New agent" }),
        el("span", { class: "ag-item-count", text: "draft" }),
      ]));
    }
    if (!agents.length && !(draft && !draft.slug)) {
      ul.append(el("li", { class: "ag-empty", text: "No agents yet. Create one to give your coding tools a shared, remembering specialist." }));
    }
    for (const { agent: a, memories: n } of hits) {
      ul.append(el("li", {
        class: "ag-item" + (draft && draft.slug === a.slug ? " active" : ""),
        title: a.description || a.name,
        onclick: () => select(a.slug),
      }, [
        agentGlyph(a, "sm"),
        el("span", { class: "ag-item-name", text: a.name }),
        el("span", { class: "ag-item-count", title: `${n} memories`, text: a.memory ? String(n) : "—" }),
      ]));
    }
  }

  function bindSidebar(search, addBtn) {
    search.addEventListener("input", () => { sidebarQuery = search.value; renderSidebar(document.getElementById("agent-list")); });
    addBtn.addEventListener("click", () => startNew());
  }

  // ---- main ----

  let rootNode = null;

  function renderMain(root) {
    rootNode = root;
    drawMain();
  }

  function drawMain() {
    if (!rootNode) return;
    if (!loaded) { rootNode.replaceChildren(el("div", { class: "set-loading", text: "Loading agents…" })); return; }
    if (inFlows() && !draft) {
      if (rootNode.querySelector(".fl")) return;
      window.DevtilFlows.show(rootNode);
      return;
    }
    window.DevtilFlows.hide();
    rootNode.replaceChildren(draft ? studio() : home());
  }

  function endpointFor(slug) {
    return `${location.origin}/mcp/agents/${slug}`;
  }

  // How each reviewer's findings fared: accepted if resolved, wrong if the
  // developer dismissed them.
  function qualitySection() {
    if (!scores.length) return null;
    return el("section", { class: "home-section" }, [
      el("div", { class: "home-section-head" }, [el("span", { class: "eyebrow", text: "Review quality · last 90 days" })]),
      el("div", { class: "ag-scores" }, scores.map((s) => {
        const good = s.byYou + s.byAgents, all = good + s.dismissed;
        const row = el("div", { class: "ag-score" }, [
          el("span", { class: "ag-score-name", text: s.author }),
          el("span", { class: "ag-score-pct", text: s.percent == null ? "–" : s.percent + "%", title: s.percent == null ? "Shown once 5 findings are decided" : "Share of the decided findings that were accepted" }),
          el("span", { class: "ag-score-bar", "aria-hidden": "true" }, [el("i", { style: `width:${all ? (100 * good) / all : 0}%` })]),
          el("span", { class: "ag-card-meta", text: `${good} accepted (${s.byYou} by you, ${s.byAgents} fixed by agents) · ${s.dismissed} dismissed · ${s.open} open` })]);
        if (!(s.wrong || []).length) return row;
        return el("details", {}, [el("summary", {}, [row]), el("div", { class: "ag-wrong" }, s.wrong.map((w) => el("div", {}, [el("b", { text: w.title }), el("span", { class: "ag-card-meta", text: `  ${w.severity} · ${w.workspace} · ${w.path}` }), el("div", { text: w.note || "No reason given" })])))]);
      })),
      el("div", { class: "set-note", text: "Resolve and Dismiss in the Code Graph tool, under Branch review, decide this. Dismiss what is wrong, with a reason: the reviewer sees it next time. What people answer on GitHub or Bitbucket is not counted. Open a row for the findings you dismissed." }),
    ]);
  }

  function home() {
    const totalMem = agents.reduce((n, a) => n + (a.memories || 0), 0);
    const stat = (label, value, sub) => el("div", { class: "stat" }, [
      el("span", { class: "stat-label", text: label }),
      el("span", { class: "stat-value", text: String(value) }),
      el("span", { class: "stat-sub", text: sub }),
    ]);
    return el("div", { class: "empty-hint" }, [
      el("section", { class: "home-hero" }, [
        el("span", { class: "eyebrow pill", text: "Agents · over MCP" }),
        el("h1", {}, ["Specialists that ", el("em", { text: "remember." })]),
        el("p", { text: "Define an agent once — its instructions, the tools and connections it may use, what it can read — and every coding tool that speaks MCP can load it. What it learns is written to the knowledge bundle as Open Knowledge Format, so Claude Code, Cursor and VS Code all share the same memory." }),
        el("div", { class: "home-cta" }, [
          el("button", { class: "btn primary", text: "+ New agent", onclick: () => startNew() }),
          el("button", { class: "btn", text: "Workflows", onclick: openFlows }),
          el("button", { class: "btn", text: "Settings · MCP", onclick: () => ctx.openSettings() }),
        ]),
      ]),
      el("div", { class: "stat-row" }, [
        stat("Agents", agents.length, "Defined in this bundle"),
        stat("Memories", totalMem, "Stored as OKF concepts"),
        stat("Endpoints", agents.length, "/mcp/agents/<id>"),
        stat("Clients", "Any", "Claude · Cursor · VS Code · Codex"),
      ]),
      agents.length ? el("section", { class: "home-section" }, [
        el("div", { class: "home-section-head" }, [el("span", { class: "eyebrow", text: "Your agents" })]),
        el("div", { class: "ag-cards" }, agents.map(({ agent: a, memories: n }) =>
          el("button", { class: "picker-card ag-card", onclick: () => select(a.slug) }, [
            agentGlyph(a),
            el("span", { class: "pc-text" }, [
              el("span", { class: "pc-name", text: a.name }),
              el("span", { class: "pc-desc", text: a.description || "No description", title: a.description || "" }),
              el("span", { class: "ag-card-meta", text: `${a.memory ? n + " memories" : "memory off"} · /mcp/agents/${a.slug}` }),
            ]),
          ]))),
      ]) : null,
      qualitySection(),
      teamSection(),
      el("section", { class: "home-section" }, [
        el("div", { class: "home-section-head" }, [el("span", { class: "eyebrow quiet", text: "Start from a template" })]),
        el("div", { class: "ag-cards" }, TEMPLATES.map((t) =>
          el("button", { class: "picker-card ag-card", onclick: () => startNew(t) }, [
            agentGlyph(t),
            el("span", { class: "pc-text" }, [
              el("span", { class: "pc-name", text: t.name }),
              el("span", { class: "pc-desc", text: t.description, title: t.description }),
            ]),
          ]))),
      ]),
    ]);
  }

  function markDirty() {
    if (!dirty) {
      dirty = true;
      document.querySelector(".ag-save")?.classList.add("pulse");
      const flag = document.querySelector(".ag-dirty");
      if (flag) flag.textContent = "● Unsaved changes";
    }
  }

  function studio() {
    const a = draft;
    const listed = agents.find((x) => x.agent.slug === a.slug);
    const status = el("div", { class: "status-line dim" });
    const head = el("div", { class: "tool-head ag-head" }, [
      agentGlyph(a, "lg"),
      el("div", { class: "tool-head-text" }, [
        el("div", { class: "tool-head-title" }, [
          el("h1", { text: a.name || "New agent" }),
          el("span", { class: "eyebrow", text: a.slug ? "Agent · " + a.slug : "Draft" }),
        ]),
        el("div", { class: "tool-head-desc", text: a.description || "Describe what this agent is for — coding tools show it when picking an agent." }),
      ]),
      el("div", { class: "tool-head-meta" }, [
        a.slug ? el("span", { class: "chip ok", text: "● Live on MCP" }) : el("span", { class: "chip", text: "Not saved" }),
        a.memory ? el("span", { class: "chip", text: `${listed ? listed.memories : 0} memories` }) : el("span", { class: "chip", text: "Memory off" }),
        el("span", { class: "ag-dirty", text: dirty ? "● Unsaved changes" : "" }),
        el("button", { class: "btn primary ag-save" + (dirty ? " pulse" : ""), text: a.slug ? "Save" : "Create agent", onclick: () => saveDraft(status) }),
        a.slug ? el("button", { class: "btn danger", text: "Delete", onclick: deleteAgent }) : el("button", { class: "btn", text: "Cancel", onclick: () => { draft = null; dirty = false; ctx.rerender(); } }),
      ]),
    ]);

    const tabs = [
      ["profile", "Profile"],
      ["capabilities", "Capabilities"],
      ["memory", "Memory"],
      ["connect", "Connect"],
    ];
    const bar = el("div", { class: "subtabs ag-subtabs" }, tabs.map(([id, label]) =>
      el("button", {
        class: subtab === id ? "active" : "",
        text: label,
        disabled: !a.slug && (id === "memory" || id === "connect") ? "" : null,
        title: !a.slug && (id === "memory" || id === "connect") ? "Create the agent first" : "",
        onclick: () => {
          subtab = id;
          if (id === "memory") { memories = null; loadMemories(); }
          drawMain();
        },
      })));

    let body;
    if (subtab === "capabilities") body = capabilities();
    else if (subtab === "memory" && a.slug) body = memoryView();
    else if (subtab === "connect" && a.slug) body = connect();
    else body = profile();

    return el("div", { class: "tool ag-studio" }, [head, bar, status, el("div", { class: "ag-body" }, [body])]);
  }

  function field(label, help, control) {
    return el("label", { class: "ag-field" }, [
      el("span", { class: "pane-label", text: label }),
      control,
      help ? el("span", { class: "set-note", text: help }) : null,
    ]);
  }

  function profile() {
    const a = draft;
    const name = el("input", { type: "text", class: "ag-name-input", value: a.name, placeholder: "e.g. Payments investigator", maxlength: "80" });
    name.addEventListener("input", () => {
      a.name = name.value;
      markDirty();
      const h = document.querySelector(".ag-head h1");
      if (h) h.textContent = a.name || "New agent";
    });
    const desc = el("input", { type: "text", value: a.description, placeholder: "One line: what it does and when to pick it" });
    desc.addEventListener("input", () => { a.description = desc.value; markDirty(); });
    const glyphIn = el("input", { type: "text", value: a.glyph, placeholder: initials(a.name) || "AI", maxlength: "3", class: "ag-glyph-input" });
    glyphIn.addEventListener("input", () => { a.glyph = glyphIn.value.toUpperCase(); markDirty(); });
    glyphIn.addEventListener("change", drawMain);

    const swatches = el("div", { class: "ag-swatches" }, COLORS.map((c) =>
      el("button", {
        class: `ag-swatch glyph cat-${c.cat}` + ((a.color || "green") === c.id ? " active" : ""),
        title: c.label, "aria-label": c.label,
        onclick: (e) => { e.preventDefault(); a.color = c.id; markDirty(); drawMain(); },
      })));

    const instr = el("textarea", { class: "ag-instructions", spellcheck: "false", placeholder: "How this agent should work. Coding tools receive this when they load the agent, together with its memory protocol and recent memories." });
    instr.value = a.instructions || "";
    instr.addEventListener("input", () => { a.instructions = instr.value; markDirty(); });

    return el("div", { class: "ag-grid" }, [
      el("div", { class: "ag-col" }, [
        field("Name", a.slug ? `Id: ${a.slug} — fixed once created, so connected tools keep working after a rename.` : "The id and endpoint are derived from the name when you create it.", name),
        field("Description", "", desc),
        el("div", { class: "ag-row" }, [
          field("Glyph", "", glyphIn),
          field("Colour", "", swatches),
        ]),
        el("div", { class: "ag-tip" }, [
          el("span", { class: "eyebrow quiet", text: "Stored as OKF" }),
          el("p", { text: "The agent is the concept /agents/" + (a.slug || "<id>") + "/agent.md in the knowledge bundle — instructions in the body, settings in frontmatter. Its memories sit in /agents/" + (a.slug || "<id>") + "/memory/ and link back to it, so they show up in the Knowledge Graph and travel with a bundle export." }),
        ]),
      ]),
      el("div", { class: "ag-col grow" }, [
        field("Instructions", "Markdown. Keep it about how to work; let memory hold the project facts.", instr),
      ]),
    ]);
  }

  function capabilities() {
    const a = draft;
    const groups = (info && info.groups ? info.groups : []).filter((g) => g.id !== "agents" && g.id !== "agent_admin" && g.id !== "code_admin" && g.id !== "flows" && g.id !== "knowledge");
    const toolSet = new Set(a.tools || []);
    const groupSet = new Set(a.groups || []);

    const groupNodes = groups.map((g) => {
      const on = groupSet.has(g.id);
      const box = el("input", { type: "checkbox" });
      box.checked = on;
      box.addEventListener("change", () => {
        if (box.checked) groupSet.add(g.id); else groupSet.delete(g.id);
        // a whole group supersedes single picks from it
        for (const t of g.tools) toolSet.delete(t.name);
        a.groups = [...groupSet];
        a.tools = [...toolSet];
        markDirty();
        drawMain();
      });
      const picked = g.tools.filter((t) => toolSet.has(t.name)).length;
      return el("details", { class: "set-group" + (on || picked ? "" : " set-dim") }, [
        el("summary", {}, [
          box,
          el("span", { class: "set-group-label", text: g.label }),
          el("span", { class: "set-group-count", text: on ? `all ${g.tools.length}` : picked ? `${picked} of ${g.tools.length}` : `${g.tools.length} tool${g.tools.length === 1 ? "" : "s"}` }),
        ]),
        el("p", { class: "set-note", text: g.desc }),
        el("div", { class: "set-tools" }, g.tools.map((t) => {
          const cb = el("input", { type: "checkbox" });
          cb.checked = on || toolSet.has(t.name);
          cb.disabled = on;
          cb.addEventListener("change", () => {
            if (cb.checked) toolSet.add(t.name); else toolSet.delete(t.name);
            a.tools = [...toolSet];
            markDirty();
            drawMain();
          });
          return el("label", { class: "set-tool" }, [
            cb, el("code", { text: t.name }), el("span", { class: "set-tool-title", text: t.title }),
            t.readOnly ? el("span", { class: "set-badge", text: "read-only" }) : null,
          ]);
        })),
      ]);
    });

    const memBox = el("input", { type: "checkbox" });
    memBox.checked = !!a.memory;
    memBox.addEventListener("change", () => { a.memory = memBox.checked; markDirty(); drawMain(); });

    const know = el("div", { class: "ag-seg" }, KNOWLEDGE.map((k) =>
      el("button", {
        class: (a.knowledge || "read") === k.id ? "active" : "", text: k.label, title: k.help,
        onclick: () => { a.knowledge = k.id; markDirty(); drawMain(); },
      })));

    // Connections narrow what Settings → MCP shares; an empty list inherits it.
    const conns = (info && info.connections) || [];
    const connSet = new Set((a.connections || []).map((c) => c.toLowerCase()));
    const inherit = !connSet.size;
    const inheritBox = el("input", { type: "checkbox" });
    inheritBox.checked = inherit;
    inheritBox.addEventListener("change", () => {
      a.connections = inheritBox.checked ? [] : conns.slice(0, 1).map((c) => c.key);
      markDirty();
      drawMain();
    });
    const connRows = conns.map((c) => {
      const cb = el("input", { type: "checkbox" });
      cb.checked = inherit || connSet.has(c.key.toLowerCase());
      cb.disabled = inherit;
      cb.addEventListener("change", () => {
        if (cb.checked) connSet.add(c.key.toLowerCase()); else connSet.delete(c.key.toLowerCase());
        a.connections = conns.filter((x) => connSet.has(x.key.toLowerCase())).map((x) => x.key);
        if (!a.connections.length) a.connections = [];
        markDirty();
        drawMain();
      });
      return el("label", { class: "set-conn" + (cb.checked ? "" : " set-dim") }, [
        cb,
        el("span", { class: "set-conn-name", text: c.name }),
        el("span", { class: "set-note set-conn-sum", text: `${c.toolLabel} · ${c.summary || ""}` }),
      ]);
    });

    return el("div", { class: "ag-grid" }, [
      el("div", { class: "ag-col" }, [
        el("section", { class: "set-section" }, [
          el("h3", { text: "Memory & knowledge" }),
          el("label", { class: "set-row" }, [
            el("div", { class: "set-row-text" }, [
              el("span", { class: "set-row-label", text: "Give it a memory" }),
              el("span", { class: "set-row-help", text: "memory_search · memory_write · memory_forget — its own folder in the bundle." }),
            ]),
            memBox,
          ]),
          el("div", { class: "set-row" }, [
            el("div", { class: "set-row-text" }, [
              el("span", { class: "set-row-label", text: "Shared knowledge bundle" }),
              el("span", { class: "set-row-help", text: (KNOWLEDGE.find((k) => k.id === (a.knowledge || "read")) || KNOWLEDGE[1]).help }),
            ]),
            know,
          ]),
        ]),
        el("section", { class: "set-section" }, [
          el("h3", { text: "Connections" }),
          el("p", { class: "set-lead", text: "Which saved systems this agent may reach. It can only narrow what Settings · MCP shares — never widen it." }),
          el("label", { class: "set-row" }, [
            el("div", { class: "set-row-text" }, [
              el("span", { class: "set-row-label", text: "Use whatever Settings shares" }),
              el("span", { class: "set-row-help", text: inherit ? "Including connections added later." : "Only the ones ticked below." }),
            ]),
            inheritBox,
          ]),
          conns.length ? el("div", {}, connRows) : el("p", { class: "set-note", text: "No saved connections yet." }),
        ]),
      ]),
      el("div", { class: "ag-col grow" }, [
        el("section", { class: "set-section" }, [
          el("h3", { text: "Tools" }),
          el("p", { class: "set-lead", text: "Tick a group for all of it, or expand one to pick single tools. Tools turned off in Settings · MCP stay off for every agent." }),
          ...groupNodes,
        ]),
      ]),
    ]);
  }

  function memoryView() {
    const a = draft;
    if (!a.memory) {
      return el("div", { class: "ag-tip" }, [
        el("span", { class: "eyebrow quiet", text: "Memory is off" }),
        el("p", { text: "Turn memory on under Capabilities to let this agent keep notes between sessions." }),
      ]);
    }
    const search = el("input", { type: "search", placeholder: "Search memories…", value: memQuery });
    search.addEventListener("input", Devtil.debounce(() => { memQuery = search.value; loadMemories(); }, 250));

    let list;
    if (memories === null) list = el("div", { class: "set-loading", text: "Loading…" });
    else if (memories.error) list = el("div", { class: "set-error", text: memories.error });
    else if (!memories.length) list = el("div", { class: "ag-empty", text: memQuery ? "Nothing matches." : "No memories yet. They appear here as the agent calls memory_write from any coding tool — or add one yourself." });
    else list = el("ul", { class: "ag-mem-list" }, memories.map((m) =>
      el("li", { class: "ag-mem" + (openMemory && openMemory.path === m.path ? " active" : ""), onclick: () => viewMemory(m) }, [
        el("div", { class: "ag-mem-top" }, [
          el("span", { class: "ag-mem-title", text: m.title }),
          m.project ? el("span", { class: "tt-badge", title: "Project", text: m.project }) : null,
          el("span", { class: "tt-badge", text: m.type }),
        ]),
        m.description ? el("div", { class: "ag-mem-desc", text: m.description }) : null,
        el("div", { class: "ag-mem-when", text: (m.updated || "").replace("T", " ").replace("Z", " UTC") }),
      ])));

    return el("div", { class: "ag-grid ag-mem-grid" }, [
      el("div", { class: "ag-col" }, [
        el("div", { class: "ag-row" }, [search, el("button", { class: "btn primary", text: "+ Add", onclick: () => { openMemory = { path: "", title: "", body: "", type: "Memory", project: "", editing: true }; drawMain(); } })]),
        list,
      ]),
      el("div", { class: "ag-col grow" }, [memoryDetail()]),
    ]);
  }

  async function viewMemory(m) {
    try {
      const doc = await api("GET", "/api/okf/doc?path=" + encodeURIComponent(m.path));
      openMemory = { path: m.path, title: m.title, type: m.type, project: m.project || "", description: m.description, body: doc.body || "" };
    } catch (e) {
      openMemory = { path: m.path, title: m.title, error: e.message };
    }
    drawMain();
  }

  function memoryDetail() {
    const m = openMemory;
    if (!m) {
      return el("div", { class: "ag-tip" }, [
        el("span", { class: "eyebrow quiet", text: "How memory works" }),
        el("p", { text: "Each memory is a markdown concept the agent writes with memory_write. Writing the same title again updates it rather than adding a duplicate. One that names a project comes first when an agent works there; one without holds everywhere. What looks like a password or token is masked before it is saved. When a coding tool loads the agent it gets the most recent memories up front and searches for the rest." }),
      ]);
    }
    if (m.error) return el("div", { class: "set-error", text: m.error });
    if (!m.editing) {
      const pre = el("pre", { class: "ag-mem-body" });
      pre.textContent = m.body;
      return el("div", { class: "ag-mem-view" }, [
        el("div", { class: "ag-mem-top" }, [
          el("h3", { text: m.title }),
          el("span", { class: "tt-badge", text: m.project || "every project" }),
          el("span", { class: "tt-badge", text: m.type }),
        ]),
        el("code", { class: "ag-path", text: m.path }),
        pre,
        el("div", { class: "ag-row" }, [
          el("button", { class: "btn", text: "Edit", onclick: () => { m.editing = true; drawMain(); } }),
          el("button", {
            class: "btn danger", text: "Forget",
            onclick: async () => {
              if (!(await confirmDialog(`Forget "${m.title}"?`, { okLabel: "Forget", danger: true }))) return;
              await api("DELETE", `/api/agents/${draft.slug}/memory?path=${encodeURIComponent(m.path)}`);
              openMemory = null;
              await refresh();
              loadMemories();
              ctx.rerender();
            },
          }),
        ]),
      ]);
    }
    const title = el("input", { type: "text", value: m.title, placeholder: "Title — also its identity" });
    const type = el("input", { type: "text", value: m.type || "Memory", placeholder: "Memory, Finding, Decision, Runbook…" });
    const project = el("input", { type: "text", value: m.project || "", placeholder: "Empty: every project" });
    const body = el("textarea", { class: "ag-instructions", placeholder: "What to remember, in markdown." });
    body.value = m.body;
    const status = el("div", { class: "status-line dim" });
    return el("div", { class: "ag-mem-view" }, [
      el("div", { class: "ag-row" }, [field("Title", "", title), field("Type", "", type), field("Project", "", project)]),
      field("Body", "", body),
      status,
      el("div", { class: "ag-row" }, [
        el("button", {
          class: "btn primary", text: "Save memory",
          onclick: async () => {
            try {
              const res = await api("POST", `/api/agents/${draft.slug}/memory`, {
                title: title.value, type: type.value, body: body.value, path: m.path || "", project: project.value,
              });
              await refresh();
              openMemory = null;
              await loadMemories();
              const saved = (memories || []).find((x) => x.path === res.memory.path);
              if (saved) await viewMemory(saved);
              ctx.rerender();
            } catch (e) {
              Devtil.setStatus(status, e.message, "err");
            }
          },
        }),
        el("button", { class: "btn", text: "Cancel", onclick: () => { openMemory = m.path ? { ...m, editing: false } : null; drawMain(); } }),
      ]),
    ]);
  }

  function connect() {
    const a = draft;
    const url = endpointFor(a.slug);
    const id = "devtil-" + a.slug;
    const snippets = [
      {
        name: "Claude Code", how: "Run in your project. Then type /mcp to check it, or pick the agent from the / menu.",
        code: `claude mcp add --transport http ${id} ${url}`,
      },
      {
        name: "Claude Code subagent", how: `Save as .claude/agents/${a.slug}.md so Claude can delegate to it. It loads its instructions and memory from Devtil at the start of each task.`,
        code: subagentFile(a, id),
      },
      {
        name: "Cursor", how: "Add to .cursor/mcp.json (or ~/.cursor/mcp.json for every project).",
        code: JSON.stringify({ mcpServers: { [id]: { url } } }, null, 2),
      },
      {
        name: "VS Code (Copilot)", how: "Add to .vscode/mcp.json.",
        code: JSON.stringify({ servers: { [id]: { type: "http", url } } }, null, 2),
      },
      {
        name: "Windsurf", how: "Add to ~/.codeium/windsurf/mcp_config.json.",
        code: JSON.stringify({ mcpServers: { [id]: { serverUrl: url } } }, null, 2),
      },
      {
        name: "Codex & stdio hosts", how: "For hosts that launch a process instead of connecting over HTTP — add to ~/.codex/config.toml. Works without the app running.",
        code: `[mcp_servers.${id.replace(/-/g, "_")}]\ncommand = "devtil"\nargs = ["mcp", "--agent", "${a.slug}"]`,
      },
    ];
    return el("div", { class: "ag-connect" }, [
      el("section", { class: "set-section" }, [
        el("h3", { text: "Endpoint" }),
        el("p", { class: "set-lead", text: "This agent has its own MCP server. A tool connected here sees only this agent's tools, gets its instructions on connect, and reads and writes its memory. The port stays the same across restarts (change it under Settings)." }),
        codeBlock(url),
      ]),
      el("div", { class: "ag-snippets" }, snippets.map((s) => el("section", { class: "set-section" }, [
        el("h3", { text: s.name }),
        el("p", { class: "set-note", text: s.how }),
        codeBlock(s.code),
      ]))),
    ]);
  }

  function subagentFile(a, id) {
    const desc = (a.description || a.name).replace(/\n/g, " ");
    return `---
name: ${a.slug}
description: ${JSON.stringify(desc)}
---

You are ${a.name}. Your instructions and memory live in Devtil.

At the start of every task call the \`agent_load\` tool on the ${id} MCP server and follow what it returns.
Search your memory with \`memory_search\` before investigating, and record what you learn with \`memory_write\`.
`;
  }

  function codeBlock(text) {
    const pre = el("pre", { class: "set-code" });
    pre.textContent = text;
    return el("div", { class: "set-code-wrap" }, [
      pre,
      el("button", { class: "btn set-copy", text: "Copy", onclick: (e) => copyText(text, e.currentTarget) }),
    ]);
  }

  return {
    init, enter, refresh, renderSidebar, renderMain, bindSidebar,
    count: () => agents.length,
    openRun: (id) => {
      if (draft && dirty) return false;
      draft = null;
      space().agentsView = "flows";
      window.DevtilFlows.openRun(id);
      return true;
    },
    hasUnsaved: () => dirty,
  };
})();
