// Zero-dependency interactive Blueprint-style Proof Dependency DAG visualizer
// Inspired by Lean 4 Blueprint (Terry Tao's PFR) & Navier-Stokes Lean proof graphs.
(function (global) {
  "use strict";

  const SVG_NS = "http://www.w3.org/2000/svg";
  const IDENT_RE = /[A-Za-z_][A-Za-z0-9_']*/g;

  function shortLabel(decl) {
    const raw = String(decl?.short || decl?.name || "");
    const dot = raw.lastIndexOf(".");
    return dot >= 0 ? raw.slice(dot + 1) : raw;
  }

  function stripLeanComments(src) {
    if (!src) return "";
    // Remove /- ... -/ block comments and -- line comments.
    return src.replace(/\/-[\s\S]*?-\//g, " ").replace(/--[^\n]*/g, " ");
  }

  function tokenizeIdents(text) {
    const set = new Set();
    if (!text) return set;
    const matches = text.match(IDENT_RE);
    if (!matches) return set;
    for (let i = 0; i < matches.length; i++) {
      const tok = matches[i];
      if (tok.length >= 3) set.add(tok);
    }
    return set;
  }

  function declKey(d) {
    return d.id ? String(d.id) : `${d.name || d.short}:${d.line || 0}`;
  }

  function kindCategory(kind) {
    const k = String(kind || "").toLowerCase();
    if (k === "megatheorem" || k === "theorem") return "theorem";
    if (k === "lemma") return "lemma";
    return "def";
  }

  // Extract a focused local dependency DAG around `focusDecl` from a Lean 4 source file
  // and its module declarations.
  function extractModuleProofGraph(sourceText, moduleDecls, focusDecl) {
    if (!Array.isArray(moduleDecls) || moduleDecls.length < 2 || !focusDecl) {
      return null;
    }
    const sorted = moduleDecls
      .filter(d => d && (d.name || d.short))
      .slice()
      .sort((a, b) => (Number(a.line) || 0) - (Number(b.line) || 0));

    const lines = typeof sourceText === "string" && sourceText.length > 0
      ? sourceText.split(/\r?\n/)
      : null;

    const nodesByKey = new Map();
    const shortToKeys = new Map();
    const bodyTokens = new Map();

    for (let i = 0; i < sorted.length; i++) {
      const d = sorted[i];
      const k = declKey(d);
      nodesByKey.set(k, d);
      const s = shortLabel(d);
      if (s.length >= 3) {
        if (!shortToKeys.has(s)) shortToKeys.set(s, []);
        shortToKeys.get(s).push(k);
      }

      let body = `${d.sig || ""} ${d.doc || ""}`;
      if (lines) {
        const startLine = Math.max(0, (Number(d.line) || 1) - 1);
        const nextLine = i + 1 < sorted.length
          ? Math.max(startLine + 1, (Number(sorted[i + 1].line) || lines.length) - 1)
          : Math.min(lines.length, startLine + 140);
        body = stripLeanComments(lines.slice(startLine, Math.min(lines.length, nextLine)).join("\n"));
      }
      bodyTokens.set(k, tokenizeIdents(body));
    }

    // Directed edges: depKey -> userKey (depKey is used in userKey's statement/proof)
    const parents = new Map();  // key -> Set(prereq keys)
    const children = new Map(); // key -> Set(dependent keys)
    for (const k of nodesByKey.keys()) {
      parents.set(k, new Set());
      children.set(k, new Set());
    }

    for (let i = 0; i < sorted.length; i++) {
      const user = sorted[i];
      const uk = declKey(user);
      const uLine = Number(user.line) || 0;
      const toks = bodyTokens.get(uk);
      if (!toks || toks.size === 0) continue;

      for (const tok of toks) {
        const cands = shortToKeys.get(tok);
        if (!cands) continue;
        for (const ck of cands) {
          if (ck === uk) continue;
          const cand = nodesByKey.get(ck);
          const cLine = Number(cand?.line) || 0;
          // In Lean 4, dependencies are declared earlier in the file (unless mutual).
          if (uLine > 0 && cLine > 0 && cLine > uLine) continue;
          parents.get(uk).add(ck);
          children.get(ck).add(uk);
        }
      }
    }

    // Match focusDecl in sorted list
    let focusKey = declKey(focusDecl);
    if (!nodesByKey.has(focusKey)) {
      const match = sorted.find(d => d.name === focusDecl.name || (d.line && d.line === focusDecl.line));
      if (!match) return null;
      focusKey = declKey(match);
    }

    // BFS up to 3 hops upstream (prerequisites) and 2 hops downstream (dependents)
    const keep = new Set([focusKey]);
    const MAX_NODES = 28;

    let frontier = [focusKey];
    for (let depth = 0; depth < 3 && keep.size < MAX_NODES - 6 && frontier.length > 0; depth++) {
      const next = [];
      for (const k of frontier) {
        for (const p of (parents.get(k) || [])) {
          if (!keep.has(p) && keep.size < MAX_NODES - 6) {
            keep.add(p);
            next.push(p);
          }
        }
      }
      frontier = next;
    }

    frontier = [focusKey];
    for (let depth = 0; depth < 2 && keep.size < MAX_NODES && frontier.length > 0; depth++) {
      const next = [];
      for (const k of frontier) {
        for (const c of (children.get(k) || [])) {
          if (!keep.has(c) && keep.size < MAX_NODES) {
            keep.add(c);
            next.push(c);
          }
        }
      }
      frontier = next;
    }

    // If isolated in this file, show nearby siblings for context
    if (keep.size === 1) {
      const idx = sorted.findIndex(d => declKey(d) === focusKey);
      for (let off = -3; off <= 3; off++) {
        const j = idx + off;
        if (j >= 0 && j < sorted.length) keep.add(declKey(sorted[j]));
      }
    }

    const nodes = [];
    const edges = [];
    for (const k of keep) {
      nodes.push({ key: k, decl: nodesByKey.get(k) });
      for (const c of (children.get(k) || [])) {
        if (keep.has(c)) edges.push({ from: k, to: c });
      }
    }

    return {
      nodes,
      edges,
      focusKey,
      totalInFile: sorted.length,
      directDeps: (parents.get(focusKey) || new Set()).size,
      directUsers: (children.get(focusKey) || new Set()).size
    };
  }

  // Extract a paper-level Blueprint Dependency DAG across a paper's Theorem Spine.
  function extractPaperBlueprintGraph(decls) {
    if (!Array.isArray(decls) || decls.length < 2) return null;
    const cap = decls.slice(0, 32);
    const nodesByKey = new Map();
    const shortToKey = new Map();
    for (const d of cap) {
      const k = declKey(d);
      nodesByKey.set(k, d);
      const s = shortLabel(d);
      if (s.length >= 3 && !shortToKey.has(s)) shortToKey.set(s, k);
    }

    const edges = [];
    const edgeSet = new Set();
    for (const user of cap) {
      const uk = declKey(user);
      const toks = tokenizeIdents(`${user.sig || ""} ${user.doc || ""}`);
      for (const tok of toks) {
        const ck = shortToKey.get(tok);
        if (!ck || ck === uk) continue;
        const ek = `${ck}->${uk}`;
        if (!edgeSet.has(ek)) {
          edgeSet.add(ek);
          edges.push({ from: ck, to: uk });
        }
      }
    }

    return {
      nodes: cap.map(d => ({ key: declKey(d), decl: d })),
      edges,
      focusKey: null,
      totalInFile: decls.length,
      directDeps: 0,
      directUsers: 0
    };
  }

  // Topological layering + clean SVG rendering
  function renderBlueprintDAG(containerEl, graph, opts = {}) {
    if (!containerEl || !graph || !graph.nodes || graph.nodes.length === 0) return;
    const { onSelectNode } = opts;

    const nodes = graph.nodes;
    const edges = graph.edges || [];
    const focusKey = graph.focusKey || null;

    const inDeg = new Map();
    const outAdj = new Map();
    const inAdj = new Map();
    for (const n of nodes) {
      inDeg.set(n.key, 0);
      outAdj.set(n.key, []);
      inAdj.set(n.key, []);
    }
    for (const e of edges) {
      if (!inDeg.has(e.from) || !inDeg.has(e.to)) continue;
      outAdj.get(e.from).push(e.to);
      inAdj.get(e.to).push(e.from);
      inDeg.set(e.to, inDeg.get(e.to) + 1);
    }

    // Kahn's topological layering (with fallback by kind/line if any cycle)
    const layerOf = new Map();
    const q = [];
    for (const n of nodes) {
      if (inDeg.get(n.key) === 0) {
        q.push(n.key);
        layerOf.set(n.key, 0);
      }
    }
    let head = 0;
    while (head < q.length) {
      const u = q[head++];
      const lu = layerOf.get(u) || 0;
      for (const v of outAdj.get(u)) {
        const nextL = Math.max(layerOf.get(v) || 0, lu + 1);
        layerOf.set(v, nextL);
        inDeg.set(v, inDeg.get(v) - 1);
        if (inDeg.get(v) === 0) q.push(v);
      }
    }
    // Fallback for any unvisited nodes or completely edgeless graphs: group by kind (def -> lemma -> theorem)
    const hasEdges = edges.length > 0;
    for (const n of nodes) {
      if (!hasEdges) {
        const cat = kindCategory(n.decl.kind);
        layerOf.set(n.key, cat === "def" ? 0 : cat === "lemma" ? 1 : 2);
      } else if (!layerOf.has(n.key)) {
        layerOf.set(n.key, 1);
      }
    }

    const layersMap = new Map();
    for (const n of nodes) {
      const l = layerOf.get(n.key) || 0;
      if (!layersMap.has(l)) layersMap.set(l, []);
      layersMap.get(l).push(n);
    }
    const layerKeys = Array.from(layersMap.keys()).sort((a, b) => a - b);

    // Layout geometry
    const NODE_W = 156;
    const NODE_H = 34;
    const GAP_X = 18;
    const GAP_Y = 58;
    const PAD = 24;

    let maxCols = 1;
    for (const lk of layerKeys) {
      const row = layersMap.get(lk);
      // Cap row width to at most 4 nodes per sub-row to avoid ultra-wide skinny SVGs
      if (row.length > 4) {
        const chunks = [];
        for (let i = 0; i < row.length; i += 4) chunks.push(row.slice(i, i + 4));
        layersMap.set(lk, chunks);
        maxCols = Math.max(maxCols, 4);
      } else {
        layersMap.set(lk, [row]);
        maxCols = Math.max(maxCols, row.length);
      }
    }

    const flatRows = [];
    for (const lk of layerKeys) {
      for (const subRow of layersMap.get(lk)) flatRows.push(subRow);
    }

    const W = Math.max(420, PAD * 2 + maxCols * NODE_W + (maxCols - 1) * GAP_X);
    const H = Math.max(160, PAD * 2 + flatRows.length * NODE_H + (flatRows.length - 1) * GAP_Y);

    const pos = new Map();
    flatRows.forEach((row, rIdx) => {
      const rowW = row.length * NODE_W + (row.length - 1) * GAP_X;
      const startX = (W - rowW) / 2;
      const y = PAD + rIdx * (NODE_H + GAP_Y);
      row.forEach((n, cIdx) => {
        const x = startX + cIdx * (NODE_W + GAP_X);
        pos.set(n.key, { x, y, cx: x + NODE_W / 2, cy: y + NODE_H / 2 });
      });
    });

    containerEl.textContent = "";

    // Toolbar + Legend + Hover readout
    const bar = document.createElement("div");
    bar.className = "bp-toolbar";
    const summary = document.createElement("span");
    summary.className = "bp-summary tabular";
    const edgeWord = edges.length === 1 ? "dependency" : "dependencies";
    summary.textContent = focusKey
      ? `${nodes.length} nodes \u00b7 ${edges.length} ${edgeWord} (${graph.directDeps} prereqs \u00b7 ${graph.directUsers} dependents)`
      : `${nodes.length} declarations \u00b7 ${edges.length} ${edgeWord}`;

    const controls = document.createElement("div");
    controls.className = "bp-controls";
    let zoom = 1;
    const zoomOutBtn = document.createElement("button");
    zoomOutBtn.type = "button";
    zoomOutBtn.className = "tactile-btn tactile-btn--secondary tactile-btn--xs";
    zoomOutBtn.textContent = "\u2212";
    zoomOutBtn.title = "Zoom out";
    const zoomResetBtn = document.createElement("button");
    zoomResetBtn.type = "button";
    zoomResetBtn.className = "tactile-btn tactile-btn--secondary tactile-btn--xs";
    zoomResetBtn.textContent = "Fit";
    const zoomInBtn = document.createElement("button");
    zoomInBtn.type = "button";
    zoomInBtn.className = "tactile-btn tactile-btn--secondary tactile-btn--xs";
    zoomInBtn.textContent = "+";
    zoomInBtn.title = "Zoom in";
    controls.append(zoomOutBtn, zoomResetBtn, zoomInBtn);
    bar.append(summary, controls);

    const hoverBox = document.createElement("div");
    hoverBox.className = "bp-hover-readout";
    hoverBox.textContent = "Hover any node to trace dependencies \u00b7 Click any node to inspect its proof";

    const viewport = document.createElement("div");
    viewport.className = "bp-viewport";

    const svg = document.createElementNS(SVG_NS, "svg");
    svg.setAttribute("viewBox", `0 0 ${W} ${H}`);
    svg.setAttribute("width", String(W));
    svg.setAttribute("height", String(H));
    svg.classList.add("bp-svg");

    // Arrowhead marker
    const defs = document.createElementNS(SVG_NS, "defs");
    const marker = document.createElementNS(SVG_NS, "marker");
    marker.setAttribute("id", "bp-arrow");
    marker.setAttribute("viewBox", "0 0 10 10");
    marker.setAttribute("refX", "9");
    marker.setAttribute("refY", "5");
    marker.setAttribute("markerWidth", "6");
    marker.setAttribute("markerHeight", "6");
    marker.setAttribute("orient", "auto-start-reverse");
    const arrowPath = document.createElementNS(SVG_NS, "path");
    arrowPath.setAttribute("d", "M 0 1.5 L 9 5 L 0 8.5 z");
    arrowPath.setAttribute("fill", "currentColor");
    marker.appendChild(arrowPath);
    defs.appendChild(marker);
    svg.appendChild(defs);

    const edgesLayer = document.createElementNS(SVG_NS, "g");
    const nodesLayer = document.createElementNS(SVG_NS, "g");
    svg.append(edgesLayer, nodesLayer);

    const edgeEls = [];
    for (const e of edges) {
      const p1 = pos.get(e.from);
      const p2 = pos.get(e.to);
      if (!p1 || !p2) continue;
      const x1 = p1.cx;
      const y1 = p1.y + NODE_H;
      const x2 = p2.cx;
      const y2 = p2.y;
      const midY = (y1 + y2) / 2;
      const path = document.createElementNS(SVG_NS, "path");
      path.setAttribute("d", `M ${x1} ${y1} C ${x1} ${midY}, ${x2} ${midY}, ${x2} ${y2}`);
      path.setAttribute("fill", "none");
      path.setAttribute("stroke", "currentColor");
      path.setAttribute("stroke-width", "1.4");
      path.setAttribute("marker-end", "url(#bp-arrow)");
      path.classList.add("bp-edge");
      path.dataset.from = e.from;
      path.dataset.to = e.to;
      edgesLayer.appendChild(path);
      edgeEls.push(path);
    }

    const nodeEls = new Map();
    for (const n of nodes) {
      const p = pos.get(n.key);
      if (!p) continue;
      const cat = kindCategory(n.decl.kind);
      const isFocus = n.key === focusKey;

      const g = document.createElementNS(SVG_NS, "g");
      g.classList.add("bp-node", `bp-node--${cat}`);
      if (isFocus) g.classList.add("bp-node--focus");
      g.style.cursor = "pointer";
      g.setAttribute("tabindex", "0");
      g.setAttribute("role", "button");

      const rx = cat === "def" ? 6 : 17;
      const rect = document.createElementNS(SVG_NS, "rect");
      rect.setAttribute("x", String(p.x));
      rect.setAttribute("y", String(p.y));
      rect.setAttribute("width", String(NODE_W));
      rect.setAttribute("height", String(NODE_H));
      rect.setAttribute("rx", String(rx));
      rect.classList.add("bp-node-box");
      g.appendChild(rect);

      if (cat === "theorem" && !isFocus) {
        const inner = document.createElementNS(SVG_NS, "rect");
        inner.setAttribute("x", String(p.x + 3));
        inner.setAttribute("y", String(p.y + 3));
        inner.setAttribute("width", String(NODE_W - 6));
        inner.setAttribute("height", String(NODE_H - 6));
        inner.setAttribute("rx", String(Math.max(3, rx - 2)));
        inner.setAttribute("fill", "none");
        inner.classList.add("bp-node-inner");
        g.appendChild(inner);
      }

      const rawLbl = shortLabel(n.decl);
      const lbl = rawLbl.length > 20 ? rawLbl.slice(0, 19) + "\u2026" : rawLbl;
      const text = document.createElementNS(SVG_NS, "text");
      text.setAttribute("x", String(p.cx));
      text.setAttribute("y", String(p.cy + 4));
      text.setAttribute("text-anchor", "middle");
      text.setAttribute("font-size", "11");
      text.classList.add("bp-node-label");
      text.textContent = lbl;
      g.appendChild(text);

      const highlightNeighborhood = (active) => {
        if (!active) {
          for (const el of nodeEls.values()) el.classList.remove("is-dim", "is-related");
          for (const el of edgeEls) el.classList.remove("is-dim", "is-active");
          hoverBox.textContent = "Hover any node to trace dependencies \u00b7 Click any node to inspect its proof";
          return;
        }
        const related = new Set([n.key]);
        for (const dep of (inAdj.get(n.key) || [])) related.add(dep);
        for (const usr of (outAdj.get(n.key) || [])) related.add(usr);
        for (const [k, el] of nodeEls.entries()) {
          el.classList.toggle("is-dim", !related.has(k));
          el.classList.toggle("is-related", related.has(k) && k !== n.key);
        }
        for (const el of edgeEls) {
          const hit = el.dataset.from === n.key || el.dataset.to === n.key;
          el.classList.toggle("is-dim", !hit);
          el.classList.toggle("is-active", hit);
        }
        const sigStr = n.decl.sig ? ` \u00b7 ${String(n.decl.sig).slice(0, 90)}` : "";
        hoverBox.textContent = `${String(n.decl.kind || "decl").toUpperCase()} ${n.decl.name || rawLbl}${n.decl.line ? ` (L${n.decl.line})` : ""}${sigStr}`;
      };

      g.addEventListener("mouseenter", () => highlightNeighborhood(true));
      g.addEventListener("mouseleave", () => highlightNeighborhood(false));
      g.addEventListener("focus", () => highlightNeighborhood(true));
      g.addEventListener("blur", () => highlightNeighborhood(false));
      const select = () => {
        if (typeof onSelectNode === "function") onSelectNode(n.decl);
      };
      g.addEventListener("click", select);
      g.addEventListener("keydown", e => {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          select();
        }
      });

      nodesLayer.appendChild(g);
      nodeEls.set(n.key, g);
    }

    const applyZoom = () => {
      svg.style.width = `${Math.round(W * zoom)}px`;
      svg.style.height = `${Math.round(H * zoom)}px`;
    };
    zoomInBtn.addEventListener("click", () => { zoom = Math.min(2.0, zoom + 0.25); applyZoom(); });
    zoomOutBtn.addEventListener("click", () => { zoom = Math.max(0.5, zoom - 0.25); applyZoom(); });
    zoomResetBtn.addEventListener("click", () => { zoom = 1; svg.style.width = "100%"; svg.style.height = "auto"; });

    viewport.appendChild(svg);

    const legend = document.createElement("div");
    legend.className = "bp-legend";
    legend.innerHTML =
      '<span class="bp-leg-item"><span class="bp-leg-swatch bp-leg-swatch--def"></span>Def / Struct</span>' +
      '<span class="bp-leg-item"><span class="bp-leg-swatch bp-leg-swatch--lemma"></span>Lemma</span>' +
      '<span class="bp-leg-item"><span class="bp-leg-swatch bp-leg-swatch--thm"></span>Theorem</span>' +
      '<span class="bp-leg-item"><span class="bp-leg-swatch bp-leg-swatch--focus"></span>Active</span>';

    containerEl.append(bar, hoverBox, viewport, legend);
  }

  global.ProofBlueprintGraph = {
    extractModuleProofGraph,
    extractPaperBlueprintGraph,
    renderBlueprintDAG
  };
})(window);
