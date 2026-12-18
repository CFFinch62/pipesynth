// PipeSynth workbench page. The server compiles and runs; this file draws.

const token = new URLSearchParams(location.search).get("token") || "";
const $ = (id) => document.getElementById(id);
const SVG = "http://www.w3.org/2000/svg";
const SINK = "\u0000output"; // id of the drawn output, which no node can have

const ui = {
  source: $("source"), highlight: $("highlight"), gutter: $("gutter"), complete: $("complete"),
  problems: $("problems"), sample: $("sample"), sampleSize: $("sample-size"), sampleFile: $("sample-file"),
  graph: $("graph"), svg: $("svg"), inspector: $("inspector"), inspectTitle: $("inspect-title"),
  status: $("status"), fileName: $("file-name"), dirty: $("dirty"),
};

const state = {
  functions: new Map(),
  path: "",
  saved: "",            // source as last saved
  result: null,         // last compile result
  good: null,           // last result that compiled, which the graph shows
  goodSource: "",       // the source of that result; probes run it
  layout: null,
  selected: null,       // {from, to} of the selected pipe
  probes: new Map(),    // node id -> probe result for the current source and sample
  generation: 0,        // changes with the source or sample, so late answers are dropped
  compileSeq: 0,
};

// ---------- server ----------

async function api(name, body) {
  const init = { headers: { "X-Workbench-Token": token } };
  if (body !== undefined) {
    init.method = "POST";
    init.headers["Content-Type"] = "application/json";
    init.body = JSON.stringify(body);
  }
  const res = await fetch("/api/" + name, init);
  const text = await res.text();
  let data;
  try { data = JSON.parse(text); } catch { data = { error: text.trim() || res.statusText }; }
  if (!res.ok) throw new Error(data.error || res.statusText);
  return data;
}

// ---------- helpers ----------

const escapeHTML = (s) => s.replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]);

function el(tag, attrs = {}, ...children) {
  const node = tag.startsWith("svg:") ? document.createElementNS(SVG, tag.slice(4)) : document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === "class") node.setAttribute("class", v);
    else if (k.startsWith("on")) node.addEventListener(k.slice(2), v);
    else node.setAttribute(k, v);
  }
  for (const c of children) if (c != null) node.append(c);
  return node;
}

function bytes(n) {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KiB`;
  return `${(n / 1024 / 1024).toFixed(1)} MiB`;
}

const plural = (n, word) => `${n.toLocaleString()} ${word}${n === 1 ? "" : "s"}`;

function setStatus(text, kind = "") {
  ui.status.textContent = text;
  ui.status.className = "status " + kind;
}

function debounce(fn, ms) {
  let t;
  return (...a) => { clearTimeout(t); t = setTimeout(() => fn(...a), ms); };
}

// ---------- editor ----------

const KEYWORDS = new Set(["stream", "emit", "true", "false", "stdout"]); // emit is syntax, not a function

// highlightLines returns one HTML string per source line.
function highlightLines(src) {
  const out = [];
  let line = "";
  let i = 0;
  const span = (cls, text) => { line += `<span class="${cls}">${escapeHTML(text)}</span>`; };
  while (i < src.length) {
    const c = src[i];
    if (c === "\n") { out.push(line); line = ""; i++; continue; }
    if (c === "#") {
      const end = src.indexOf("\n", i);
      const j = end < 0 ? src.length : end;
      span("t-com", src.slice(i, j)); i = j; continue;
    }
    if (c === '"' || c === "/") {
      let j = i + 1;
      while (j < src.length && src[j] !== c && src[j] !== "\n") j += src[j] === "\\" && src[j + 1] !== "\n" ? 2 : 1;
      if (src[j] === c) j++;
      if (c === "/" && src[j] === "i") j++;
      span(c === '"' ? "t-str" : "t-re", src.slice(i, j)); i = j; continue;
    }
    if (/[0-9]/.test(c)) {
      const m = /^[0-9]+(\.[0-9]+)?/.exec(src.slice(i));
      span("t-num", m[0]); i += m[0].length; continue;
    }
    if (/[A-Za-z_@]/.test(c)) {
      const m = /^@?[A-Za-z_][A-Za-z0-9_]*/.exec(src.slice(i));
      if (!m) { line += escapeHTML(c); i++; continue; }
      const word = m[0];
      const after = src.slice(i + word.length).match(/^[ \t]*(.)/);
      let cls = "";
      if (word.startsWith("@") || KEYWORDS.has(word)) cls = "t-kw";
      else if (after && after[1] === "(") cls = state.functions.has(word) || state.functions.size === 0 ? "t-fn" : "t-unknown";
      else if (after && after[1] === "=" && src[i + word.length + after[0].length] !== "=") cls = "t-param";
      if (cls) span(cls, word); else line += escapeHTML(word);
      i += word.length; continue;
    }
    if (c === "|") { span("t-pipe", c); i++; continue; }
    line += escapeHTML(c); i++;
  }
  out.push(line);
  return out;
}

function renderEditor() {
  const src = ui.source.value;
  const lines = highlightLines(src);
  const errLines = new Set((state.result?.errors || []).map((e) => e.line));
  const caretLine = lineOf(src, ui.source.selectionStart);
  const selLines = selectedLines();
  ui.highlight.innerHTML = lines.map((html, i) => {
    const cls = errLines.has(i + 1) ? " err" : selLines.has(i + 1) ? " sel" : "";
    return `<span class="line${cls}">${html || " "}</span>`;
  }).join("");
  ui.gutter.innerHTML = lines.map((_, i) => {
    const cls = errLines.has(i + 1) ? "err" : i + 1 === caretLine ? "at" : "";
    return `<div class="${cls}">${i + 1}</div>`;
  }).join("") + "<div>&nbsp;</div>";
  syncScroll();
}

function selectedLines() {
  const lines = new Set();
  const sel = state.selected;
  if (!sel || !state.good) return lines;
  const ids = sel.kind === "pipe" ? [sel.from, sel.to] : [sel.id];
  for (const n of state.good.nodes) if (ids.includes(n.id) && n.line) lines.add(n.line);
  return lines;
}

const lineOf = (src, offset) => src.slice(0, offset).split("\n").length;

function syncScroll() {
  ui.highlight.scrollTop = ui.source.scrollTop;
  ui.highlight.scrollLeft = ui.source.scrollLeft;
  ui.gutter.scrollTop = ui.source.scrollTop;
}

function moveCaret(line, col) {
  const lines = ui.source.value.split("\n");
  let offset = 0;
  for (let i = 0; i < line - 1 && i < lines.length; i++) offset += lines[i].length + 1;
  offset += Math.max(0, col - 1);
  ui.source.focus();
  ui.source.setSelectionRange(offset, offset);
  const lh = parseFloat(getComputedStyle(ui.source).lineHeight);
  const top = (line - 1) * lh;
  if (top < ui.source.scrollTop || top > ui.source.scrollTop + ui.source.clientHeight - 2 * lh) {
    ui.source.scrollTop = Math.max(0, top - ui.source.clientHeight / 3);
  }
  renderEditor();
  markCaretNodes();
}

function insertText(text) {
  // execCommand keeps the browser's undo history; setRangeText is the fallback.
  if (!document.execCommand("insertText", false, text)) {
    const { selectionStart: a, selectionEnd: b } = ui.source;
    ui.source.setRangeText(text, a, b, "end");
    ui.source.dispatchEvent(new Event("input"));
  }
}

// ---------- completion ----------

const completion = { items: [], active: 0, start: 0 };

function charWidth() {
  const probe = el("span", {}, "M".repeat(20));
  probe.style.font = getComputedStyle(ui.source).font;
  probe.style.position = "absolute";
  probe.style.visibility = "hidden";
  document.body.append(probe);
  const w = probe.getBoundingClientRect().width / 20;
  probe.remove();
  return w;
}

function updateCompletion() {
  const src = ui.source.value;
  const caret = ui.source.selectionStart;
  const before = src.slice(0, caret);
  const lineStart = before.lastIndexOf("\n") + 1;
  const lineText = before.slice(lineStart);
  const m = /(^|[\s|(,])([A-Za-z_][A-Za-z0-9_]*)$/.exec(lineText);
  const quotes = (lineText.match(/"/g) || []).length;
  if (!m || lineText.includes("#") || quotes % 2 === 1 || ui.source.selectionEnd !== caret || /^[A-Za-z0-9_(]/.test(src.slice(caret))) {
    return hideCompletion();
  }
  const prefix = m[2];
  const items = [...state.functions.values()].filter((f) => f.name.startsWith(prefix) && f.name !== prefix).slice(0, 8);
  if (items.length === 0) return hideCompletion();
  completion.items = items;
  completion.active = 0;
  completion.start = caret - prefix.length;
  ui.complete.replaceChildren(...items.map((f, i) => el("li", {
    role: "option",
    class: i === 0 ? "active" : "",
    onmousedown: (e) => { e.preventDefault(); acceptCompletion(i); },
  }, el("div", { class: "sig" }, f.signature), el("div", { class: "desc" }, f.description))));
  const lh = parseFloat(getComputedStyle(ui.source).lineHeight);
  const line = lineOf(src, caret) - 1;
  const col = caret - lineStart;
  const top = 10 + (line + 1) * lh - ui.source.scrollTop + 4;
  const left = ui.gutter.offsetWidth + 12 + (col - prefix.length) * charWidth() - ui.source.scrollLeft;
  const editor = $("editor");
  ui.complete.style.top = `${Math.min(top, editor.clientHeight - 40)}px`;
  ui.complete.style.left = `${Math.max(4, Math.min(left, editor.clientWidth - 390))}px`;
  ui.complete.hidden = false;
}

function hideCompletion() {
  ui.complete.hidden = true;
  completion.items = [];
}

function acceptCompletion(i) {
  const f = completion.items[i];
  if (!f) return;
  ui.source.setSelectionRange(completion.start, ui.source.selectionStart);
  hideCompletion();
  insertText(f.params.length === 0 && f.streams <= 1 ? `${f.name}()` : `${f.name}(`);
}

function moveCompletion(step) {
  const n = completion.items.length;
  completion.active = (completion.active + step + n) % n;
  [...ui.complete.children].forEach((li, i) => li.classList.toggle("active", i === completion.active));
  ui.complete.children[completion.active].scrollIntoView({ block: "nearest" });
}

// ---------- compiling ----------

async function compile() {
  const source = ui.source.value;
  if (source === state.compiledSource) return; // an edit from the graph compiles at once
  state.compiledSource = source;
  const seq = ++state.compileSeq;
  let result;
  try {
    result = await api("compile", { source });
  } catch (err) {
    state.compiledSource = null;
    setStatus("Could not reach the workbench server: " + err.message, "bad");
    return;
  }
  if (seq !== state.compileSeq) return;
  state.result = result;
  renderProblems(result.errors);
  if (result.ok) {
    const changed = source !== state.goodSource;
    state.good = result;
    state.goodSource = source;
    if (changed) resetProbes();
    const stages = result.nodes.filter((n) => !n.adapter).length;
    const opt = result.changes.length ? ` · the optimizer made ${plural(result.changes.length, "change")}` : "";
    setStatus(`Compiled · ${plural(stages, "stage")}${opt}`, "ok");
    ui.status.title = result.changes.join("\n");
    ui.graph.classList.remove("stale");
    renderGraph();
    reselect();
  } else {
    setStatus(`${plural(result.errors.length, "problem")} · the graph shows the last version that compiled`, "bad");
    ui.status.title = "";
    ui.graph.classList.add("stale");
    if (state.selected) renderInspector();
  }
  renderEditor();
}

function renderProblems(errors) {
  ui.problems.replaceChildren(...errors.map((e) => el("li", { onclick: () => moveCaret(e.line, e.col) },
    el("span", { class: "pos" }, `${e.line}:${e.col}`), e.message)));
}

// ---------- graph ----------

const NODE_H = 44, ADAPTER_H = 26, ROW_GAP = 48, COL_GAP = 26, PAD = 20;

function graphNodes() {
  const r = state.good;
  const nodes = r.nodes.map((n) => ({ ...n }));
  nodes.push({ id: SINK, fn: r.output ? `emit("${r.output}")` : "stdout", params: [], inputs: [r.root], sink: true, line: 0 });
  return nodes;
}

function layout(nodes) {
  const byId = new Map(nodes.map((n) => [n.id, n]));
  const consumers = new Map(nodes.map((n) => [n.id, []]));
  for (const n of nodes) for (const i of n.inputs) consumers.get(i)?.push(n);
  for (const n of nodes) { // nodes arrive inputs first
    n.layer = n.inputs.length ? Math.max(...n.inputs.map((i) => byId.get(i).layer)) + 1 : 0;
    const label = n.params.join(" ");
    n.args = label.length > 34 ? label.slice(0, 33) + "…" : label;
    n.w = n.adapter ? Math.max(84, n.fn.length * 7 + 20) : Math.min(280, Math.max(110, Math.max(n.fn.length * 8, n.args.length * 7) + 26));
    n.h = n.adapter ? ADAPTER_H : NODE_H;
  }
  const layers = [];
  for (const n of nodes) (layers[n.layer] ||= []).push(n);

  // Order each layer by the mean position of its neighbours, a few times over.
  const place = () => layers.forEach((row) => row.forEach((n, i) => { n.pos = i / Math.max(1, row.length - 1); }));
  place();
  const mean = (list) => list.length ? list.reduce((s, m) => s + m.pos, 0) / list.length : null;
  for (let pass = 0; pass < 4; pass++) {
    const rows = pass % 2 === 0 ? layers.slice(1) : layers.slice(0, -1).reverse();
    for (const row of rows) {
      for (const n of row) n.key = mean(pass % 2 === 0 ? n.inputs.map((i) => byId.get(i)) : consumers.get(n.id)) ?? n.pos;
      row.sort((a, b) => a.key - b.key);
      place();
    }
  }

  // Rows are centred; a row's nodes sit under their inputs where there is room.
  const widths = layers.map((row) => row.reduce((s, n) => s + n.w, 0) + COL_GAP * (row.length - 1));
  const width = Math.max(...widths, 200) + 2 * PAD;
  let y = PAD;
  for (const row of layers) {
    const h = Math.max(...row.map((n) => n.h));
    let x = (width - row.reduce((s, n) => s + n.w, 0) - COL_GAP * (row.length - 1)) / 2;
    for (const n of row) {
      const want = n.inputs.length ? n.inputs.reduce((s, i) => s + byId.get(i).cx, 0) / n.inputs.length - n.w / 2 : x;
      if (row.length === 1) x = Math.max(PAD, Math.min(width - PAD - n.w, want));
      n.x = x; n.y = y + (h - n.h) / 2; n.cx = x + n.w / 2;
      x += n.w + COL_GAP;
    }
    y += h + ROW_GAP;
  }
  return { nodes, byId, width, height: y - ROW_GAP + PAD };
}

function edgeExists(sel) {
  return state.layout?.byId.get(sel.to)?.inputs.includes(sel.from);
}

function renderGraph() {
  const L = state.layout = layout(graphNodes());
  const svg = ui.svg;
  svg.replaceChildren();
  // Shrink a large graph to fit, but not so far that its text is hard to read.
  const room = ui.graph.getBoundingClientRect();
  const scale = Math.max(0.85, Math.min(1, (room.width - 2) / L.width, (room.height - 2) / L.height));
  svg.setAttribute("width", L.width * scale);
  svg.setAttribute("height", L.height * scale);
  svg.setAttribute("viewBox", `0 0 ${L.width} ${L.height}`);
  svg.append(el("svg:defs", {}, el("svg:marker", {
    id: "arrow", viewBox: "0 0 10 10", refX: "9", refY: "5", markerWidth: "7", markerHeight: "7", orient: "auto-start-reverse",
  }, el("svg:path", { d: "M0,0 L10,5 L0,10 z", class: "arrow" }))));

  const edges = el("svg:g");
  const badges = el("svg:g");
  for (const n of L.nodes) {
    n.inputs.forEach((id, k) => {
      const from = L.byId.get(id);
      const x1 = from.cx, y1 = from.y + from.h;
      const x2 = n.x + (n.w * (k + 1)) / (n.inputs.length + 1), y2 = n.y;
      const dy = Math.max(18, (y2 - y1) / 2);
      const d = `M${x1},${y1} C${x1},${y1 + dy} ${x2},${y2 - dy} ${x2},${y2 - 2}`;
      const sel = state.selected?.kind === "pipe" && state.selected.from === id && state.selected.to === n.id;
      const g = el("svg:g", { class: "e" + (sel ? " selected" : ""), "data-from": id, "data-to": n.id },
        el("svg:title", {}, `${from.fn} → ${n.sink ? "output" : n.fn}: click to inspect`),
        el("svg:path", { class: "wire", d, "marker-end": "url(#arrow)" }),
        el("svg:path", { class: "hit", d }));
      g.addEventListener("click", () => select({ kind: "pipe", from: id, to: n.id }));
      edges.append(g);
      const p = state.probes.get(id);
      if (p) badges.append(badge(p, (x1 + x2) / 2, (y1 + y2) / 2, g, sel));
    });
  }
  svg.append(edges);

  for (const n of L.nodes) {
    const picked = state.selected?.kind === "node" && state.selected.id === n.id;
    const cls = ["n", n.inputs.length === 0 ? "source" : "", n.adapter ? "adapter" : "", n.sink ? "sink" : "", picked ? "picked" : ""].join(" ");
    const g = el("svg:g", { class: cls, transform: `translate(${n.x},${n.y})`, "data-id": n.id },
      el("svg:title", {}, n.sink ? "Where the output goes" : nodeTitle(n)),
      el("svg:rect", { width: n.w, height: n.h, rx: n.adapter ? 13 : 8 }));
    if (n.adapter || n.sink || !n.args) {
      g.append(el("svg:text", { class: "name", x: n.w / 2, y: n.h / 2 + 4.5, "text-anchor": "middle" }, n.fn));
    } else {
      g.append(el("svg:text", { class: "name", x: 12, y: 19 }, n.fn));
      g.append(el("svg:text", { class: "args", x: 12, y: 35 }, n.args));
    }
    g.addEventListener("click", () => {
      if (n.sink) return select({ kind: "pipe", from: n.inputs[0], to: n.id });
      select({ kind: "node", id: n.id });
    });
    svg.append(g);
  }
  svg.append(badges);
  markCaretNodes();
}

function nodeTitle(n) {
  const parts = [n.fn + (n.params.length ? `(${n.params.join(", ")})` : "")];
  if (n.adapter) parts.push("Added by the compiler to convert between NUL-separated and line records.");
  parts.push(`Output: ${n.delimiter === "null" ? "NUL-separated" : n.delimiter}${n.order ? `, sorted by ${n.order}` : ""}`);
  if (n.line) parts.push(`Line ${n.line}. Click to change it.`);
  return parts.join("\n");
}

function badge(p, x, y, edge, selected) {
  const text = p.error ? "failed" : `${p.count.toLocaleString()} rec`;
  const w = text.length * 6.8 + 12;
  const cls = "badge" + (p.error ? " failed" : "") + (selected ? " selected" : "");
  const g = el("svg:g", { class: cls, transform: `translate(${x - w / 2},${y - 9})` },
    el("svg:rect", { width: w, height: 18, rx: 9 }),
    el("svg:text", { x: w / 2, y: 12.5, "text-anchor": "middle" }, text));
  g.addEventListener("click", () => edge.dispatchEvent(new Event("click")));
  return g;
}

function markCaretNodes() {
  if (!state.layout) return;
  const line = lineOf(ui.source.value, ui.source.selectionStart);
  for (const g of ui.svg.querySelectorAll(".n")) {
    const n = state.layout.byId.get(g.dataset.id);
    g.classList.toggle("at", !!n && n.line === line && !ui.graph.classList.contains("stale"));
  }
}

// ---------- probes ----------

function resetProbes() {
  state.generation++;
  state.probes.clear();
}

async function probe(nodeId) {
  const gen = state.generation;
  if (state.probes.has(nodeId)) {
    if (pipeFrom(nodeId)) renderInspector();
    return;
  }
  if (pipeFrom(nodeId)) renderInspector({ loading: true });
  let result;
  try {
    result = await api("probe", { source: state.goodSource, node: nodeId, sample: ui.sample.value });
  } catch (err) {
    result = { node: nodeId, records: [], count: 0, bytes: 0, elapsed_ms: 0, exit_code: -1, error: err.message, taps: [], delimiter: "newline" };
  }
  if (gen !== state.generation) return;
  state.probes.set(nodeId, result);
  renderGraph();
  if (pipeFrom(nodeId)) renderInspector();
}

const pipeFrom = (id) => state.selected?.kind === "pipe" && state.selected.from === id;
const stale = () => ui.graph.classList.contains("stale") || ui.source.value !== state.goodSource;

// select chooses what the inspector shows: a pipe's data, or a stage's form.
function select(sel) {
  state.selected = sel;
  state.inserting = false;
  renderGraph();
  renderEditor();
  ui.svg.querySelector(".e.selected, .n.picked")?.scrollIntoView({ block: "nearest", inline: "nearest" });
  if (!sel) {
    ui.inspectTitle.textContent = "Nothing selected";
    ui.inspector.replaceChildren(el("p", { class: "empty" }, "Click a pipe to see its data, or a stage to change it."));
    return;
  }
  if (sel.kind === "pipe") probe(sel.from);
  else renderInspector();
}

// reselect keeps the selection after a compile, if it still exists. After an
// insert, the new stage is selected.
function reselect() {
  const sel = state.selected;
  const L = state.layout;
  if (state.pendingInsert) {
    const { fn, before } = state.pendingInsert;
    state.pendingInsert = null;
    const added = L.nodes.find((n) => n.fn === fn && n.editable && !before.has(n.id));
    if (added) return select({ kind: "node", id: added.id });
  }
  if (!sel) return;
  if (sel.kind === "pipe") {
    if (edgeExists(sel)) probe(sel.from);
    else select(null);
  } else if (L.byId.has(sel.id)) renderInspector();
  else select(null);
}

function renderInspector(opts = {}) {
  const sel = state.selected;
  if (!sel || !state.layout) return;
  if (sel.kind === "node") return renderStage();
  if (state.inserting) return renderInsert();
  renderPipe(opts);
}

function renderPipe({ loading = false } = {}) {
  const sel = state.selected;
  const L = state.layout;
  const from = L.byId.get(sel.from), to = L.byId.get(sel.to);
  const where = from.line ? ` · line ${from.line}` : from.adapter ? " · added by the compiler" : "";
  ui.inspectTitle.textContent = `${from.fn} → ${to.sink ? to.fn : to.fn}${where}`;
  if (loading) {
    ui.inspector.replaceChildren(el("p", { class: "empty" }, "Running…"));
    return;
  }
  const p = state.probes.get(sel.from);
  const failed = p.exit_code !== 0;
  const insert = el("button", { class: "small", type: "button", onclick: () => { state.inserting = true; renderInspector(); } }, "Insert a stage here…");
  insert.disabled = stale();
  insert.title = insert.disabled ? "Fix the errors in the program first" : "Add a stage on this pipe";
  const stats = el("div", { class: "stats" },
    el("span", {}, el("b", {}, p.count.toLocaleString()), ` ${p.count === 1 ? "record" : "records"}`),
    el("span", {}, el("b", {}, bytes(p.bytes))),
    el("span", {}, el("b", {}, `${p.elapsed_ms.toFixed(1)} ms`)),
    el("span", { class: failed ? "bad" : "good" }, failed ? `exit status ${p.exit_code}` : "exit status 0"),
    el("span", {}, p.delimiter === "nul" ? "NUL-separated" : "lines"),
    el("span", { class: "push" }, insert));
  const parts = [stats];
  if (p.taps.length) {
    parts.push(el("p", { class: "note" }, `tee would save ${p.taps.join(", ")}. The probe saved to a temporary file instead, so nothing was written.`));
  }
  if (p.error) parts.push(el("pre", { class: "failure" }, p.error));
  if (p.records.length) {
    const end = p.delimiter === "nul" ? "NUL" : "NL";
    parts.push(el("table", { class: "records" }, el("tbody", {}, ...p.records.map((r, i) =>
      el("tr", {}, el("td", { class: "i" }, String(i + 1)), el("td", { class: "r" }, ...recordContent(r, end)))))));
  } else if (!p.error) {
    parts.push(el("p", { class: "empty" }, "No records came through this pipe."));
  }
  if (p.count > p.records.length) {
    parts.push(el("p", { class: "more" }, `The first ${p.records.length} of ${p.count.toLocaleString()} records are shown.`));
  }
  ui.inspector.replaceChildren(...parts);
}

// ---------- changing the program from the graph ----------

let fieldIds = 0;

// paramField makes a form field for a parameter, filled with its value.
function paramField(p, value) {
  const id = "field-" + ++fieldIds;
  const label = el("label", { for: id }, p.name, el("span", { class: "type" }, p.label));
  let input, read;
  if (p.type === "bool") {
    input = el("input", { type: "checkbox", id });
    input.checked = value ?? p.default ?? false;
    read = () => input.checked;
  } else if (p.type === "enum") {
    input = el("select", { id }, ...p.enum.map((v) => el("option", { value: v }, v)));
    input.value = value ?? p.default ?? p.enum[0];
    read = () => input.value;
  } else {
    input = el("input", { type: "text", id, spellcheck: "false", autocomplete: "off" });
    input.value = value == null ? "" : String(value);
    input.placeholder = p.required ? "required" : p.default != null ? `default: ${p.default}` : "optional";
    read = () => input.value.trim();
  }
  return { name: p.name, row: el("div", { class: "field" + (p.type === "bool" ? " check" : "") }, label, input), read };
}

const readParams = (fields) => Object.fromEntries(fields.map((f) => [f.name, f.read()]));

function streamField(i, current) {
  const id = "field-" + ++fieldIds;
  const input = el("select", { id }, ...state.good.streams.map((s) => el("option", { value: s }, s)));
  input.value = current;
  return {
    row: el("div", { class: "field" }, el("label", { for: id }, `stream ${i + 1}`, el("span", { class: "type" }, "a stream the program defines")), input),
    read: () => input.value,
  };
}

function renderStage() {
  const n = state.layout.byId.get(state.selected.id);
  const f = state.functions.get(n.fn);
  ui.inspectTitle.textContent = `${n.fn}${n.line ? ` · line ${n.line}` : ""}`;
  if (n.adapter || !n.editable || !f) {
    ui.inspector.replaceChildren(el("p", { class: "empty" }, n.adapter
      ? "The compiler added this stage to convert between NUL-separated records and lines. It has no text of its own; change the stages on either side instead."
      : "This stage has no text of its own to change."));
    return;
  }
  const locked = stale();
  const streams = n.streams.map((name, i) => streamField(i, name));
  const fields = f.params.map((p) => paramField(p, n.values[p.name]));
  const error = el("p", { class: "form-error", role: "alert" });
  const apply = el("button", { class: "primary", type: "submit" }, "Apply");
  const actions = [apply];
  if (f.streams === 1) {
    actions.push(el("button", { type: "button", onclick: () => change({ op: "delete", node: n.id }, error, `Deleted ${n.fn}`) }, "Delete stage"));
  }
  actions.push(el("button", { type: "button", onclick: () => moveCaret(n.line, n.col) }, "Show in program"));
  if (locked) for (const b of actions.slice(0, -1)) b.disabled = true;
  ui.inspector.replaceChildren(el("form", {
    class: "stage-form",
    onsubmit: (e) => {
      e.preventDefault();
      change({ op: "set", node: n.id, streams: streams.map((s) => s.read()), params: readParams(fields) }, error, `Changed ${n.fn}`);
    },
  },
  el("p", { class: "desc" }, f.description),
  locked ? el("p", { class: "note" }, "Fix the errors in the program to change stages here.") : null,
  el("div", { class: "fields" }, ...streams.map((s) => s.row), ...fields.map((x) => x.row)),
  error,
  el("div", { class: "form-actions" }, ...actions)));
}

function renderInsert() {
  const sel = state.selected;
  const from = state.layout.byId.get(sel.from), to = state.layout.byId.get(sel.to);
  ui.inspectTitle.textContent = `New stage between ${from.fn} and ${to.sink ? "the output" : to.fn}`;
  const choices = [...state.functions.values()].filter((f) => f.streams === 1).sort((a, b) => a.name.localeCompare(b.name));
  const pick = el("select", { id: "insert-fn" }, ...choices.map((f) => el("option", { value: f.name }, f.name)));
  pick.value = choices.some((c) => c.name === state.insertFn) ? state.insertFn : "match";
  const desc = el("p", { class: "desc" });
  const box = el("div", { class: "fields" });
  const error = el("p", { class: "form-error", role: "alert" });
  let fields = [];
  const fill = () => {
    const f = state.functions.get(pick.value);
    state.insertFn = f.name;
    desc.textContent = f.description;
    fields = f.params.map((p) => paramField(p, undefined));
    box.replaceChildren(el("div", { class: "field" }, el("label", { for: "insert-fn" }, "function"), pick), ...fields.map((x) => x.row));
    error.textContent = "";
  };
  pick.addEventListener("change", fill);
  fill();
  ui.inspector.replaceChildren(el("form", {
    class: "stage-form",
    onsubmit: (e) => {
      e.preventDefault();
      change({ op: "insert", node: sel.from, to: to.sink ? "" : sel.to, fn: pick.value, params: readParams(fields) }, error, `Inserted ${pick.value}`);
    },
  },
  box, desc, error,
  el("div", { class: "form-actions" },
    el("button", { class: "primary", type: "submit" }, "Insert"),
    el("button", { type: "button", onclick: () => { state.inserting = false; renderInspector(); } }, "Cancel"))));
  pick.focus();
}

// change asks the server to edit the program, then puts the result in the
// editor in a way that Ctrl+Z undoes.
async function change(edit, error, done) {
  if (stale()) {
    error.textContent = "The program has changed since it last compiled; try again in a moment.";
    return;
  }
  error.textContent = "";
  let res;
  try {
    res = await api("edit", { source: ui.source.value, edit });
  } catch (err) {
    error.textContent = err.message;
    return;
  }
  if (edit.op === "insert") {
    state.inserting = false;
    state.pendingInsert = { fn: edit.fn, before: new Set(state.layout.nodes.map((n) => n.id)) };
  }
  if (edit.op === "delete") state.selected = null;
  setSource(res.source);
  await compile();
  if (!state.selected) select(null);
  setStatus(`${done}. Ctrl+Z in the program undoes it.`, "ok");
}

// setSource replaces only the part of the text that changed, so that undo
// selects just that part and the cursor ends where the change was.
function setSource(text) {
  const old = ui.source.value;
  let a = 0;
  while (a < old.length && a < text.length && old[a] === text[a]) a++;
  let b = 0;
  while (b < old.length - a && b < text.length - a && old[old.length - 1 - b] === text[text.length - 1 - b]) b++;
  const top = ui.source.scrollTop;
  ui.source.focus();
  ui.source.setSelectionRange(a, old.length - b);
  insertText(text.slice(a, text.length - b));
  ui.source.scrollTop = top;
  hideCompletion();
  renderEditor();
  updateDirty();
}

const mark = (text) => el("span", { class: "mk" }, text);

function recordContent(r, end) {
  const out = [];
  const names = { "\t": "TAB", "\r": "CR", "\u0000": "NUL", "\n": "NL" };
  let text = "";
  for (const ch of r.text) {
    if (names[ch]) {
      if (text) { out.push(text); text = ""; }
      out.push(mark(names[ch]));
    } else text += ch;
  }
  if (text) out.push(text);
  if (r.cut) out.push(mark("… CUT"));
  if (r.end) out.push(mark(end));
  return out;
}

async function probeAll() {
  if (!state.good) return;
  const ids = [...new Set(state.layout.nodes.flatMap((n) => n.inputs))];
  const button = $("probe-all");
  button.disabled = true;
  try {
    for (const id of ids) await probe(id);
  } finally {
    button.disabled = false;
  }
}

// ---------- sample ----------

const sampleKey = () => "pipesynth.sample:" + (state.path || "untitled");

function sampleChanged() {
  const s = ui.sample.value;
  const lines = s ? s.split("\n").length - (s.endsWith("\n") ? 1 : 0) : 0;
  ui.sampleSize.textContent = s ? `${plural(lines, "line")} · ${bytes(new Blob([s]).size)}` : "empty";
  try { localStorage.setItem(sampleKey(), s); } catch { /* storage full or off */ }
}

const reprobe = debounce(() => {
  resetProbes();
  if (state.good) renderGraph();
  if (state.selected) probe(state.selected.from);
}, 350);

// ---------- saving ----------

function updateDirty() {
  ui.dirty.hidden = ui.source.value === state.saved;
  ui.fileName.textContent = state.path || "untitled";
  document.title = `${state.path || "untitled"} · PipeSynth workbench`;
}

function ask(label, value, check) {
  const dialog = $("ask"), input = $("ask-input"), error = $("ask-error");
  $("ask-label").textContent = label;
  input.value = value;
  error.textContent = "";
  return new Promise((resolve) => {
    const onClose = () => {
      dialog.removeEventListener("close", onClose);
      resolve(dialog.returnValue === "ok" ? input.value.trim() : null);
    };
    dialog.addEventListener("close", onClose);
    $("ask-ok").onclick = (e) => {
      const problem = check(input.value.trim());
      if (problem) { e.preventDefault(); error.textContent = problem; }
    };
    dialog.returnValue = "";
    dialog.showModal();
    input.select();
  });
}

async function save() {
  let path = "";
  if (!state.path) {
    path = await ask("File name for the program", "pipeline.ps", (v) => (v.endsWith(".ps") ? "" : "The name must end in .ps"));
    if (!path) return;
  }
  try {
    const source = ui.source.value;
    const res = await api("save", { source, path });
    const oldKey = sampleKey();
    state.path = res.path;
    state.saved = source;
    if (oldKey !== sampleKey()) sampleChanged();
    updateDirty();
    setStatus(`Saved ${res.path}`, "ok");
  } catch (err) {
    setStatus("Not saved: " + err.message, "bad");
  }
}

async function exportScript() {
  const base = (state.path || "pipeline.ps").replace(/\.ps$/, "");
  const path = await ask("File name for the compiled script", base + ".sh", (v) => (v ? "" : "Give a file name"));
  if (!path) return;
  try {
    const res = await api("export", { source: ui.source.value, path });
    setStatus(`Wrote ${res.path} (${bytes(res.bytes)}). Run it with ./${res.path.replace(/^\.\//, "")}`, "ok");
  } catch (err) {
    setStatus("Not exported: " + err.message, "bad");
  }
}

// ---------- start ----------

const STARTER = `# Lines from standard input, without repeats, in order.
stdin()
  | sort()
  | uniq()
  | take(5)
`;

async function start() {
  if (!token) {
    setStatus("Open the address that pipesynth workbench printed; it includes a token.", "bad");
    return;
  }
  let s;
  try {
    s = await api("state");
  } catch (err) {
    setStatus("Could not reach the workbench server: " + err.message, "bad");
    return;
  }
  for (const f of s.functions) state.functions.set(f.name, f);
  state.path = s.path;
  state.saved = s.exists ? s.source : "";
  ui.source.value = s.exists ? s.source : STARTER;
  let sample = null;
  try { sample = localStorage.getItem(sampleKey()); } catch { /* storage off */ }
  ui.sample.value = sample ?? "pear\napple\nfig\napple\nbanana\nfig\ncherry\n";
  sampleChanged();
  updateDirty();
  renderEditor();
  await compile();
}

const recompile = debounce(compile, 250);

ui.source.addEventListener("input", () => {
  renderEditor();
  updateDirty();
  updateCompletion();
  recompile();
});
ui.source.addEventListener("scroll", () => { syncScroll(); hideCompletion(); });
ui.source.addEventListener("keydown", (e) => {
  if (!ui.complete.hidden) {
    if (e.key === "ArrowDown") { e.preventDefault(); return moveCompletion(1); }
    if (e.key === "ArrowUp") { e.preventDefault(); return moveCompletion(-1); }
    if (e.key === "Tab" || e.key === "Enter") { e.preventDefault(); return acceptCompletion(completion.active); }
    if (e.key === "Escape") { e.preventDefault(); return hideCompletion(); }
  }
  if (e.key === "Tab" && !e.shiftKey && !e.ctrlKey && !e.altKey) {
    e.preventDefault();
    insertText("  ");
  }
});
for (const ev of ["click", "keyup"]) {
  ui.source.addEventListener(ev, (e) => {
    if (ev === "keyup" && !["ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "Home", "End", "PageUp", "PageDown"].includes(e.key)) return;
    renderEditor();
    markCaretNodes();
    if (ev === "click") hideCompletion();
  });
}
ui.source.addEventListener("blur", () => setTimeout(hideCompletion, 120));
window.addEventListener("resize", debounce(() => { if (state.good) renderGraph(); }, 150));

ui.sample.addEventListener("input", () => { sampleChanged(); reprobe(); });
ui.sampleFile.addEventListener("change", () => {
  const file = ui.sampleFile.files[0];
  if (!file) return;
  if (file.size > 16 * 1024 * 1024) {
    setStatus(`${file.name} is larger than 16 MiB; use a smaller sample`, "bad");
    return;
  }
  const reader = new FileReader();
  reader.onload = () => {
    ui.sample.value = reader.result;
    sampleChanged();
    reprobe();
  };
  reader.readAsText(file);
  ui.sampleFile.value = "";
});

$("save").addEventListener("click", save);
$("export").addEventListener("click", exportScript);
$("probe-all").addEventListener("click", probeAll);
document.addEventListener("keydown", (e) => {
  if ((e.ctrlKey || e.metaKey) && e.key === "s") { e.preventDefault(); save(); }
});
window.addEventListener("beforeunload", (e) => {
  if (ui.source.value !== state.saved) e.preventDefault();
});

start();
