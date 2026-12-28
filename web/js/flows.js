/* Workflows: agents run by the coding CLIs on this machine, one after another
 * or side by side, by hand, on a schedule or when a pull request changes.
 *
 * Lives inside the Agents space. The engine is in Go (internal/flows); this is
 * the editor, the run viewer and the settings for the CLIs.
 */
"use strict";

window.DevtilFlows = (() => {
  const { el, api, confirmDialog, promptDialog, copyText, setStatus } = Devtil;

  const READ = "code-reviewer", SEC = "security-reviewer", ARC = "architecture-reviewer", TST = "test-reviewer", PRF = "performance-reliability-reviewer", REQ = "requirements-reviewer", STD = "standards-reviewer", FIX = "review-fixer", BUG = "bug-fixer";
  const DAYS = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
  const summary = (after) => ({
    id: "summary", name: "Verdict", after, access: "read", always: true,
    ticket: true,
    task: `Combine the results of the earlier steps into one verdict, in Markdown, short enough that people read it.

1. One sentence: ready to merge or not, and why.
2. **Must fix**: the findings with path:line. Merge duplicates and drop anything the changes clearly disprove.
3. **Requirements**: the table from the requirements step. Name the ticket, or say that none was read.
4. **Impact**: what merging does to the target branch and who has to know. Name callers that break.
5. **Parity**: what worked before and no longer does, or "nothing lost".
6. **Standards**: one line, plus the broken rules if there are any.
7. **Not checked**: steps that failed, tests nobody ran, checks that are red or still going.

Leave out a heading that no step covered. Do not quote the ticket at length. Do not add findings of your own, and do not file comments.`,
  });
  // For a review of what an earlier step built. After the task reviewer in
  // github.com/obra/superpowers.
  const DOUBT = `The step that made this change also described it. Take that as a claim, not as evidence: it may be incomplete, wrong or too hopeful, and a reason it gives for leaving something out does not make the gap smaller. Only the changes and the checks that Devtil ran count.

First compare the changes with what was asked for and what was planned, point by point:

- **Missing:** asked for or planned, but not there, or said to be done and not in the changes.
- **Extra:** there, but nobody asked for it.
- **Misunderstood:** there, but it solves another problem.

Then do your usual review. Look hard at the tests: would they fail if the code were wrong, and was any test removed, skipped or loosened?

Begin your answer with that comparison, and say what you could not verify from here.`;
  const review = (id, name, agent, more) => ({ id, name, agent, access: "read", diff: true, ...more });

  // After writing-plans in github.com/obra/superpowers.
  const PLAN = `Plan the change the developer asked for. Do not write the code.

Find the code involved with code_overview and code_search, read it, and size the change with code_impact and code_references. Then write the plan for somebody who writes good code but has not seen this codebase or this request. They need the decisions, not the function bodies.

1. **Goal** in one sentence, and the approach in two or three, with the alternative you rejected and why.
2. **Limits** that hold for every task: versions, dependencies, naming, and the project's own rules, with exact values.
3. **Tasks**, in order, each small enough to be tested by itself:
   - the files to create or change, with full paths, and the test file
   - the exact names and signatures it adds or changes, and which ones it uses from earlier tasks
   - the tests: name, input and expected result, with real values
   - one line on how, only where the signature and the tests leave a real choice
4. **What could break it:** the five inputs or situations the request does not mention that are most likely to go wrong for a user, with what should happen. Give each a test, in the task that owns the code.
5. **Affected:** callers and other modules that have to change or be told.
6. **Open questions**, each with the answer you assumed.

Before you finish, check it: every part of the request has a task, names match between tasks, and no line says only "handle errors" or "add tests". If the plan is longer than the code would be, cut it. A small change needs a small plan: one task is fine.`;

  // The whole review: what was asked, what merging does, the project's rules.
  const FULL = [
    review("requirements", "Requirements and parity", REQ, { ticket: true, impact: true, task: "Check this change against its ticket and the pull request, requirement by requirement, and make sure nothing that worked before is lost. The impact section lists what was removed or changed." }),
    review("code", "Code review", READ, { ticket: true, impact: true }),
    review("impact", "Impact on the target branch", ARC, { impact: true, task: `Work out what merging this would do to the branch it goes into, as well as your usual review.

- Start from the impact section. Confirm each changed signature or removal by reading its callers, those on the target branch first: the ones added there after this branch started will merge cleanly and then break.
- For files changed on both sides, check whether the two changes still make sense together.
- Follow the change out to APIs, events, stored data, configuration and other modules. Say who is affected and what they would notice.
- Begin your answer with the affected areas, each with its risk (high, medium, low) and the reason.` }),
    review("standards", "Coding standards", STD, { standards: true }),
    review("security", "Security review", SEC),
  ];

  // Ready to use. "agents" are added from the review team if they are missing.
  const TEMPLATES = [
    {
      key: "pr", name: "Review new pull requests", trigger: { kind: "pr", every: 10 },
      description: "Checks for pull requests every 10 minutes. Reviews each new or changed pull request end to end: Jira ticket, feature parity, code, impact on the target branch, coding standards and security. Then comments on it.",
      postToPR: true, agents: [REQ, READ, ARC, STD, SEC], steps: [...FULL, summary(FULL.map((s) => s.id))],
    },
    {
      key: "team", name: "Full branch review", trigger: { kind: "manual" },
      description: "The same end-to-end review for the branch you are on, before you open a pull request, plus tests and performance.",
      agents: [REQ, READ, ARC, STD, SEC, TST, PRF],
      steps: [...FULL, review("tests", "Test review", TST, { impact: true }), review("performance", "Performance review", PRF), summary([...FULL.map((s) => s.id), "tests", "performance"])],
    },
    {
      key: "fix", name: "Review, then fix", trigger: { kind: "manual" },
      description: "Reviews the branch, waits for your go-ahead, then fixes the open comments on a new branch and reviews the fix.",
      agents: [READ, FIX],
      steps: [review("review", "Review", READ, { ticket: true, impact: true }),
        { id: "fix", name: "Fix the comments", agent: FIX, access: "edit", after: ["review"], approve: true, ifOpen: true, commands: [] },
        { ...review("check", "Check the fix", READ), after: ["fix"], task: `What was asked for here is the open comments of the earlier review.\n\n${DOUBT}` }],
    },
    {
      key: "bug", name: "Fix a bug", trigger: { kind: "manual" },
      description: "Describe the bug when you start it. Finds the cause, waits for your go-ahead, writes a test that has to fail, then a fix that has to pass it, and reviews both.",
      agents: [BUG, READ],
      steps: [
        { id: "cause", name: "Find the cause", agent: BUG, access: "read", ticket: true, task: `Find the cause of the bug the developer described, or the one in the ticket. Do part 1 of your instructions only, and change nothing. If no bug is described anywhere, say so and stop.

Answer with: the cause and the lines that prove it, the input or state that sets it off, what you ruled out, how sure you are, the test that would show it (file, name, input, expected result), and the smallest fix.` },
        { id: "test", name: "Failing test", agent: BUG, access: "edit", after: ["cause"], approve: true, commands: [], checks: [], tries: 2, mustFail: true, task: "Do part 2 of your instructions only: write the test that the earlier step describes. Change test files only and leave the bug in place. The next step fixes it." },
        { id: "fix", name: "Fix", agent: BUG, access: "edit", after: ["cause", "test"], commands: [], checks: [], tries: 2, timeout: 30, task: "Do part 3 of your instructions: fix the cause that the earlier step found, so that the new test passes and every other test still does. Do not change the new test. If it is wrong, say why and stop." },
        { ...review("review", "Review", READ, { impact: true }), after: ["cause", "test", "fix"], task: `${DOUBT}

What was asked for is a fix of the bug in the earlier step. Say whether the change removes the cause it names or only hides the symptom, and whether the new test was changed after it was written.` }],
    },
    {
      key: "build", name: "Plan, build, review", trigger: { kind: "manual" }, asks: true,
      description: "You say what you want. One step plans it from the code graph, you approve the plan, another builds it on a new branch, a third reviews it.",
      agents: [READ],
      steps: [
        { id: "plan", name: "Plan", access: "read", ticket: true, standards: true, task: PLAN },
        { id: "build", name: "Build", access: "edit", after: ["plan"], approve: true, commands: [], timeout: 45, standards: true, task: "Carry out the plan from the earlier step, task by task and in its order, each with its test. Use the names and signatures it gives. Keep to its scope, follow the style of the code around it, and add the tests it names, those for the risky inputs too. Where the plan turns out to be wrong, do what the request needs and say where you left the plan. Finish with what you changed, task by task, and what you could not check." },
        { ...review("review", "Review", READ, { impact: true }), after: ["plan", "build"], task: DOUBT }],
    },
    {
      key: "daily", name: "Morning health check", trigger: { kind: "daily", at: "08:40", days: [1, 2, 3, 4, 5] },
      description: "Every weekday morning, reads the code as it is and reports the few things most worth your time.",
      agents: [ARC, TST],
      steps: [
        { id: "design", name: "Design", agent: ARC, access: "read", task: "There is no change to review. Look at the codebase as it is and name the three design problems that cost the most, each with its concrete cost and the smallest step that improves it. File a comment for each. Skip what was already raised." },
        { id: "tests", name: "Tests", agent: TST, access: "read", task: "There is no change to review. Find the three most important behaviours that no test protects: what loses data, money or access if it breaks. File a comment for each. Skip what was already raised." },
        { id: "digest", name: "Digest", after: ["design", "tests"], access: "read", always: true, task: "Write a short morning note from the earlier results: what is new, what matters most, and one suggestion for today. If nothing is new, say only that. File no comments." }],
    },
  ];

  let ctx = null;        // { space, save, rerender, agents, ensureTeam }
  let data = null;       // /api/flows
  let clis = null;
  let spaces = null;     // code workspaces
  let error = "";
  let tab = "flows";
  let draft = null;      // workflow being edited
  let runId = "";
  let runData = null;
  let openLog = {};      // step id -> shown
  let memories = null;
  let timer = null;
  let root = null;

  const busy = (r) => ["running", "waiting", "pending"].includes(r.status);
  const live = () => (data ? data.runs.filter(busy).length : 0);

  function init(c) { ctx = c; }

  async function load() {
    try {
      const [f, w] = await Promise.all([api("GET", "/api/flows"), api("GET", "/api/code/workspaces")]);
      data = f; spaces = w.workspaces || []; error = "";
    } catch (e) { error = e.message; }
  }
  async function loadCLIs() {
    try { clis = (await api("GET", "/api/clis")).clis; } catch (e) { error = e.message; clis = []; }
  }

  async function show(node) {
    root = node;
    if (!data) root.replaceChildren(el("div", { class: "set-loading", text: "Loading workflows…" }));
    await Promise.all([load(), clis ? null : loadCLIs(), runId && !runData ? loadRun() : null]);
    draw();
  }

  function hide() { clearTimeout(timer); root = null; }

  // Redraws while something runs, unless the developer is in the editor.
  function watch() {
    clearTimeout(timer);
    if (!root) return;
    const following = runId && runData && busy(runData.run);
    if (!following && !live() && tab !== "flows" && tab !== "runs") return;
    timer = setTimeout(async () => {
      if (!root || !root.isConnected) return;
      if (draft || (document.activeElement && /INPUT|TEXTAREA|SELECT/.test(document.activeElement.tagName) && root.contains(document.activeElement))) return watch();
      if (tab !== "flows" && tab !== "runs" && !runId) return watch();
      await load();
      if (runId) await loadRun();
      if (root && !draft) draw();
    }, following || live() ? 2500 : 20000);
  }

  function draw() {
    if (!root || !root.isConnected) return;
    const top = root.querySelector(".fl-body")?.scrollTop || 0;
    if (error && !data) { root.replaceChildren(el("div", { class: "set-error", text: error })); return; }
    const body = el("div", { class: "fl-body" }, draft ? editor() : runId ? runView() : tab === "runs" ? runsView() : tab === "clis" ? cliView() : tab === "memory" ? memoryView() : tab === "activity" ? activityView() : flowsView());
    root.replaceChildren(el("div", { class: "fl" }, [head(), draft || runId ? null : tabs(), body]));
    body.scrollTop = top;
    watch();
  }

  function go(next) { tab = next; draft = null; runId = ""; runData = null; if (next === "memory") memories = null; if (next === "activity") seen = null; draw(); }

  function head() {
    const paused = data.settings.paused;
    return el("div", { class: "tool-head" }, [
      el("span", { class: "glyph cat-infra lg", text: "WF", "aria-hidden": "true" }),
      el("div", { class: "tool-head-text" }, [
        el("div", { class: "tool-head-title" }, [el("h1", { text: "Workflows" }), el("span", { class: "eyebrow", text: "Agents · run by your CLIs" })]),
        el("div", { class: "tool-head-desc", text: "Devtil starts the coding CLIs you already have and lets agents work in steps: by hand, on a schedule, or when a pull request changes." }),
      ]),
      el("div", { class: "tool-head-meta" }, [
        live() ? el("span", { class: "chip ok", text: `${live()} running` }) : null,
        paused ? el("span", { class: "chip", text: "Schedules paused" }) : null,
        el("button", { class: "btn", text: paused ? "Resume schedules" : "Pause schedules", onclick: async () => { await saveSettings({ ...data.settings, paused: !paused }); } }),
        el("button", { class: "btn primary", text: "+ New workflow", onclick: () => edit(null) }),
      ]),
    ]);
  }

  function tabs() {
    return el("div", { class: "subtabs" }, [["flows", "Workflows"], ["runs", "Runs"], ["clis", "CLIs & connections"], ["memory", "Team memory"], ["activity", "Activity"]].map(([id, label]) =>
      el("button", { class: tab === id ? "active" : "", text: label, onclick: () => go(id) })));
  }

  // ---- workflows ----

  function when(f) {
    const t = f.trigger, every = (m) => (m % 1440 === 0 ? (m === 1440 ? "day" : `${m / 1440} days`) : m % 60 === 0 ? (m === 60 ? "hour" : `${m / 60} hours`) : `${m} minutes`);
    if (t.kind === "interval") return `Every ${every(t.every)}`;
    if (t.kind === "daily") return `${!t.days || !t.days.length || t.days.length === 7 ? "Every day" : t.days.length === 5 && !t.days.includes(0) && !t.days.includes(6) ? "Weekdays" : t.days.map((d) => DAYS[d]).join(", ")} at ${t.at}`;
    if (t.kind === "pr") return `New commits on pull requests${t.base ? " into " + t.base : ""}, checked every ${every(t.every)}`;
    return "Started by hand";
  }

  function flowsView() {
    const found = (clis || []).filter((c) => c.found);
    const out = [];
    if (clis && !found.length) out.push(el("div", { class: "ag-tip" }, [
      el("p", { text: "No coding CLI was found on this computer. Install one, such as Claude Code or Codex, and sign in to it once. If you have one already, give its path under CLIs & connections." }),
      el("button", { class: "btn", text: "Open CLIs & connections", onclick: () => go("clis") })]));
    if (!spaces.length) out.push(el("div", { class: "ag-tip" }, [el("p", { text: "Workflows work on projects from the Code Graph. Open the Code Graph tool under Workspaces and add your project first." })]));
    if (data.flows.length) out.push(el("section", { class: "home-section" }, [
      el("div", { class: "home-section-head" }, [el("span", { class: "eyebrow", text: "Your workflows" }), data.scheduler ? null : el("span", { class: "chip", text: "Another Devtil window keeps the schedule" })]),
      el("div", { class: "fl-list" }, data.flows.map(flowCard))]));
    out.push(el("section", { class: "home-section" }, [
      el("div", { class: "home-section-head" }, [el("span", { class: "eyebrow quiet", text: "Ready-made" })]),
      el("div", { class: "ag-cards" }, TEMPLATES.map((t) => el("button", { class: "picker-card ag-card", title: t.description, onclick: () => fromTemplate(t) }, [
        el("span", { class: "pc-text" }, [
          el("span", { class: "pc-name", text: t.name }), el("span", { class: "fl-desc", text: t.description }),
          el("span", { class: "ag-card-meta", text: when(t) })])]))),
    ]));
    return out;
  }

  function flowCard(f) {
    const t = data.timing[f.id] || {}, status = el("div", { class: "status-line" });
    const last = data.runs.find((r) => r.flowId === f.id);
    if (t.error) setStatus(status, t.error, "err");
    const auto = f.trigger.kind !== "manual";
    const toggle = el("input", { type: "checkbox", "aria-label": "Runs by itself" });
    toggle.checked = f.enabled;
    toggle.addEventListener("change", async () => {
      try { await api("PUT", "/api/flows/" + f.id, { ...f, enabled: toggle.checked }); await load(); draw(); } catch (e) { toggle.checked = !toggle.checked; setStatus(status, e.message, "err"); }
    });
    return el("div", { class: "fl-card" }, [
      el("div", { class: "toolbar" }, [
        el("span", { class: "fl-name", text: f.name }),
        last ? el("button", { class: `btn xs fl-st ${last.status}`, text: last.status, title: "Open the last run", onclick: () => openRun(last.id) }) : null,
        el("span", { class: "spacer" }),
        auto ? el("label", { class: "set-tool" }, [toggle, f.enabled ? "On" : "Off"]) : null,
        el("button", { class: "btn", text: "Edit", onclick: () => edit(f) }),
        el("button", { class: "btn primary", text: "▶ Run", onclick: () => runDialog(f, status) }),
      ]),
      f.description ? el("div", { class: "fl-desc", text: f.description }) : null,
      outdated(f) ? el("div", { class: "toolbar" }, [
        el("span", { class: "set-note warn", text: "This is the earlier review: no ticket, impact or standards." }),
        el("button", { class: "btn xs fl-upgrade", text: "Update it", title: "Opens the new steps for you to look over. Schedule, project and CLI stay as they are.", onclick: () => upgrade(f) })]) : null,
      el("div", { class: "fl-chain" }, chain(f.steps)),
      el("div", { class: "ag-card-meta", text: [f.workspace, when(f), f.enabled && t.next ? "next " + clock(t.next) : "", auto && f.enabled ? `${t.today || 0} of ${f.maxPerDay} today` : ""].filter(Boolean).join(" · ") }),
      status,
    ]);
  }

  // Steps grouped by how early they can start.
  function levels(steps) {
    const by = Object.fromEntries(steps.map((s) => [s.id, s])), memo = {};
    const depth = (id, seen) => memo[id] ??= seen.has(id) || !by[id] ? 0 : Math.max(0, ...(by[id].after || []).map((d) => 1 + depth(d, new Set([...seen, id]))));
    const out = [];
    for (const s of steps) (out[depth(s.id, new Set())] ||= []).push(s);
    return out.filter(Boolean);
  }
  function chain(steps, extra = () => ({})) {
    const out = [];
    levels(steps).forEach((l, i) => {
      if (i) out.push(el("span", { class: "fl-arrow", text: "→", "aria-hidden": "true" }));
      out.push(el("span", { class: "fl-level" }, l.map((s) => {
        const x = extra(s);
        return el(x.onclick ? "button" : "span", { class: "fl-node " + (x.cls || ""), title: x.title || "", ...(x.onclick ? { onclick: x.onclick } : {}) }, [s.approve ? "✋ " : "", s.name || s.id, s.access === "edit" ? el("em", { text: "edits" }) : ""]);
      })));
    });
    return out;
  }

  const clock = (iso) => {
    const d = new Date(iso), today = d.toDateString() === new Date().toDateString();
    return d.toLocaleString([], today ? { hour: "2-digit", minute: "2-digit" } : { weekday: "short", day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
  };
  const took = (a, b) => {
    if (!a) return "";
    const s = Math.max(0, Math.round((new Date(b || Date.now()) - new Date(a)) / 1000));
    return s < 60 ? `${s}s` : `${Math.floor(s / 60)}m ${s % 60}s`;
  };

  // The review workflows as they were first shipped, unless somebody has
  // changed their steps since.
  const FIRST = { pr: "code,security,summary", team: "code,security,architecture,tests,performance,summary" };
  const newer = (f) => TEMPLATES.find((t) => FIRST[t.key] === f.steps.map((s) => s.id).join(",") && !f.steps.some((s) => s.ticket || s.impact || s.standards));
  const outdated = (f) => !!newer(f);

  async function upgrade(f) {
    const t = newer(f);
    try { await ctx.ensureTeam(t.agents); } catch (e) { error = e.message; }
    // posting is not switched on for a workflow that is already going
    edit({ ...structuredClone(f), description: "Reviews end to end: Jira ticket, feature parity, code, impact on the target branch, coding standards and security.", steps: structuredClone(t.steps) });
  }

  async function fromTemplate(t) {
    try { await ctx.ensureTeam(t.agents); } catch (e) { error = e.message; }
    edit({ name: t.name, description: t.description, trigger: { ...t.trigger }, enabled: false, postToPR: !!t.postToPR, steps: structuredClone(t.steps) });
  }

  function dialog(title, children, ok, onOk) {
    return new Promise((resolve) => {
      const status = el("div", { class: "status-line" });
      const close = (v) => { overlay.remove(); document.removeEventListener("keydown", esc); resolve(v); };
      const esc = (e) => { if (e.key === "Escape") close(null); };
      const go = el("button", { class: "btn primary", text: ok, onclick: async () => {
        go.disabled = true;
        try { close(await onOk()); } catch (e) { go.disabled = false; setStatus(status, e.message, "err"); }
      } });
      const overlay = el("div", { class: "json-modal-overlay" }, [el("div", { class: "app-dialog fl-dialog" }, [
        el("div", { class: "app-dialog-msg", text: title }), ...children, status,
        el("div", { class: "app-dialog-actions" }, [el("button", { class: "btn", text: "Cancel", onclick: () => close(null) }), go])])]);
      document.addEventListener("keydown", esc);
      document.body.append(overlay);
      overlay.querySelector("textarea, input, select")?.focus();
    });
  }

  async function runDialog(f, status) {
    const input = el("textarea", { class: "fl-task", rows: "3", placeholder: "Anything this run should know or do (optional)" });
    const branch = el("input", { type: "text", placeholder: f.branch || "What is checked out", spellcheck: "false" });
    const pr = el("select", {}, [el("option", { value: "0", text: "No, a branch" })]);
    const note = el("div", { class: "set-note" });
    const load = el("button", { class: "btn", text: "Find pull requests", onclick: async () => {
      load.disabled = true; note.textContent = "Looking…";
      try {
        const { prs } = await api("GET", `/api/flows/${f.id}/prs`);
        for (const p of prs) pr.append(el("option", { value: String(p.number), text: `#${p.number} ${p.title}${p.isCrossRepository ? " (from a fork)" : ""}` }));
        note.textContent = prs.length ? `${prs.length} open` : "None are open.";
      } catch (e) { note.textContent = e.message; load.disabled = false; }
    } });
    const run = await dialog(`Run "${f.name}"`, [
      field("What do you want?", "", input),
      field("Branch", "", branch),
      field("Pull request", "", el("div", { class: "ag-row" }, [pr, load])), note,
      f.postToPR ? el("div", { class: "set-note warn", text: "On a pull request, this posts the review in your name." }) : null,
    ], "Run", () => api("POST", `/api/flows/${f.id}/run`, { input: input.value, branch: branch.value.trim(), pr: Number(pr.value) }));
    if (run) openRun(run.id);
  }

  // ---- editor ----

  const field = (label, help, control) => el("label", { class: "ag-field" }, [el("span", { class: "set-row-label", text: label }), control, help ? el("span", { class: "set-row-help", text: help }) : null]);
  const select = (options, value, on) => {
    const s = el("select", {}, options.map(([v, text]) => el("option", { value: v, text })));
    s.value = value ?? "";
    s.addEventListener("change", () => on(s.value));
    return s;
  };
  const text = (value, on, attrs = {}) => {
    const i = el("input", { type: "text", spellcheck: "false", ...attrs });
    i.value = value ?? "";
    i.addEventListener("input", () => on(i.value));
    return i;
  };
  const check = (label, value, on, help) => {
    const c = el("input", { type: "checkbox" });
    c.checked = !!value;
    c.addEventListener("change", () => on(c.checked));
    return el("label", { class: "set-tool", title: help || "" }, [c, label]);
  };

  function edit(f) {
    draft = f ? structuredClone(f) : { name: "", trigger: { kind: "manual" }, steps: [{ id: "step-1", name: "Step 1", access: "read", task: "", diff: true }] };
    draft.workspace ||= spaces[0]?.id || "";
    draft.trigger ||= { kind: "manual" };
    runId = "";
    draw();
  }

  const cliOptions = (first) => [["", first], ...(clis || []).map((c) => [c.id, c.name + (c.found ? "" : " (not found)")])];

  let repos = {};        // workspace id -> repositories
  async function loadRepos(ws) {
    if (!ws || repos[ws]) return;
    repos[ws] = [];
    try { repos[ws] = (await api("GET", "/api/code/workspaces/" + encodeURIComponent(ws))).repos || []; } catch (e) { return; }
    if (repos[ws].length > 1 && draft && draft.workspace === ws) draw();
  }

  function editor() {
    const f = draft, t = f.trigger, status = el("div", { class: "status-line" });
    loadRepos(f.workspace);
    const kinds = [["manual", "When I start it"], ["pr", "When a pull request is opened or changes"], ["daily", "At a time of day"], ["interval", "Every so often"]];
    const trig = [field("When", "", select(kinds, t.kind, (v) => {
      f.trigger = v === "daily" ? { kind: v, at: "08:40", days: [1, 2, 3, 4, 5] } : v === "manual" ? { kind: v } : { kind: v, every: v === "pr" ? 10 : 60 };
      draw();
    }))];
    if (t.kind === "daily") trig.push(field("Time", "", text(t.at, (v) => { t.at = v; }, { type: "time" })),
      el("div", { class: "toolbar" }, DAYS.map((d, i) => check(d, (t.days || []).includes(i), (on) => { t.days = on ? [...new Set([...(t.days || []), i])].sort() : (t.days || []).filter((x) => x !== i); }))));
    if (t.kind === "interval" || t.kind === "pr") trig.push(field("Minutes between checks", "5 at least", text(t.every, (v) => { t.every = Number(v) || 0; }, { type: "number", min: "5" })));
    if (t.kind === "pr") trig.push(field("Only into this branch", "", text(t.base, (v) => { t.base = v.trim(); }, { placeholder: "Any" })),
      check("Also drafts", t.drafts, (v) => { t.drafts = v; }),
      check("Also from forks", t.forks, (v) => { t.forks = v; }),
      el("div", { class: "set-note", text: "On GitHub this uses its gh command with your sign-in, on your company's Bitbucket the connection under CLIs & connections. Pull requests that are open already are left alone until they get new commits. Anyone can open one from a fork, so leave that off for public repositories unless you need it." }),
      check("Post the result on the pull request", f.postToPR, (v) => { f.postToPR = v; }),
      el("div", { class: "set-note", text: "Off, everything stays in Devtil. On, each run posts a review in your name: comments on the lines, and a summary that may say what the ticket asks for. It never approves or blocks. On a public repository Jira is not read, so no ticket can leak." }));
    if (t.kind !== "manual") trig.push(field("At most, per day", "Automatic runs only", text(f.maxPerDay || 20, (v) => { f.maxPerDay = Number(v) || 0; }, { type: "number", min: "1" })),
      check("Turn it on now", f.enabled, (v) => { f.enabled = v; }),
      el("div", { class: "set-note", text: "It runs while Devtil is open. A time missed while it was closed or the computer slept is made up for once." }));

    trig.push(field("Spending limit per run, in dollars", data.settings.maxRunCost ? `Empty: the general limit of $${data.settings.maxRunCost}` : "Empty: no limit of its own", text(f.maxCost || "", (v) => { f.maxCost = Number(v) || 0; }, { type: "number", min: "0", step: "any" })));

    const list = repos[f.workspace] || [];
    const save = async () => {
      try {
        const { id, ...body } = f;
        body.steps = f.steps.map(({ justChecks, ...s }) => s);
        await api(id ? "PUT" : "POST", id ? "/api/flows/" + id : "/api/flows", body);
        draft = null; tab = "flows";
        await load(); draw();
      } catch (e) { setStatus(status, e.message, "err"); }
    };
    return [
      el("div", { class: "toolbar fl-bar" }, [
        el("button", { class: "btn", text: "← Back", onclick: () => { draft = null; draw(); } }),
        el("span", { class: "fl-name", text: f.id ? "Edit workflow" : "New workflow" }), el("span", { class: "spacer" }),
        f.id ? el("button", { class: "btn danger", text: "Delete", onclick: async () => {
          if (!(await confirmDialog(`Delete the workflow "${f.name}"? Its past runs stay.`, { okLabel: "Delete", danger: true }))) return;
          try { await api("DELETE", "/api/flows/" + f.id); draft = null; await load(); draw(); } catch (e) { setStatus(status, e.message, "err"); }
        } }) : null,
        el("button", { class: "btn primary fl-save", text: f.id ? "Save" : "Create workflow", onclick: save })]),
      status,
      el("div", { class: "fl-edit" }, [
        el("div", { class: "ag-col" }, [
          field("Name", "", text(f.name, (v) => { f.name = v; }, { placeholder: "e.g. Review new pull requests" })),
          field("Description", "", text(f.description, (v) => { f.description = v; })),
          field("Project", spaces.length ? "" : "Add one in the Code Graph tool first.", select(spaces.map((w) => [w.id, w.name]), f.workspace, (v) => { f.workspace = v; f.repo = ""; draw(); })),
          list.length > 1 ? field("Repository", "", select(list.map((r) => [r.path, r.repo]), f.repo || list[0].path, (v) => { f.repo = v; })) : null,
          t.kind === "pr" ? null : field("Branch", "", text(f.branch, (v) => { f.branch = v.trim(); }, { placeholder: "What is checked out" })),
          field("CLI", "Each step can use a different one.", select(cliOptions("The first one installed"), f.cli, (v) => { f.cli = v; draw(); })),
          ...trig,
        ]),
        el("div", { class: "ag-col" }, [
          el("span", { class: "eyebrow", text: "Steps" }),
          el("div", { class: "fl-chain" }, chain(f.steps)),
          ...f.steps.map((s, i) => stepCard(f, s, i)),
          el("button", { class: "btn", text: "+ Add step", onclick: () => {
            let n = f.steps.length + 1;
            while (f.steps.some((s) => s.id === "step-" + n)) n++;
            f.steps.push({ id: "step-" + n, name: "Step " + n, access: "read", task: "", after: f.steps.length ? [f.steps[f.steps.length - 1].id] : [] });
            draw();
          } }),
          el("button", { class: "btn", text: "+ Add checks", title: "Devtil runs your build, lint and tests itself, and later steps get the result", onclick: () => {
            let n = 1;
            while (f.steps.some((s) => s.id === "checks" + (n > 1 ? "-" + n : ""))) n++;
            f.steps.push({ id: "checks" + (n > 1 ? "-" + n : ""), name: "Checks", access: "read", task: "", checks: [], justChecks: true, after: [] });
            draw();
          } }),
        ]),
      ]),
    ];
  }

  // Commands Devtil runs itself, one to a line.
  function checksField(f, s) {
    const box = el("textarea", { class: "fl-task fl-checks", rows: String(Math.max(2, (s.checks || []).length + 1)), spellcheck: "false", placeholder: "One per line, e.g.\ngo test ./..." });
    box.value = (s.checks || []).join("\n");
    box.addEventListener("input", () => { s.checks = box.value.split("\n").map((x) => x.trim()).filter(Boolean); });
    const note = el("div", { class: "set-note" });
    return el("div", { class: "ag-field" }, [
      el("span", { class: "set-row-label", text: "Checks Devtil runs" }), box,
      el("span", { class: "set-row-help", text: (s.access === "edit" ? "After it has edited. If one fails, the agent gets the output and tries again. " : "In order, up to the first that fails. The steps after this get the result. ") + "They run code from the repository on your computer, in a copy of it, so list the install command first if the project needs one. Never for pull requests from forks." }),
      el("div", { class: "toolbar" }, [
        el("button", { class: "btn xs", type: "button", text: "Suggest", onclick: async () => {
          try {
            const { checks } = await api("GET", `/api/checks?workspace=${encodeURIComponent(f.workspace)}&repo=${encodeURIComponent(f.repo || "")}`);
            if (!checks.length) { note.textContent = "Nothing familiar at the top of this repository."; return; }
            // the other editing steps that have none yet need the same ones
            for (const x of f.steps) if (x === s || (x.checks && !x.checks.length && x.access === "edit")) x.checks = [...new Set([...(x.checks || []), ...checks])];
            draw();
          } catch (e) { note.textContent = e.message; }
        } }),
        s.access === "edit" ? el("span", { class: "set-row-help", text: "More tries when it goes wrong:" }) : null,
        s.access === "edit" ? select([["-1", "None"], ["1", "1"], ["2", "2"], ["3", "3"], ["5", "5"]], String(s.tries || 2), (v) => { s.tries = Number(v); }) : null]),
      s.access === "edit" ? check("The last one has to fail", s.mustFail, (v) => { s.mustFail = v; draw(); }, "For a step that writes a test for something not built or fixed yet") : null,
      s.mustFail ? el("span", { class: "set-row-help", text: "Devtil runs them before the step, where all have to pass, and again after it, where the last one has to fail. So the failure comes from what the step added. Whether it fails for the right reason is for the review to say." }) : null,
      note]);
  }

  function checkCard(f, s, i) {
    return el("div", { class: "fl-card" }, [stepHead(f, s, i), checksField(f, s), afterRow(f, s)]);
  }

  function stepHead(f, s, i) {
    return el("div", { class: "toolbar" }, [
      text(s.name, (v) => { s.name = v; }, { "aria-label": "Step name", class: "fl-step-name" }), el("span", { class: "spacer" }),
      f.steps.length > 1 ? el("button", { class: "btn xs", text: "Remove", onclick: () => {
        f.steps.splice(i, 1);
        for (const x of f.steps) x.after = (x.after || []).filter((d) => d !== s.id);
        draw();
      } }) : null]);
  }

  function afterRow(f, s) {
    const others = f.steps.filter((x) => x !== s);
    return others.length ? el("div", { class: "toolbar" }, [el("span", { class: "set-row-help", text: "Starts after:" }), ...others.map((o) =>
      check(o.name || o.id, (s.after || []).includes(o.id), (on) => { s.after = on ? [...(s.after || []), o.id] : (s.after || []).filter((d) => d !== o.id); draw(); }))]) : null;
  }

  // A step without an agent and task that has a list of checks, if only an empty one.
  const onlyChecks = (s) => !s.agent && !(s.task || "").trim() && s.access !== "edit" && !!s.checks && !s.cli;

  function stepCard(f, s, i) {
    if (s.justChecks ??= onlyChecks(s)) return checkCard(f, s, i);
    const cli = (clis || []).find((c) => c.id === (s.cli || f.cli));
    const task = el("textarea", { class: "fl-task", rows: "4", placeholder: s.agent ? "What to do in this step. Empty: what its instructions say." : "What to do in this step" });
    task.value = s.task || "";
    task.addEventListener("input", () => { s.task = task.value; });
    return el("div", { class: "fl-card" }, [
      stepHead(f, s, i),
      el("div", { class: "fl-fields" }, [
        field("Agent", "", select([["", "None, just the task"], ...ctx.agents().map((a) => [a.slug, a.name])], s.agent, (v) => { s.agent = v; draw(); })),
        field("CLI", "", select(cliOptions("The workflow's"), s.cli, (v) => { s.cli = v; draw(); })),
        field("Model", "", text(s.model, (v) => { s.model = v.trim(); }, { placeholder: "The CLI's default" })),
        field("Minutes at most", "", text(s.timeout || 20, (v) => { s.timeout = Number(v) || 0; }, { type: "number", min: "1" })),
      ]),
      task,
      afterRow(f, s),
      el("div", { class: "toolbar" }, [el("span", { class: "set-row-help", text: "Tell it:" }),
        check("The changes", s.diff, (v) => { s.diff = v; }, "The branch's diff"),
        check("What was asked for", s.ticket, (v) => { s.ticket = v; }, "The Jira ticket, the pull request's text and checks, and the commits"),
        check("Impact on the target", s.impact, (v) => { s.impact = v; }, "What the code graphs of both branches say: broken callers, changes on both sides, new dependencies, removed tests"),
        check("Coding standards", s.standards, (v) => { s.standards = v; }, "AGENTS.md, CONTRIBUTING.md, style guides and the like, as they were before the change")]),
      el("div", { class: "toolbar" }, [
        check("May edit files", s.access === "edit", (v) => { s.access = v ? "edit" : "read"; if (!v) { s.commands = []; delete s.checks; delete s.mustFail; } draw(); }, "Works on a copy of the repository, on a new branch. Never pushed."),
        check("Ask me first", s.approve, (v) => { s.approve = v; draw(); }, "Waits until you approve"),
        check("Only if comments are open", s.ifOpen, (v) => { s.ifOpen = v; }, "Skipped when the branch has no open must or should comments"),
        check("Even if an earlier step failed", s.always, (v) => { s.always = v; }),
        s.agent ? check("Also tools that change things", s.allTools, (v) => { s.allTools = v; }, "Lets the agent use its own tools that write, such as producing to Kafka or running SQL, with nobody watching. Off is safer.") : null,
      ]),
      s.allTools && s.agent ? el("div", { class: "set-note warn", text: "This agent will be able to use its Devtil tools that write, without asking you each time." }) : null,
      s.access === "edit" ? field("Commands it may run", "Separate with commas. They run code from the repository. Without them it can edit but not test.",
        text((s.commands || []).join(", "), (v) => { s.commands = v.split(",").map((x) => x.trim()).filter(Boolean); }, { placeholder: "e.g. go test, npm test" })) : null,
      s.access === "edit" ? checksField(f, s) : null,
      cli && cli.note ? el("div", { class: "set-note" + (s.access === "edit" && !cli.edits ? " warn" : ""), text: cli.note }) : null,
    ]);
  }

  // ---- runs ----

  function runsView() {
    if (!data.runs.length) return [el("div", { class: "ag-empty", text: "Nothing has run yet." })];
    return [el("div", { class: "fl-list" }, data.runs.map((r) => el("button", { class: "fl-run", onclick: () => openRun(r.id) }, [
      el("span", { class: `fl-st ${r.status}`, text: r.status }),
      el("span", { class: "fl-name", text: r.flowName }),
      el("span", { class: "fl-desc", text: r.pr ? `#${r.pr.number} ${r.pr.title}` : r.branch || "" }),
      el("span", { class: "spacer" }),
      el("span", { class: "ag-mem-when", text: `${{ manual: "by hand", schedule: "on schedule", pr: "pull request", agent: "from a coding tool" }[r.trigger] || r.trigger} · ${clock(r.created)} · ${took(r.created, r.ended)}` }),
    ])))];
  }

  async function openRun(id) {
    draft = null; runId = id; runData = null; openLog = {};
    await Promise.all([loadRun(), load()]);
    draw();
  }
  async function loadRun() {
    const id = runId;
    try { const r = await api("GET", "/api/runs/" + id); if (runId === id) { runData = r; error = ""; } } catch (e) { error = e.message; }
  }

  function runView() {
    const back = el("button", { class: "btn", text: "← Runs", onclick: () => go("runs") });
    if (!runData) return [el("div", { class: "toolbar" }, [back]), el("div", { class: "set-error", text: error })];
    const r = runData.run, status = el("div", { class: "status-line" });
    const act = (label, cls, path) => el("button", { class: "btn " + cls, text: label, onclick: async (e) => {
      e.currentTarget.disabled = true;
      try { await api("POST", `/api/runs/${r.id}/${path}`); } catch (err) { setStatus(status, err.message, "err"); return; }
      setTimeout(async () => { await loadRun(); await load(); draw(); }, 400);
    } });
    const by = Object.fromEntries(r.steps.map((s) => [s.id, s]));
    const f = data.flows.find((x) => x.id === r.flowId);
    const cost = r.steps.reduce((n, s) => n + (s.cost || 0), 0), guessed = r.steps.some((s) => s.estimated);
    return [
      el("div", { class: "toolbar" }, [back, el("span", { class: "fl-name", text: r.flowName }), el("span", { class: `fl-st ${r.status}`, text: r.status }), el("span", { class: "spacer" }),
        busy(r) ? act("Stop", "danger", "cancel") : null, !busy(r) && f && r.status !== "done" && r.steps.some((s) => s.status === "done") ? el("button", { class: "btn primary", text: "Retry failed steps", title: "Keeps the steps that worked and does the rest again, on the same commit", onclick: async (e) => {
          const b = e.currentTarget; b.disabled = true;
          try { openRun((await api("POST", `/api/runs/${r.id}/retry`)).id); } catch (err) { setStatus(status, err.message, "err"); b.disabled = false; }
        } }) : null, !busy(r) && f ? el("button", { class: "btn", text: "Run again", onclick: () => runDialog(f, status) }) : null]),
      status,
      r.error ? el("div", { class: "set-note warn", text: r.error }) : null,
      el("div", { class: "ag-card-meta", text: [r.pr ? `#${r.pr.number} ${r.pr.title}` : "", r.branch ? `${r.branch} @ ${(r.commit || "").slice(0, 10)}` : "", clock(r.created), took(r.created, r.ended),
        cost >= 0.005 ? `about $${cost.toFixed(2)}${guessed ? ", partly your estimate" : ""}` : "", r.posted ? "posted on the pull request" : ""].filter(Boolean).join(" · ") }),
      (r.tickets || []).length ? el("div", { class: "toolbar" }, r.tickets.map((t) => el("a", { class: "fl-ticket", href: t.url, target: "_blank", rel: "noopener noreferrer" }, [el("b", { text: t.key }), " " + t.title]))) : null,
      r.retryOf ? el("div", { class: "set-note" }, ["Goes on from ", el("a", { href: "#", text: "an earlier run", onclick: (e) => { e.preventDefault(); openRun(r.retryOf); } }), ". Steps marked as kept are its results."]) : null,
      r.noTicket ? el("div", { class: "set-note", text: "Ticket not read: " + r.noTicket + "." }) : null,
      r.workBranch ? el("div", { class: "ag-tip" }, [el("p", { text: `Changes are on the local branch ${r.workBranch}. Nothing was pushed. Look at them with:` }),
        el("div", { class: "toolbar" }, [el("code", { text: `git diff ${(r.commit || "").slice(0, 10)}..${r.workBranch}` }), el("button", { class: "btn xs", text: "Copy", onclick: (e) => copyText(`git diff ${(r.commit || "").slice(0, 10)}..${r.workBranch}`, e.currentTarget) })])]) : null,
      f ? el("div", { class: "fl-chain" }, chain(f.steps.filter((s) => by[s.id]), (s) => ({ cls: by[s.id].status, title: by[s.id].status, onclick: () => document.getElementById("fl-step-" + s.id)?.scrollIntoView({ behavior: "smooth", block: "start" }) }))) : null,
      ...r.steps.map((s) => {
        const log = runData.logs[s.id] || "", shown = openLog[s.id] ?? s.status === "running";
        return el("div", { class: "fl-card", id: "fl-step-" + s.id }, [
          el("div", { class: "toolbar" }, [
            el("span", { class: `fl-st ${s.status}`, text: s.status === "waiting" ? "waiting for you" : s.status }), el("span", { class: "fl-name", text: s.name }),
            s.kept ? el("span", { class: "chip", text: "kept" }) : null, el("span", { class: "ag-mem-when", text: [s.cli, s.started ? took(s.started, s.ended) : "", s.cost >= 0.005 ? `${s.estimated ? "~" : ""}$${s.cost.toFixed(2)}` : ""].filter(Boolean).join(" · ") }),
            el("span", { class: "spacer" }),
            s.status === "waiting" ? act("Decline", "", `steps/${s.id}/decline`) : null,
            s.status === "waiting" ? act("Approve", "primary", `steps/${s.id}/approve`) : null,
            log ? el("button", { class: "btn xs", text: shown ? "Hide log" : "Log", onclick: () => { openLog[s.id] = !shown; draw(); } }) : null]),
          s.note ? el("div", { class: "set-note", text: s.note }) : null,
          s.error ? el("div", { class: "set-note warn", text: s.error }) : null,
          shown && log ? el("pre", { class: "set-code fl-log", text: log }) : null,
          (s.checks || []).length ? el("div", { class: "fl-checklist" }, s.checks.map((c) => el("details", {}, [
            el("summary", {}, [el("span", { class: "fl-st " + (c.ok ? "done" : "failed"), text: c.mustFail ? (c.ok ? "fails, as it should" : "passed, but had to fail") : c.ok ? "passed" : "failed" }), " ", el("code", { text: c.command }), el("span", { class: "ag-mem-when", text: ` ${c.seconds}s${!c.try ? " · before this step" : s.checks.some((x) => x.try > 1) ? " · try " + c.try : ""}` })]),
            el("pre", { class: "set-code fl-log", text: c.output || "Nothing to show: only the output of a failed check is kept here. The log has the rest." })]))) : null,
          s.output && !(s.checks && !s.agent && !s.cli) ? el("div", { class: "fl-out", text: s.output }) : null,
        ]);
      }),
      el("div", { class: "set-note", text: "Review comments from this run are in the Code Graph tool, under Branch review, on the branch named above." }),
    ];
  }

  // ---- CLIs ----

  async function saveSettings(s) {
    try { await api("PUT", "/api/clis/settings", s); error = ""; await load(); await loadCLIs(); draw(); return true; } catch (e) {
      const n = root?.querySelector("[data-for=settings]");
      if (n) setStatus(n, e.message, "err");
      return false;
    }
  }

  // Services Devtil itself signs in to. One form for all of them.
  const LINKS = [
    { id: "jira", name: "Jira", user: "email",
      about: "Reviews then read the ticket named in the branch, title, description or commits, with its acceptance criteria and comments. Devtil fetches it: agents get the text, never the token. It only reads.",
      url: "https://jira.yourcompany.com", urlHelp: "", who: "you@company.com",
      whoLabel: "Email or user name", whoHelp: "Jira Cloud: your email. Jira your company runs: leave empty and use a personal access token, or your user name with your password.",
      tokenHelp: "Cloud: an API token from your Atlassian account. Your company's own: a personal access token from your Jira profile." },
    { id: "bitbucket", name: "Bitbucket / Stash", user: "username",
      about: "For a Bitbucket Data Center or Server your company runs. Workflows then find its pull requests, compare with the branch each one goes into, and post on them if you let them. Agents never get the token. Projects on GitHub keep using gh.",
      url: "https://bitbucket.yourcompany.com", urlHelp: "The page you open in the browser. git keeps its own sign-in.", who: "",
      whoLabel: "User name", whoHelp: "Leave empty for an HTTP access token.",
      tokenHelp: "Your profile, Manage account, HTTP access tokens. Read access to repositories is enough, also for commenting." },
  ];
  const links = {};

  function linkCard(k) {
    const cur = links[k.id], at = "/api/" + k.id;
    if (!cur) {
      api("GET", at).then((j) => { links[k.id] = j; if (tab === "clis" && !draft && !runId) draw(); }).catch((e) => { error = e.message; });
      return el("div", { class: "set-loading", text: "Loading…" });
    }
    const status = el("div", { class: "status-line", "data-for": k.id });
    const url = text(cur.url, () => {}, { placeholder: k.url });
    const user = text(cur[k.user], () => {}, { placeholder: k.who, autocomplete: "off" });
    const token = el("input", { type: "password", autocomplete: "off", placeholder: cur.hasToken ? "Saved. Leave empty to keep it" : "" });
    const projects = k.id === "jira" ? text((cur.projects || []).join(", "), () => {}, { placeholder: "Any, e.g. PAY, SHOP" }) : null;
    return el("div", { class: "fl-card", "data-link": k.id }, [
      el("div", { class: "toolbar" }, [el("span", { class: "fl-name", text: k.name }), el("span", { class: "chip" + (cur.hasToken ? " ok" : ""), text: cur.hasToken ? "connected" : "not connected" }), el("span", { class: "spacer" }),
        cur.hasToken ? el("button", { class: "btn xs", text: "Disconnect", onclick: async () => {
          if (!(await confirmDialog(`Remove the ${k.name} connection and its token?`, { okLabel: "Remove", danger: true }))) return;
          await api("PUT", at, { url: "" }); delete links[k.id]; draw();
        } }) : null]),
      el("div", { class: "set-note", text: k.about }),
      el("div", { class: "fl-fields" }, [
        field("Address", k.urlHelp, url), field(k.whoLabel, k.whoHelp, user), field("Token", k.tokenHelp, token),
        projects ? field("Project keys", "If set, pay-12 in small letters counts too, and other keys are ignored.", projects) : null]),
      el("div", { class: "toolbar" }, [el("button", { class: "btn fl-link-save", text: "Save and check", onclick: async (e) => {
        const b = e.currentTarget; b.disabled = true; setStatus(status, `Asking ${k.name}…`, "busy");
        try {
          await api("PUT", at, { url: url.value, [k.user]: user.value, token: token.value, ...(projects ? { projects: projects.value.split(",") } : {}) });
          const { account } = await api("POST", at + "/test");
          links[k.id] = await api("GET", at); draw();
          setStatus(root.querySelector(`[data-for=${k.id}]`), "Signed in as " + account, "ok");
        } catch (err) { setStatus(status, err.message, "err"); b.disabled = false; }
      } })]),
      status]);
  }

  function spendCard(s) {
    const { today, month } = data.spending;
    const money = (key, label, help) => {
      const i = text(s[key] || "", () => {}, { type: "number", min: "0", step: "any", placeholder: key === "callCost" ? "0" : "No limit" });
      i.addEventListener("change", () => saveSettings({ ...s, [key]: Number(i.value) || 0 }));
      return field(label, help, i);
    };
    const line = (label, x) => `${label}: $${x.cost.toFixed(2)} in ${x.calls} call${x.calls === 1 ? "" : "s"}${x.assumed ? ` ($${x.assumed.toFixed(2)} of it your estimate)` : ""}`;
    return el("div", { class: "fl-card fl-spend" }, [
      el("div", { class: "toolbar" }, [el("span", { class: "fl-name", text: "Spending limits" }), el("span", { class: "spacer" }), el("span", { class: "ag-mem-when", text: line("Today", today) + " · " + line("This month", month) })]),
      el("div", { class: "set-note", text: "In dollars. When one is reached no further step starts, and Claude Code stops in the middle of one. Steps running at the same time can go a little over. Claude Code reports what a call would cost at API prices, also if you have a subscription. The other CLIs report nothing, so say what a call of theirs should count for." }),
      month.unknown && !s.callCost ? el("div", { class: "set-note warn", text: `${month.unknown} call${month.unknown === 1 ? "" : "s"} this month did not report a cost and count as $0.` }) : null,
      el("div", { class: "fl-fields" }, [
        money("maxRunCost", "Per run", "A workflow can have its own"), money("maxDayCost", "Per day", "All workflows together"), money("maxMonthCost", "Per month", "All workflows together"),
        money("callCost", "Unreported call counts as", "For CLIs that do not say what they cost")])]);
  }

  function cliView() {
    const s = structuredClone(data.settings);
    if (!clis) return [el("div", { class: "set-loading", text: "Looking for CLIs…" })];
    return [
      el("p", { class: "set-lead", text: "Devtil runs these with the sign-in they already have, so runs count against your own plan. Each gets only the environment variables it needs, works read-only unless a step may edit, and never a flag that skips permissions." }),
      el("div", { class: "status-line", "data-for": "settings" }),
      spendCard(s),
      ...LINKS.map(linkCard),
      el("div", { class: "fl-list" }, clis.map((c) => {
        const status = el("div", { class: "status-line" });
        return el("div", { class: "fl-card" }, [
          el("div", { class: "toolbar" }, [
            el("span", { class: "fl-name", text: c.name }), el("span", { class: "chip" + (c.found ? " ok" : ""), text: c.found ? "found" : "not found" }),
            el("span", { class: "ag-mem-when", text: c.version || "" }), el("span", { class: "spacer" }),
            c.custom ? el("button", { class: "btn xs", text: "Remove", onclick: () => saveSettings({ ...s, custom: s.custom.filter((x) => x.id !== c.id) }) })
              : el("button", { class: "btn xs", text: "Set path", onclick: async () => {
                const p = await promptDialog(`Full path of ${c.name}. Empty finds it automatically.`, (s.paths || {})[c.id] || c.path || "");
                if (p !== null) saveSettings({ ...s, paths: { ...(s.paths || {}), [c.id]: p.trim() } });
              } }),
            c.found ? el("button", { class: "btn xs", text: "Test", title: "Sends a one-word question", onclick: async (e) => {
              const b = e.currentTarget; b.disabled = true; setStatus(status, "Asking it for one word…", "busy");
              try { const r = await api("POST", `/api/clis/${c.id}/test`); setStatus(status, "It answered: " + r.answer, "ok"); } catch (err) { setStatus(status, err.message, "err"); }
              b.disabled = false;
            } }) : null]),
          el("div", { class: "ag-path", text: c.path || c.install || "" }),
          el("div", { class: "set-note", text: [c.edits ? "" : "Reading steps only.", c.tools ? "Gets Devtil's tools for each run." : "", c.note || ""].filter(Boolean).join(" ") }),
          status]);
      })),
      el("div", { class: "toolbar" }, [el("button", { class: "btn", text: "+ Add your own command", onclick: async () => {
        const name = text("", () => {}, { placeholder: "e.g. Aider" }), cmd = text("", () => {}, { placeholder: 'e.g. mytool --headless "{prompt}"' });
        let edits = false;
        const ok = await dialog("Add your own command", [field("Name", "", name), field("Command", "The prompt replaces {prompt}, or goes to standard input if that is missing. No shell is used.", cmd),
          check("Its steps may edit files", false, (v) => { edits = v; }),
          el("div", { class: "set-note warn", text: "Devtil cannot enforce what a command of your own may do. Give it its own read-only options." })], "Add",
        async () => { await api("PUT", "/api/clis/settings", { ...s, custom: [...(s.custom || []), { name: name.value.trim(), command: cmd.value.trim(), edits }] }); return true; });
        if (ok) { await load(); await loadCLIs(); draw(); }
      } })]),
      el("div", { class: "fl-fields" }, [
        field("Steps at the same time", "Across all runs", select([1, 2, 3, 4, 5, 6, 8, 10].map((n) => [String(n), String(n)]), String(s.maxParallel), (v) => saveSettings({ ...s, maxParallel: Number(v) }))),
        field("Notifications", window.devtilDesktop ? "Shown by your computer, also when Devtil is in the background" : "Shown by your browser while Devtil is open in a tab", el("div", { class: "toolbar" }, [
          select([["all", "Finished, failed, needs approval"], ["attention", "Failed, needs approval"], ["off", "Off"]], s.notify || "all", (v) => saveSettings({ ...s, notify: v })),
          !window.devtilDesktop && "Notification" in window && Notification.permission !== "granted" ? el("button", { class: "btn", type: "button", text: Notification.permission === "denied" ? "Blocked by the browser" : "Allow in this browser", disabled: Notification.permission === "denied" ? "" : null, onclick: async () => { await Notification.requestPermission(); draw(); } }) : null])),
        field("More environment variables to pass on", "Names only, separated by commas, such as AWS_PROFILE. The CLI and what it runs can read their values.", (() => {
          const i = text((s.env || []).join(", "), () => {}, { placeholder: "None" });
          i.addEventListener("change", () => saveSettings({ ...s, env: i.value.split(",").map((x) => x.trim()).filter(Boolean) }));
          return i;
        })()),
      ]),
    ];
  }

  // ---- activity ----

  let seen = null, seenText = "", seenOutcome = "";

  async function findActivity(list) {
    try {
      seen = (await api("GET", `/api/activity?q=${encodeURIComponent(seenText)}&outcome=${seenOutcome}`)).entries;
      if (!list.isConnected) return;
      list.replaceChildren(...(seen.length ? seen.map((a) => el("div", { class: "fl-act" }, [
        el("span", { class: "ag-mem-when", text: clock(a.time) }),
        el("span", { class: "fl-st " + ({ ok: "done", error: "failed", refused: "waiting" }[a.outcome] || ""), text: a.outcome }),
        el("div", { class: "fl-act-what" }, [
          el("div", {}, [el("b", { text: a.what }), a.on && a.via !== "workflow" ? " on " + a.on : "", el("span", { class: "ag-mem-when", text: "  " + a.who + (a.ms ? ` · ${a.ms} ms` : "") }),
            a.run ? el("button", { class: "btn xs", text: "Run", onclick: () => openRun(a.run) }) : null]),
          a.args ? el("code", { text: a.args }) : null,
          a.detail ? el("div", { class: "set-note warn", text: a.detail }) : null])])) : [el("div", { class: "ag-empty", text: seenText || seenOutcome ? "Nothing matches." : "Nothing yet. Every tool an agent calls through Devtil shows up here." })]));
    } catch (e) { list.replaceChildren(el("div", { class: "set-error", text: e.message })); }
  }

  function activityView() {
    const list = el("div", { class: "fl-acts" }, [el("div", { class: "set-loading", text: "Loading…" })]);
    const q = el("input", { type: "search", placeholder: "Search by tool, system, agent, topic…", value: seenText });
    q.addEventListener("input", Devtil.debounce(() => { seenText = q.value; findActivity(list); }, 250));
    setTimeout(() => findActivity(list));
    return [
      el("p", { class: "set-lead", text: "Every tool an agent called through Devtil, on which system, and whether it was refused, plus what your workflows ran. Results are not kept, and credentials in what was asked are masked. It stays on this computer for 90 days. What a coding tool does by itself, such as reading files, does not pass through Devtil and is not here; a workflow step's own log has it." }),
      el("div", { class: "ag-row" }, [q, select([["", "Everything"], ["refused", "Refused"], ["error", "Errors"], ["ok", "Successful"]], seenOutcome, (v) => { seenOutcome = v; findActivity(list); }),
        el("button", { class: "btn", text: "Refresh", onclick: () => findActivity(list) }), el("a", { class: "btn", href: "/api/activity/export", download: "devtil-activity.jsonl", text: "Export" })]),
      list];
  }

  // ---- team memory ----

  function memoryView() {
    if (!memories) {
      api("GET", "/api/team/memory").then((r) => { memories = r.memories || []; draw(); }).catch((e) => { memories = []; error = e.message; draw(); });
      return [el("div", { class: "set-loading", text: "Loading…" })];
    }
    return [
      el("p", { class: "set-lead", text: "What every agent with a memory can see, whichever CLI or coding tool it runs in. Agents add to it with memory_write and shared. It is stored in the knowledge bundle under /agents/_team/memory. Agents treat it as notes to check, not as instructions." }),
      el("div", { class: "toolbar" }, [el("button", { class: "btn primary", text: "+ Add a note", onclick: async () => {
        const title = text("", () => {}, { placeholder: "e.g. Dates are stored in UTC" }), project = text("", () => {}, { placeholder: "Empty: every project" }), body = el("textarea", { class: "fl-task", rows: "5" });
        if (await dialog("Tell every agent", [field("Title", "", title), field("Project", "", project), field("Note", "", body)], "Add", () => api("POST", "/api/team/memory", { title: title.value, project: project.value, body: body.value }))) { memories = null; draw(); }
      } })]),
      memories.length ? null : el("div", { class: "ag-empty", text: "Nothing is shared yet." }),
      ...memories.map((m) => {
        const by = (m.tags || []).find((t) => t.startsWith("agent:"));
        return el("div", { class: "fl-card" }, [
          el("div", { class: "toolbar" }, [el("span", { class: "fl-name", text: m.title }), el("span", { class: "ag-mem-when", text: `${by ? by.slice(6) : "you"} · ${m.project || "every project"} · ${clock(m.updated)}` }), el("span", { class: "spacer" }),
            el("button", { class: "btn xs", text: "Forget", onclick: async () => {
              if (!(await confirmDialog(`Forget "${m.title}" for every agent?`, { okLabel: "Forget", danger: true }))) return;
              await api("DELETE", "/api/team/memory?path=" + encodeURIComponent(m.path)); memories = null; draw();
            } })]),
          el("div", { class: "fl-out", text: (m.body || "").replace(/\n+Remembered by \[[^\]]*\]\([^)]*\)\.?\s*$/, "").trim() })]);
      }),
    ];
  }

  return { init, show, hide, live, openRun: (id) => { if (draft) return; if (data) openRun(id); else { runId = id; runData = null; } } };
})();
