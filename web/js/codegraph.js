/* Code Graph: the map of a developer's repositories, per git branch. The same
   graph AI agents plan from over MCP (code_* tools). */
"use strict";

(() => {
  const { registerTool, el, api, copyBtn, setStatus, confirmDialog, promptDialog, debounce } = Devtil;

  const SVG = "http://www.w3.org/2000/svg";
  function svg(tag, attrs = {}, kids = []) {
    const n = document.createElementNS(SVG, tag);
    for (const [k, v] of Object.entries(attrs)) {
      if (k === "text") n.textContent = v; else n.setAttribute(k, v);
    }
    n.append(...kids);
    return n;
  }

  const HUES = ["--cat-formats", "--cat-apis", "--cat-stores", "--cat-infra", "--cat-utils", "--cat-knowledge"];
  const plural = (n, one, many) => `${n.toLocaleString()} ${n === 1 ? one : many || one + "s"}`;
  const short = (s, n) => (s.length <= n ? s : "…" + s.slice(s.length - n + 1));

  /**
   * Layers by dependency depth: whatever is used comes after what uses it. Cycles are cut where a depth-first walk meets them, for the
   * layout only — the edge is still drawn.
   */
  function layout(map, room) {
    const W = 190, H = 40, GX = 80, GY = 14;
    const out = new Map(map.nodes.map((n) => [n.id, []]));
    const inn = new Map(map.nodes.map((n) => [n.id, []]));
    const touched = new Set();
    const state = new Map();
    const fwd = new Map(map.nodes.map((n) => [n.id, []]));
    for (const e of map.edges) {
      out.get(e.from).push(e.to); inn.get(e.to).push(e.from);
      touched.add(e.from); touched.add(e.to);
    }
    const walk = (id) => {
      state.set(id, 1);
      for (const t of out.get(id)) {
        if (state.get(t) === 1) continue; // back edge
        fwd.get(id).push(t);
        if (!state.has(t)) walk(t);
      }
      state.set(id, 2);
    };
    const roots = map.nodes.filter((n) => !inn.get(n.id).length);
    for (const n of roots.concat(map.nodes)) if (!state.has(n.id)) walk(n.id);
    const rank = new Map();
    const depth = (id) => {
      if (rank.has(id)) return rank.get(id);
      rank.set(id, 0);
      const d = fwd.get(id).length ? 1 + Math.max(...fwd.get(id).map(depth)) : 0;
      rank.set(id, d);
      return d;
    };
    map.nodes.forEach((n) => depth(n.id));
    const most = Math.max(0, ...[...touched].map((id) => rank.get(id)));
    const cols = Array.from({ length: most + 1 }, () => []);
    const loose = [];
    for (const n of map.nodes) {
      if (touched.has(n.id)) cols[most - rank.get(n.id)].push(n); else loose.push(n);
    }
    // settle each column near its neighbours, to keep edges from crossing
    const y = new Map();
    cols.forEach((c) => c.forEach((n, i) => y.set(n.id, i - c.length / 2)));
    for (let pass = 0; pass < 6; pass++) {
      for (const c of pass % 2 ? cols : [...cols].reverse()) {
        const want = new Map(c.map((n) => {
          const near = out.get(n.id).concat(inn.get(n.id)).map((id) => y.get(id));
          return [n.id, near.length ? near.reduce((a, b) => a + b, 0) / near.length : y.get(n.id)];
        }));
        c.sort((a, b) => want.get(a.id) - want.get(b.id));
        c.forEach((n, i) => y.set(n.id, i - c.length / 2));
      }
    }
    // Left to right reads best; when that is wider than the pane, the same
    // layers go top to bottom instead.
    const longest = Math.max(1, ...cols.map((c) => c.length));
    const wide = cols.length * (W + GX), stacked = longest * (W + 24);
    const down = wide > room && stacked < wide;
    const pos = new Map(), layer = new Map();
    let h = 0, w = 0;
    cols.forEach((c, ci) => c.forEach((n, i) => {
      const at = i + (longest - c.length) / 2;
      const p = down ? { x: 16 + at * (W + 24), y: 16 + ci * (H + 54) } : { x: 16 + ci * (W + GX), y: 16 + at * (H + GY) };
      pos.set(n.id, p); layer.set(n.id, ci);
      h = Math.max(h, p.y + H); w = Math.max(w, p.x + W);
    }));
    // what depends on nothing and is used by nothing goes underneath
    const across = Math.max(1, Math.floor((Math.max(w, Math.min(room, 900)) - 16) / (W + 14)));
    const top = touched.size ? h + 34 : 16;
    loose.forEach((n, i) => {
      const p = { x: 16 + (i % across) * (W + 14), y: top + Math.floor(i / across) * (H + GY) };
      pos.set(n.id, p);
      h = Math.max(h, p.y + H); w = Math.max(w, p.x + W);
    });
    // An edge that skips layers would run behind the nodes between, so it
    // bows out around them; one that goes back does so on the other side.
    const mid = w / 2;
    const path = (e) => {
      const p = pos.get(e.from), q = pos.get(e.to), span = layer.get(e.to) - layer.get(e.from);
      const back = span <= 0;
      if (down) {
        const x1 = p.x + W / 2, x2 = q.x + W / 2, y1 = back ? p.y : p.y + H, y2 = back ? q.y + H : q.y;
        const side = (x1 + x2) / 2 > mid ? 1 : -1;
        const bow = span > 1 ? side * (W * 0.62 + 14 * span) : back ? -side * W * 0.7 : 0;
        const c = back ? -30 : 30;
        return `M ${x1} ${y1} C ${x1 + bow} ${y1 + c}, ${x2 + bow} ${y2 - c}, ${x2} ${y2}`;
      }
      const y1 = p.y + H / 2, y2 = q.y + H / 2, x1 = back ? p.x : p.x + W, x2 = back ? (span ? q.x + W : q.x) : q.x;
      const bow = span > 1 ? ((y1 + y2) / 2 > h / 2 ? 1 : -1) * (H + 10 * span) : 0;
      const c = back ? -50 : 45;
      return `M ${x1} ${y1} C ${x1 + c} ${y1 + bow}, ${span ? x2 - c : x2 + c} ${y2 + bow}, ${x2} ${y2}`;
    };
    return { pos, path, W, H, w: w + 16, h: h + 16 };
  }

  registerTool({
    type: "codegraph",
    icon: "🗺",
    name: "Code Graph",
    desc: "Map a whole workspace per git branch: modules, symbols and what depends on what. AI agents plan and review from the same graph over MCP.",
    defaults: () => ({ ws: "", branch: "", view: "map", level: "auto", within: "", sel: "", query: "", base: "" }),
    render(root, tab, ctx) {
      const d = tab.data;
      const status = el("div", { class: "status-line dim" });
      const bar = el("div", { class: "toolbar" });
      const views = el("div", { class: "subtabs" });
      const main = el("div", { class: "cg-main" });
      const side = el("div", { class: "cg-side" });
      let list = [];
      let info = null;
      let overview = null;
      let run = 0; // drops answers that arrive after the user has moved on

      const url = (what, extra = {}) => {
        const q = new URLSearchParams(extra);
        if (d.branch) q.set("branch", d.branch);
        return `/api/code/workspaces/${encodeURIComponent(d.ws)}/${what}?${q}`;
      };
      const fail = (e) => setStatus(status, "✗ " + e.message, "err");
      const set = (patch) => { Object.assign(d, patch); ctx.save(); };

      async function load() {
        try {
          list = (await api("GET", "/api/code/workspaces")).workspaces;
        } catch (e) { return fail(e); }
        if (!list.some((w) => w.id === d.ws)) set({ ws: list.length ? list[0].id : "", branch: "", within: "", sel: "" });
        if (!d.ws) return welcome();
        await refresh();
      }

      async function refresh(opts = {}) {
        const mine = ++run;
        setStatus(status, opts.rebuild ? "Reading every file again…" : "Bringing the graph up to date…", "dim");
        try {
          const was = `${d.ws}\n${d.branch}`;
          const gen = await api("POST", url("generate", opts.rebuild ? { rebuild: "1" } : {}));
          const [st, ov] = await Promise.all([
            api("GET", `/api/code/workspaces/${encodeURIComponent(d.ws)}`),
            api("GET", url("overview")),
          ]);
          if (mine !== run || was !== `${d.ws}\n${d.branch}`) return;
          info = st; overview = ov;
          const at = ov.repos.map((r) => r.error ? `${r.repo}: ${r.error}`
            : `${ov.repos.length > 1 ? r.repo + " " : ""}${r.branch}@${r.commit}` +
              (r.uncommittedFiles ? ` + ${plural(r.uncommittedFiles, "uncommitted file")}` : "") + (r.note ? " (checked out)" : ""));
          const did = gen.generated.alreadyCurrent ? "already current" : `${plural(gen.generated.filesRead, "file")} read`;
          setStatus(status, `✓ ${at.slice(0, 4).join(" · ")}${at.length > 4 ? ` · and ${at.length - 4} more` : ""}  ·  ${did}  ·  ${Devtil.fmtBytes(st.storedBytes)} stored`, "ok");
        } catch (e) {
          if (mine !== run) return;
          info = info || await api("GET", `/api/code/workspaces/${encodeURIComponent(d.ws)}`).catch(() => null);
          drawBar();
          main.replaceChildren(el("div", { class: "kg-empty", text: "The graph could not be generated for this branch." }));
          side.replaceChildren();
          return fail(e);
        }
        drawBar(); drawView();
      }

      // ---- adding a workspace ---------------------------------------------
      function addForm(done) {
        const paths = el("textarea", { rows: "3", spellcheck: "false", placeholder: "/Users/you/code/my-project", style: "width:100%;min-height:74px" });
        const name = el("input", { type: "text", placeholder: "Optional", style: "width:100%" });
        const err = el("div", { class: "status-line" });
        const go = el("button", { class: "btn primary", text: "Add and generate", onclick: async () => {
          go.disabled = true;
          setStatus(err, "Looking for repositories…", "dim");
          try {
            const w = await api("POST", "/api/code/workspaces", { name: name.value, paths: paths.value.split("\n") });
            set({ ws: w.id, branch: "", within: "", sel: "", level: "auto", view: "map" });
            if (done) done();
            load();
          } catch (e) { setStatus(err, "✗ " + e.message, "err"); }
          go.disabled = false;
        } });
        return el("div", { class: "cg-form" }, [
          el("div", { class: "field" }, [el("span", { class: "pane-label", text: "Folder (one per line for several)" }), paths]),
          el("div", { class: "set-note", text: "A git repository, or a folder that contains several: each repository and each package inside it becomes part of one map." }),
          el("div", { class: "field" }, [el("span", { class: "pane-label", text: "Name" }), name]),
          el("div", { class: "toolbar" }, [go, done ? el("button", { class: "btn", text: "Cancel", onclick: done }) : null].filter(Boolean)),
          err,
        ]);
      }

      function addDialog() {
        const overlay = el("div", { class: "app-dialog-overlay" });
        const onKey = (e) => { if (e.key === "Escape") close(); };
        const close = () => { overlay.remove(); document.removeEventListener("keydown", onKey); };
        document.addEventListener("keydown", onKey);
        overlay.append(el("div", { class: "app-dialog" }, [el("div", { class: "app-dialog-msg", text: "Add a workspace" }), addForm(close)]));
        overlay.addEventListener("click", (e) => { if (e.target === overlay) close(); });
        document.body.append(overlay);
        overlay.querySelector("textarea").focus();
      }

      function welcome() {
        bar.replaceChildren(); views.replaceChildren(); side.replaceChildren();
        side.style.display = "none";
        setStatus(status, "", "dim");
        main.replaceChildren(el("div", { class: "cg-welcome" }, [
          el("h3", { text: "Map a codebase" }),
          el("p", { text: "Devtil reads the repositories you add and keeps a small graph of their modules, symbols and dependencies for every branch you use. Agents connected over MCP plan and review from it." }),
          el("p", { class: "set-note", text: "Only names, positions and imports are stored, on this machine. Nothing in your repositories is changed, and files git ignores are not read." }),
          addForm(null),
        ]));
      }

      // ---- workspace and branch --------------------------------------------
      function drawBar() {
        const ws = el("select", { title: "Workspace" }, list.map((w) => el("option", { value: w.id, text: w.name })));
        ws.value = d.ws;
        ws.addEventListener("change", () => { set({ ws: ws.value, branch: "", within: "", sel: "", level: "auto", base: "" }); info = null; refresh(); });

        const groups = { here: [], local: [], remote: [] };
        const seen = new Set();
        for (const r of (info && info.repos) || []) {
          for (const b of r.branches) {
            if (seen.has(b.name)) continue;
            seen.add(b.name);
            groups[b.remote ? "remote" : b.worktree ? "here" : "local"].push(b);
          }
        }
        const opt = (b) => el("option", { value: b.name, text: b.name + (b.generatedAt ? (b.stale ? "  ◐" : "  ●") : "") });
        const br = el("select", { class: "cg-branch", title: "● graph stored · ◐ stored, branch has moved since" }, [
          el("option", { value: "", text: "Checked out now" }),
          ...[["Checked out", groups.here], ["Local branches", groups.local], ["Remote branches", groups.remote]]
            .filter(([, l]) => l.length).map(([label, l]) => el("optgroup", { label }, l.map(opt))),
        ]);
        if (d.branch && !seen.has(d.branch)) br.append(el("option", { value: d.branch, text: d.branch }));
        br.value = d.branch;
        br.addEventListener("change", () => { set({ branch: br.value, sel: "" }); refresh(); });

        bar.replaceChildren(
          el("span", { class: "pane-label", text: "Workspace" }), ws,
          el("span", { class: "pane-label", text: "Branch" }), br,
          el("button", { class: "btn primary", text: "↻ Generate", title: "Bring this branch's graph up to date. Only files that changed are read.", onclick: () => refresh() }),
          el("button", { class: "btn", text: "All local branches", title: "Generate a graph for every local branch", onclick: allBranches }),
          el("span", { class: "spacer" }),
          el("button", { class: "btn", text: "+ Add workspace", onclick: addDialog }),
          el("button", { class: "btn", text: "Rebuild", title: "Discard this branch's graph and read every file again", onclick: () => refresh({ rebuild: true }) }),
          el("button", { class: "btn danger", text: "Remove", title: "Forget this workspace and its graphs", onclick: async () => {
            if (!(await confirmDialog("Remove this workspace from Devtil? Its graphs are deleted; the source is not touched.", { okLabel: "Remove", danger: true }))) return;
            try { await api("DELETE", `/api/code/workspaces/${encodeURIComponent(d.ws)}`); } catch (e) { return fail(e); }
            info = overview = null;
            load();
          } }),
        );
        const tabs = [["map", "Map"], ["modules", "Modules"], ["search", "Search"], ["review", "Branch review"]];
        views.replaceChildren(...tabs.map(([id, label]) => el("button", {
          class: d.view === id ? "active" : "", text: label,
          onclick: () => { set({ view: id }); drawBar(); drawView(); },
        })));
      }

      async function allBranches() {
        const names = [...new Set(info.repos.flatMap((r) => r.branches.filter((b) => !b.remote).map((b) => b.name)))];
        const mine = ++run;
        const bad = [];
        for (let i = 0; i < names.length; i++) {
          if (mine !== run) return;
          setStatus(status, `Generating ${names[i]} (${i + 1} of ${names.length})…`, "dim");
          try {
            await api("POST", `/api/code/workspaces/${encodeURIComponent(d.ws)}/generate?branch=${encodeURIComponent(names[i])}`);
          } catch { bad.push(names[i]); }
        }
        await refresh();
        if (bad.length) setStatus(status, `✗ Could not generate: ${bad.join(", ")}`, "err");
      }

      // ---- views -------------------------------------------------------------
      function drawView() {
        side.style.display = d.view === "map" || d.view === "search" ? "" : "none";
        ({ map: drawMap, modules: drawModules, search: drawSearch, review: drawReview }[d.view] || drawMap)();
        if (side.style.display === "") drawSide();
      }

      const fileLink = (p, line, extra) => p.endsWith("/") ? el("div", { class: "cg-link", title: p }, [p, extra ? el("span", { class: "dim", text: "  " + extra }) : ""]) : el("button", {
        class: "cg-link", title: p, onclick: () => { set({ sel: p }); if (d.view !== "map" && d.view !== "search") set({ view: "search" }); drawBar(); drawView(); },
      }, [short(p, 64) + (line ? ":" + line : ""), extra ? el("span", { class: "dim", text: "  " + extra }) : ""]);

      async function drawMap() {
        const mine = run;
        const level = d.level || "auto";
        main.replaceChildren(el("div", { class: "kg-empty", text: "Drawing…" }));
        let res;
        try { res = await api("GET", url("map", { level, within: d.within || "" })); } catch (e) { return fail(e); }
        if (mine !== run || d.view !== "map") return;
        const { map } = res;
        const pick = (id, label) => el("button", { class: map.level === id ? "active" : "", text: label, onclick: () => { set({ level: id }); drawMap(); } });
        const crumbs = el("div", { class: "cg-crumbs" });
        if (d.within) {
          crumbs.append(el("button", { class: "cg-link", text: "Whole workspace", onclick: () => { set({ within: "", level: "auto" }); drawMap(); } }));
          let acc = "";
          for (const part of d.within.split("/")) {
            acc = acc ? acc + "/" + part : part;
            const to = acc;
            crumbs.append(" / ", el("button", { class: "cg-link", text: part, onclick: () => { set({ within: to }); drawMap(); } }));
          }
        }
        const box = el("div", { class: "cg-canvas" });
        main.replaceChildren(el("div", { class: "toolbar" }, [
          el("div", { class: "subtabs" }, [pick("module", "Modules"), pick("folder", "Folders"), pick("file", "Files")]),
          crumbs, el("span", { class: "spacer" }),
          el("span", { class: "set-note", text: `${plural(map.nodes.length, "node")}, ${plural(map.edges.length, "dependency", "dependencies")}` + (map.notShown ? ` · ${map.notShown} less connected not shown` : "") }),
          copyBtn(() => res.mermaid, "Copy as Mermaid"),
        ]), box);
        if (!map.nodes.length) {
          box.append(el("div", { class: "kg-empty", text: "No source files here that Devtil can read." }));
          return;
        }
        const L = layout(map, box.clientWidth - 40);
        // shrink a wide map to fit, down to where the labels stop being readable
        const fit = Math.max(0.7, Math.min(1, (box.clientWidth - 4) / L.w));
        const g = svg("svg", { width: L.w * fit, height: L.h * fit, viewBox: `0 0 ${L.w} ${L.h}`, class: "cg-svg", role: "img", "aria-label": "Dependency map" });
        g.append(svg("defs", {}, [svg("marker", { id: "cg-arrow", viewBox: "0 0 10 10", refX: "9", refY: "5", markerWidth: "6", markerHeight: "6", orient: "auto" },
          [svg("path", { d: "M 0 0 L 10 5 L 0 10 z", class: "kg-arrow-head" })])]));
        const edges = [];
        for (const e of map.edges) {
          const path = svg("path", {
            d: L.path(e),
            class: "cg-edge", "stroke-width": Math.min(4, 1 + Math.log2(e.weight) / 2), "marker-end": "url(#cg-arrow)",
          }, [svg("title", { text: `${e.from} uses ${e.to} (${plural(e.weight, "file")})` })]);
          edges.push([e, path]);
          g.append(path);
        }
        const hues = new Map();
        const els = new Map();
        for (const n of map.nodes) {
          if (!hues.has(n.module)) hues.set(n.module, HUES[hues.size % HUES.length]);
          const p = L.pos.get(n.id);
          const label = map.level === "module" ? n.name : n.id === "." ? n.name : short(d.within && n.id.startsWith(d.within + "/") ? n.id.slice(d.within.length + 1) : n.id, 26);
          const node = svg("g", { class: "cg-node" + (d.sel === n.id ? " active" : ""), transform: `translate(${p.x} ${p.y})`, tabindex: "0", role: "button", "aria-label": n.id }, [
            svg("rect", { width: L.W, height: L.H, rx: 8 }),
            svg("rect", { x: 0, y: 8, width: 3, height: L.H - 16, rx: 1.5, class: "cg-stripe", style: `fill:var(${hues.get(n.module)})` }),
            svg("text", { x: 13, y: 17, class: "cg-name", text: short(label, 27) }),
            svg("text", { x: 13, y: 31, class: "cg-sub", text: map.level === "file" ? plural(n.lines, "line") : `${plural(n.files, "file")} · ${plural(n.lines, "line")}` }),
            svg("title", { text: n.id }),
          ]);
          const light = (on) => {
            const near = new Set([n.id]);
            for (const [e] of edges) { if (e.from === n.id) near.add(e.to); if (e.to === n.id) near.add(e.from); }
            for (const [id, x] of els) x.classList.toggle("dim", on && !near.has(id));
            for (const [e, x] of edges) { const hot = e.from === n.id || e.to === n.id; x.classList.toggle("dim", on && !hot); x.classList.toggle("hot", on && hot); }
          };
          const choose = () => {
            set({ sel: n.id });
            for (const [id, x] of els) x.classList.toggle("active", id === n.id);
            drawSide(map);
          };
          node.addEventListener("mouseenter", () => light(true));
          node.addEventListener("mouseleave", () => light(false));
          node.addEventListener("click", choose);
          node.addEventListener("keydown", (e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); choose(); } });
          els.set(n.id, node);
          g.append(node);
        }
        box.append(g);
        drawSide(map);
      }

      const section = (title, kids) => kids.length ? [el("div", { class: "pane-label", text: title }), ...kids] : [];
      const more = (items, n, make) => {
        const nodes = items.slice(0, n).map(make);
        if (items.length > n) nodes.push(el("div", { class: "set-note", text: `and ${items.length - n} more` }));
        return nodes;
      };

      async function drawSide(map) {
        const id = d.sel;
        const node = map && map.nodes.find((n) => n.id === id);
        if (!id || (map && !node)) {
          const k = (overview && overview.keyFiles) || [];
          side.replaceChildren(
            el("div", { class: "set-note", text: "Select something to see what it uses and what uses it." }),
            ...section("Most depended on", more(k, 15, (f) => fileLink(f.path, 0, plural(f.usedByFiles, "file")))));
          return;
        }
        if (map && map.level !== "file") {
          const uses = map.edges.filter((e) => e.from === id), by = map.edges.filter((e) => e.to === id);
          const go = (to) => el("button", { class: "cg-link", text: to === "." ? map.nodes.find((n) => n.id === to).name : to, onclick: () => { set({ sel: to }); drawMap(); } });
          const mod = map.level === "module" && overview.modules.find((m) => m.id === id);
          side.replaceChildren(
            el("div", { class: "cg-title", text: node.name }),
            el("div", { class: "set-note mono", text: id }),
            mod && mod.description ? el("p", { text: mod.description }) : "",
            el("div", { class: "toolbar" }, [
              map.level === "module" ? el("button", { class: "btn", text: "Open folders", onclick: () => { set({ within: id === "." ? "" : id, level: "folder", sel: "" }); drawMap(); } }) : "",
              el("button", { class: "btn", text: "Open files", onclick: () => { set({ within: id === "." ? "" : id, level: "file", sel: "" }); drawMap(); } }),
            ]),
            ...section(`Uses (${uses.length})`, uses.map((e) => go(e.to))),
            ...section(`Used by (${by.length})`, by.map((e) => go(e.from))));
          return;
        }
        side.replaceChildren(el("div", { class: "kg-empty", text: "Loading…" }));
        let f, im;
        try {
          [f, im] = await Promise.all([api("GET", url("file", { path: id })), api("GET", url("impact", { path: id, depth: "3" }))]);
        } catch (e) {
          if (d.sel === id) side.replaceChildren(el("div", { class: "kg-empty", text: e.message }));
          return;
        }
        if (d.sel !== id) return;
        side.replaceChildren(
          el("div", { class: "cg-title", text: f.path.split("/").pop() }),
          el("div", { class: "set-note mono", text: f.path }),
          el("div", { class: "set-note", text: `${f.language} · ${plural(f.lines, "line")} · a change could affect ${plural(im.totalFiles, "file")}, ${plural(im.tests.length, "test file")}` }),
          ...section(`Defines (${f.symbols.length})`, more(f.symbols, 60, (s) => el("button", {
            class: "cg-link", title: (s.signature || s.name) + "\nFind uses", onclick: () => uses(s),
          }, [el("span", { class: "cg-kind", text: s.kind }), (s.in ? s.in + "." : "") + s.name, el("span", { class: "dim", text: "  :" + s.line })]))),
          ...section(`Imported by (${f.importedBy.length})`, more(f.importedBy, 40, (p) => fileLink(p))),
          ...section(`Imports (${f.imports.length})`, more(f.imports, 40, (p) => fileLink(p))),
          ...section("Packages", (f.externalPackages || []).length ? [el("div", { class: "set-note", text: f.externalPackages.join(", ") })] : []),
          ...section("Tests that reach it", more(im.tests, 20, (p) => fileLink(p))));
      }

      async function uses(s) {
        side.replaceChildren(el("div", { class: "kg-empty", text: "Searching the branch…" }));
        let r;
        try { r = await api("GET", url("references", { symbol: s.name })); } catch (e) { return fail(e); }
        side.replaceChildren(
          el("button", { class: "btn", text: "← Back", onclick: () => drawView() }),
          el("div", { class: "cg-title", text: s.name }),
          el("div", { class: "set-note", text: r.note }),
          ...section("Defined in", r.definitions.map((x) => fileLink(x.path, x.line, x.kind))),
          ...section(`Used in (${r.totalUses})`, more(r.uses, 200, (x) => fileLink(x.path, x.line, x.in || ""))));
      }

      function drawModules() {
        const o = overview;
        const stat = (label, v, sub) => el("div", { class: "stat" }, [el("span", { class: "stat-label", text: label }), el("span", { class: "stat-value", text: v.toLocaleString() }), el("span", { class: "stat-sub", text: sub })]);
        const chips = (label, l) => (l || []).length ? el("div", { class: "cg-chips" }, [el("span", { class: "pane-label", text: label }), ...l.slice(0, 12).map((x) => el("span", { class: "chip", text: `${x.name} ${x.count}` }))]) : "";
        main.replaceChildren(el("div", { class: "cg-scroll" }, [
          el("div", { class: "stat-row" }, [
            stat("Modules", o.modules.length, "on this branch"), stat("Source files", o.files, o.languages.slice(0, 3).map((l) => l.name).join(" · ")),
            stat("Lines", o.lines, "including tests"), stat("Symbols", o.symbols, "functions, types, tables"),
          ]),
          ...o.modules.map((m) => el("div", { class: "cg-card" }, [
            el("div", { class: "toolbar" }, [
              el("span", { class: "cg-title", text: m.name }), el("span", { class: "chip", text: m.kind }),
              el("span", { class: "set-note", text: `${m.id} · ${plural(m.files, "file")} · ${plural(m.testFiles, "test")} · ${plural(m.lines, "line")}` }),
              el("span", { class: "spacer" }),
              el("button", { class: "btn", text: "Open in map", onclick: () => { set({ view: "map", within: m.id === "." ? "" : m.id, level: "folder", sel: "" }); drawBar(); drawView(); } }),
            ]),
            m.description ? el("p", { text: m.description }) : "",
            chips("Depends on", m.dependsOn), chips("Used by", m.usedBy), chips("Packages", m.externalPackages),
            (m.entryPoints || []).length ? el("div", { class: "cg-chips" }, [el("span", { class: "pane-label", text: "Starts at" }), ...m.entryPoints.map((p) => fileLink(p))]) : "",
          ])),
        ]));
      }

      function drawSearch() {
        const input = el("input", { type: "search", value: d.query || "", placeholder: "Function, type, table or file name…", style: "flex:1" });
        const out = el("div", { class: "cg-scroll" });
        const go = async () => {
          const q = input.value.trim();
          set({ query: q });
          if (!q) { out.replaceChildren(el("div", { class: "kg-empty", text: "Every word has to match, in the name or its path: “order save”." })); return; }
          let r;
          try { r = await api("GET", url("search", { q })); } catch (e) { return fail(e); }
          if (d.query !== q) return;
          out.replaceChildren(...(r.results.length ? r.results.map((h) => el("button", {
            class: "cg-hit" + (h.path === d.sel ? " active" : ""), onclick: (e) => {
              set({ sel: h.path });
              out.querySelectorAll(".active").forEach((x) => x.classList.remove("active"));
              e.currentTarget.classList.add("active");
              drawSide();
            },
          }, [
            el("span", { class: "cg-kind", text: h.kind }),
            el("span", { class: "cg-hit-name", text: (h.in ? h.in + "." : "") + h.name }),
            el("span", { class: "dim mono", text: h.path + (h.line ? ":" + h.line : "") }),
          ])) : [el("div", { class: "kg-empty", text: "Nothing by that name on this branch." })]),
          r.total > r.results.length ? el("div", { class: "set-note", text: `${r.total - r.results.length} more — add a word to narrow it down` }) : "");
        };
        input.addEventListener("input", debounce(go, 200));
        main.replaceChildren(el("div", { class: "toolbar" }, [input]), out);
        go();
      }

      // ---- review comments ---------------------------------------------------
      let showClosed = false;

      async function addComment(path) {
        const text = await promptDialog(`Comment on ${path}. Start with a line number to pin it, e.g. "42: retries never stop".`, "");
        if (!text || !text.trim()) return;
        const m = text.trim().match(/^(\d+)\s*:\s*([\s\S]+)$/);
        try {
          await api("POST", url("comments"), { path, line: m ? Number(m[1]) : 0, severity: "should", title: m ? m[2] : text.trim() });
          drawReview();
        } catch (e) { fail(e); }
      }

      const asMarkdown = (list) => list.map((c) =>
        `- **${c.severity}** \`${c.path}${c.line ? ":" + c.line : ""}\` ${c.title}` + (c.body ? `\n  ${c.body.replace(/\n/g, "\n  ")}` : "") +
        (c.suggestion ? `\n\n  \`\`\`\n  ${c.suggestion.replace(/\n/g, "\n  ")}\n  \`\`\`` : "") + `\n  — ${c.author}`).join("\n");

      async function commentsBox() {
        let r;
        try { r = await api("GET", url("comments")); } catch (e) { return el("div", { class: "kg-empty", text: e.message }); }
        const open = r.comments.filter((c) => c.status === "open"), closed = r.comments.length - open.length;
        const act = (c, status, label, ask) => el("button", { class: "btn", text: label, onclick: async () => {
          let note = "";
          if (ask) {
            note = await promptDialog("Why? Agents see this and will not raise it again.", "");
            if (note === null || note === undefined) return;
          }
          try {
            await api("PUT", `/api/code/workspaces/${encodeURIComponent(d.ws)}/comments/${c.id}`, { status, note });
            drawReview();
          } catch (e) { fail(e); }
        } });
        const card = (c) => el("div", { class: `cg-comment ${c.severity} ${c.status}` }, [
          el("div", { class: "toolbar" }, [
            el("span", { class: "cg-sev", text: c.severity }),
            el("span", { class: "cg-comment-title", text: c.title }),
            c.outdated ? el("span", { class: "chip", title: "The line this was about has changed or is gone", text: "outdated" }) : "",
            el("span", { class: "spacer" }),
            ...(c.status === "open" ? [act(c, "resolved", "Resolve"), act(c, "dismissed", "Dismiss", true)] : [act(c, "open", "Reopen")]),
          ]),
          el("div", { class: "set-note" }, [fileLink(c.path, c.line, c.in || ""), `  ·  ${c.author}`]),
          c.body ? el("p", { text: c.body }) : "",
          c.suggestion ? el("pre", { class: "set-code", text: c.suggestion }) : "",
          c.status !== "open" ? el("div", { class: "set-note", text: `${c.status} by ${c.closedBy}${c.note ? ": " + c.note : ""}` }) : "",
        ]);
        const box = el("div", { class: "cg-comments" });
        const draw = () => box.replaceChildren(
          el("div", { class: "toolbar" }, [
            el("span", { class: "pane-label", text: `Comments (${open.length} open)` }), el("span", { class: "spacer" }),
            closed ? el("button", { class: "btn", text: showClosed ? "Hide closed" : `Show ${closed} closed`, onclick: () => { showClosed = !showClosed; draw(); } }) : "",
            open.length ? copyBtn(() => asMarkdown(open), "Copy as Markdown") : "",
          ]),
          ...(showClosed ? r.comments : open).map(card),
          r.comments.length ? "" : el("div", { class: "set-note", text: "None yet. Run a reviewer from the Agents space in your coding tool and its comments appear here, or add one next to a file below." }));
        draw();
        return box;
      }

      async function drawReview() {
        const mine = run;
        main.replaceChildren(el("div", { class: "kg-empty", text: "Comparing…" }));
        const names = [...new Set(info.repos.flatMap((r) => r.branches.map((b) => b.name)))];
        const base = el("select", {}, [el("option", { value: "", text: "Main branch" }), ...names.map((n) => el("option", { value: n, text: n }))]);
        base.value = names.includes(d.base) ? d.base : "";
        base.addEventListener("change", () => { set({ base: base.value }); drawReview(); });
        const head = el("div", { class: "toolbar" }, [el("span", { class: "pane-label", text: "Compared with" }), base]);
        let r;
        try { r = await api("GET", url("review", { base: base.value })); } catch (e) {
          if (mine === run && d.view === "review") main.replaceChildren(head, el("div", { class: "kg-empty", text: e.message }));
          return;
        }
        const talk = await commentsBox();
        if (mine !== run || d.view !== "review") return;
        head.append(el("span", { class: "set-note", text: r.compared.map((c) => `${c.branch} since it left ${c.base} at ${c.mergeBase}`).join(" · ") }));
        if (!r.filesChanged) {
          main.replaceChildren(head, el("div", { class: "cg-scroll" }, [el("div", { class: "kg-empty", text: "This branch has no changes of its own." }), talk]));
          return;
        }
        const names2 = (label, l, cls) => (l || []).length ? el("div", { class: "cg-syms " + cls }, [el("span", { class: "cg-kind", text: label }), l.join(", ")]) : "";
        main.replaceChildren(head, el("div", { class: "cg-scroll" }, [
          el("p", { text: `${plural(r.filesChanged, "file")} changed, +${r.linesAdded} −${r.linesRemoved}. Affects ${plural(r.unchangedFilesAffectedTotal, "unchanged file")}.` }),
          talk,
          ...section("Look closer at", r.lookCloserAt.map((a) => el("div", { class: "cg-attn " + a.kind }, [
            el("span", { class: "mono", text: (a.path || "") + (a.line ? ":" + a.line : "") }), el("span", { text: a.detail }),
            a.where ? el("span", { class: "dim mono", text: a.where.join("  ") }) : "",
          ]))),
          el("div", { class: "pane-label", text: "Read in this order" }),
          ...r.readInThisOrder.map((s, i) => el("details", { class: "cg-card", ...(s.supporting ? {} : { open: "" }) }, [
            el("summary", { text: `${i + 1}. ${s.title} — ${plural(s.files.length, "file")}` }),
            ...s.files.map((f) => el("div", { class: "cg-change" }, [
              el("div", { class: "toolbar" }, [
                f.status === "deleted" ? el("span", { class: "mono", text: f.path }) : fileLink(f.path),
                el("span", { class: "chip", text: f.status }), el("span", { class: "set-note", text: `+${f.added} −${f.removed}` + (f.usedByFiles ? ` · used by ${plural(f.usedByFiles, "file")}` : "") }),
                f.status === "deleted" ? "" : el("button", { class: "cg-link dim", text: "+ comment", onclick: () => addComment(f.path) }),
              ]),
              names2("new", f.newSymbols, "add"), names2("changed", f.changedSymbols, "chg"), names2("removed", f.removedSymbols, "del"),
            ])),
          ])),
          ...section("Tests to run", more(r.testsToRun, 60, (p) => fileLink(p))),
          ...(r.notes || []).map((n) => el("div", { class: "set-note", text: n })),
        ]));
      }

      root.append(bar, status, views, el("div", { class: "cg-layout" }, [main, side]));
      load();
    },
  });
})();
