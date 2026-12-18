// PipeSynth workbench page. The server compiles and runs; this file draws.

const token = new URLSearchParams(location.search).get("token") || "";
const $ = (id) => document.getElementById(id);
const SVG = "http://www.w3.org/2000/svg";
const SINK = "\u0000output"; // id of the drawn output, which no node can have

const ui = {
  source: $("source"), highlight: $("highlight"), gutter: $("gutter"), complete: $("complete"),
  problems: $("problems"), args: $("args"), sample: $("sample"), sampleSize: $("sample-size"), sampleFile: $("sample-file"),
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
  argFiles: [],         // example files for arg(1), arg(2), ..., as typed
  probes: new Map(),    // node id -> probe result for the current source and sample
  generation: 0,        // changes with the source or sample, so late answers are dropped
  compileSeq: 0,
  toolsDir: "",         // where the Gap Builder starts tools; "" for none
  gapLang: "c",         // starter code language
  toolView: null,       // name of the custom tool whose code the inspector shows
  tool: null,           // that tool's files and state, from the server
  toolFile: null,       // the file shown
  drafts: new Map(),    // "tool/file" -> text not yet saved
  build: null,          // the last build's answer, for the tool shown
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
    if (c === "$" && /[0-9]/.test(src[i + 1] || "")) {
      const m = /^\$[0-9]+/.exec(src.slice(i));
      span("t-kw", m[0]); i += m[0].length; continue;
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
  // A program whose only errors are gaps still has a graph, with the gaps in it.
  if (result.ok || result.gaps.length) {
    const changed = source !== state.goodSource;
    state.good = result;
    state.goodSource = source;
    if (changed) resetProbes();
    const stages = result.nodes.filter((n) => !n.adapter).length;
    if (result.ok) {
      const opt = result.changes.length ? ` · the optimizer made ${plural(result.changes.length, "change")}` : "";
      setStatus(`Compiled · ${plural(stages, "stage")}${opt}`, "ok");
    } else {
      const names = result.gaps.map((g) => g.name).join(", ");
      setStatus(`${plural(stages, "stage")} · no tool provides ${names} yet: click it in the graph to start one`, "warn");
    }
    ui.status.title = result.changes.join("\n");
    ui.graph.classList.remove("stale");
    renderArgs();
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
  nodes.push({ id: SINK, fn: r.output_arg ? `emit(${r.output_arg})` : r.output ? `emit("${r.output}")` : "stdout", params: [], inputs: [r.root], sink: true, line: 0 });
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
    const cls = ["n", n.inputs.length === 0 ? "source" : "", n.adapter ? "adapter" : "", n.sink ? "sink" : "", picked ? "picked" : "",
      n.gap ? "gap" : "", n.tool ? "custom " + n.tool : ""].join(" ");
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
    // The last stage of a named stream has the stream's name as its id.
    if (state.good.streams.includes(n.id)) {
      svg.append(el("svg:text", { class: "stream-name", x: n.cx + 7, y: n.y + n.h + 13 }, n.id));
    }
  }
  svg.append(badges);
  markCaretNodes();
}

function nodeTitle(n) {
  const parts = [n.fn + (n.params.length ? `(${n.params.join(", ")})` : "")];
  if (n.gap) return `${parts[0]}\nNo tool provides ${n.fn} yet. Click to start one.`;
  if (n.tool) parts.push(`A custom tool: ${TOOL_STATES[n.tool]}`);
  if (state.good?.streams.includes(n.id)) parts.push(`Its output is the stream ${n.id}.`);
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
    result = await api("probe", { source: state.goodSource, node: nodeId, sample: ui.sample.value, args: argFiles() });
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
  if (state.pendingBranch) {
    const name = state.pendingBranch;
    state.pendingBranch = null;
    const next = L.nodes.find((n) => n.inputs.includes(name));
    if (next) return select({ kind: "pipe", from: name, to: next.id });
  }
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
  // Code needs more room than records and forms.
  const coding = sel.kind === "node" && state.toolView === state.layout.byId.get(sel.id)?.fn;
  if (ui.graph.parentElement.classList.contains("coding") !== coding) {
    ui.graph.parentElement.classList.toggle("coding", coding);
    renderGraph();
  }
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
  // The end of a named stream already has a name: the stream's, which is its id.
  const named = state.good.streams.includes(from.id);
  const branch = named ? null : el("button", { class: "small", type: "button", onclick: () => nameStream(sel.from) }, "Name as a stream…");
  if (branch) {
    branch.disabled = insert.disabled;
    branch.title = branch.disabled ? insert.title : "Split the pipeline here, so that other stages can read this data by name";
  }
  const stats = el("div", { class: "stats" },
    el("span", {}, el("b", {}, p.count.toLocaleString()), ` ${p.count === 1 ? "record" : "records"}`),
    el("span", {}, el("b", {}, bytes(p.bytes))),
    el("span", {}, el("b", {}, `${p.elapsed_ms.toFixed(1)} ms`)),
    el("span", { class: failed ? "bad" : "good" }, failed ? `exit status ${p.exit_code}` : "exit status 0"),
    el("span", {}, p.delimiter === "nul" ? "NUL-separated" : "lines"),
    el("span", { class: "push" }, insert, branch ? " " : null, branch));
  const parts = [stats];
  if (p.taps.length) {
    parts.push(el("p", { class: "note" }, `The script would save ${p.taps.join(", ")}. The probe saved to a temporary folder instead, so nothing was written.`));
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
  if (n.gap) return renderGap(n);
  if (n.tool && state.toolView === n.fn) return renderTool(n);
  const f = state.functions.get(n.fn);
  ui.inspectTitle.textContent = `${n.fn}${n.line ? ` · line ${n.line}` : ""}${n.tool ? " · custom tool" : ""}`;
  if (n.adapter || !n.editable || !f) {
    ui.inspector.replaceChildren(el("p", { class: "empty" }, n.adapter
      ? "The compiler added this stage to convert between NUL-separated records and lines. It has no text of its own; change the stages on either side instead."
      : "This stage has no text of its own to change."));
    return;
  }
  const locked = stale();
  const piped = f.streams - n.streams.length; // inputs that come through a pipe, not by name
  const streams = n.streams.map((name, i) => streamField(i + piped, name));
  const fields = f.params.map((p) => paramField(p, n.values[p.name]));
  const error = el("p", { class: "form-error", role: "alert" });
  const apply = el("button", { class: "primary", type: "submit" }, "Apply");
  const actions = [apply];
  if (f.streams >= 1) {
    actions.push(el("button", { type: "button", onclick: () => change({ op: "delete", node: n.id }, error, `Deleted ${n.fn}`) }, "Delete stage"));
  }
  actions.push(el("button", { type: "button", onclick: () => moveCaret(n.line, n.col) }, "Show in program"));
  if (locked) for (const b of actions.slice(0, -1)) b.disabled = true;
  if (n.tool) actions.push(el("button", { type: "button", class: "push", onclick: () => openTool(n.fn) }, "Tool code…"));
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
  const choices = [...state.functions.values()].filter((f) => f.streams >= 1).sort((a, b) => a.name.localeCompare(b.name));
  const pick = el("select", { id: "insert-fn" }, ...choices.map((f) => el("option", { value: f.name }, f.name)));
  pick.value = choices.some((c) => c.name === state.insertFn) ? state.insertFn : "match";
  const desc = el("p", { class: "desc" });
  const box = el("div", { class: "fields" });
  const error = el("p", { class: "form-error", role: "alert" });
  let fields = [], others = [];
  const fill = () => {
    const f = state.functions.get(pick.value);
    state.insertFn = f.name;
    desc.textContent = f.description;
    fields = f.params.map((p) => paramField(p, undefined));
    // The pipe is the first input; the others are streams.
    others = Array.from({ length: f.streams - 1 }, (_, i) => streamPicker(i + 2));
    box.replaceChildren(el("div", { class: "field" }, el("label", { for: "insert-fn" }, "function"), pick),
      ...others.map((o) => o.row), ...fields.map((x) => x.row));
    error.textContent = "";
  };
  pick.addEventListener("change", fill);
  fill();
  ui.inspector.replaceChildren(el("form", {
    class: "stage-form",
    onsubmit: (e) => {
      e.preventDefault();
      const picked = others.map((o) => o.read());
      change({
        op: "insert", node: sel.from, to: to.sink ? "" : sel.to, fn: pick.value, params: readParams(fields),
        streams: picked.map((p) => p.name), new_streams: picked.filter((p) => p.define).map((p) => p.define),
      }, error, `Inserted ${pick.value}`);
    },
  },
  box, desc, error,
  el("div", { class: "form-actions" },
    el("button", { class: "primary", type: "submit" }, "Insert"),
    el("button", { type: "button", onclick: () => { state.inserting = false; renderInspector(); } }, "Cancel"))));
  pick.focus();
}

const NEW_STREAM = "\u0000new"; // a value no stream name can have

// streamPicker chooses the stream for input k of a new stage: one the program
// defines, or a new one that starts with a source such as file.
function streamPicker(k) {
  const id = "field-" + ++fieldIds;
  const pick = el("select", { id }, ...state.good.streams.map((s) => el("option", { value: s }, s)),
    el("option", { value: NEW_STREAM }, "a new stream…"));
  pick.value = state.good.streams[0] ?? NEW_STREAM;
  const name = el("input", { type: "text", id: id + "-name", spellcheck: "false", autocomplete: "off", placeholder: "for example users" });
  const sources = [...state.functions.values()].filter((f) => f.streams === 0).sort((a, b) => a.name.localeCompare(b.name));
  const source = el("select", { id: id + "-source" }, ...sources.map((f) => el("option", { value: f.name }, f.name)));
  source.value = "file";
  const define = el("div", { class: "fields new-stream" });
  let sourceFields = [];
  const fillSource = () => {
    sourceFields = state.functions.get(source.value).params.map((p) => paramField(p, undefined));
    define.replaceChildren(
      el("div", { class: "field" }, el("label", { for: id + "-name" }, "name", el("span", { class: "type" }, "of the new stream")), name),
      el("div", { class: "field" }, el("label", { for: id + "-source" }, "source", el("span", { class: "type" }, "where its records come from")), source),
      ...sourceFields.map((x) => x.row));
  };
  const show = () => { define.hidden = pick.value !== NEW_STREAM; };
  source.addEventListener("change", fillSource);
  pick.addEventListener("change", show);
  fillSource();
  show();
  return {
    row: el("div", { class: "field stream-pick" },
      el("label", { for: id }, `stream ${k}`, el("span", { class: "type" }, k === 2 ? "the pipe is stream 1" : "")), pick, define),
    read: () => {
      if (pick.value !== NEW_STREAM) return { name: pick.value };
      const n = name.value.trim();
      return { name: n, define: { name: n, fn: source.value, params: readParams(sourceFields) } };
    },
  };
}

// ---------- the Gap Builder ----------

const FRAMING = { newline: "lines", tab: "tab-separated lines", null: "NUL-separated records" };
const TOOL_STATES = {
  ready: "built",
  stale: "the code has changed since the last build",
  unbuilt: "not built yet",
};

function setFunctions(list) {
  state.functions.clear();
  for (const f of list) state.functions.set(f.name, f);
}

// contract describes, in words, what a gap's tool must do.
function contract(spec) {
  const rows = [];
  const row = (term, ...desc) => rows.push(el("dt", {}, term), el("dd", {}, ...desc));
  const code = (t) => el("code", {}, t);
  if (spec.input_schema.length === 0) row("Reads", "nothing: it starts a pipeline");
  spec.input_schema.forEach((i, k) => row(k === 0 ? "Reads" : `Reads ${i.name}`,
    `${FRAMING[i.delimiter]} from `, ...i.produced_by.flatMap((p, j) => [j ? ", " : "", code(p)]),
    k === 0 ? " on standard input" : ", from a file whose path follows the options"));
  const fields = spec.output_schema.fields_in_use || [];
  row("Writes", `${FRAMING[spec.output_schema.delimiter]} to standard output`,
    fields.length ? `; later stages use ${fields.length === 1 ? "column" : "columns"} ${fields.map((f) => f.position + (f.type === "number" ? " (a number)" : "")).join(", ")}` : "");
  for (const p of spec.params) {
    const examples = p.examples.length ? `, as in ${p.examples.map((e) => JSON.stringify(e)).join(", ")}` : "";
    row(code(p.type === "bool" ? `--${p.name}` : `--${p.name}=…`), `a ${p.type}, ${p.required ? "always given" : "optional"}${examples}`);
  }
  row("Exits", "0 on success, 1 on failure with a message, 2 for bad options");
  return el("dl", { class: "contract" }, ...rows);
}

function renderGap(n) {
  const g = state.good.gaps.find((x) => x.name === n.fn);
  ui.inspectTitle.textContent = `${n.fn} · no tool yet · line ${n.line}`;
  const lang = el("select", { id: "gap-lang" }, el("option", { value: "c" }, "C99"), el("option", { value: "python" }, "Python 3"));
  lang.value = state.gapLang;
  const spec = () => g.specs[lang.value];
  const json = el("pre", { class: "spec" });
  const fill = () => {
    state.gapLang = lang.value;
    json.textContent = JSON.stringify(spec(), null, 2);
  };
  lang.addEventListener("change", fill);
  fill();
  const error = el("p", { class: "form-error", role: "alert" });
  const start = el("button", { class: "primary", type: "submit" }, "Start the tool");
  const where = state.toolsDir ? `${state.toolsDir}/${n.fn}/` : "";
  if (!state.toolsDir) {
    start.disabled = true;
    error.textContent = "The workbench has no tools directory; start it with -tools DIR.";
  }
  const actions = [start];
  if (n.inputs.length) {
    actions.push(el("button", { type: "button", onclick: () => select({ kind: "pipe", from: n.inputs[0], to: n.id }) }, "See its input"));
  }
  actions.push(el("button", { type: "button", onclick: () => moveCaret(n.line, n.col) }, "Show in program"));
  const desc = spec().functional_description;
  ui.inspector.replaceChildren(el("form", {
    class: "stage-form gap-form",
    onsubmit: (e) => { e.preventDefault(); createTool(n.fn, lang.value, error); },
  },
  el("p", { class: "desc" }, `No tool provides ${n.fn}. The Gap Builder writes starter code for one from how the program uses it; you write the part that does the work.`),
  g.suggest ? el("p", { class: "note" }, `Did you mean ${g.suggest}? If so, correct the name in the program instead.`) : null,
  desc.startsWith("TODO") ? null : el("p", { class: "purpose" }, desc),
  contract(spec()),
  el("div", { class: "fields" }, el("div", { class: "field" }, el("label", { for: "gap-lang" }, "language"), lang)),
  el("details", {}, el("summary", {}, "gap_spec.json"), json),
  where ? el("p", { class: "hint-line" }, `Writes ${where}: the starter code, manifest.json and gap_spec.json.`) : null,
  error,
  el("div", { class: "form-actions" }, ...actions)));
}

async function createTool(name, lang, error) {
  error.textContent = "";
  let res;
  try {
    res = await api("tool/create", { source: state.goodSource, name, lang });
  } catch (err) {
    error.textContent = err.message;
    return;
  }
  setFunctions(res.functions);
  showTool(res.tool);
  await recompileNow();
  setStatus(`Started ${res.tool.dir}. Fill in the TODOs, then build and test it.`, "ok");
}

// recompileNow compiles even though the source has not changed: the tools have.
async function recompileNow() {
  state.compiledSource = null;
  resetProbes();
  await compile();
}

function showTool(info) {
  if (state.toolView !== info.name || !info.files.some((f) => f.name === state.toolFile)) {
    state.toolFile = info.files[0].name;
    state.build = null;
  }
  state.toolView = info.name;
  state.tool = info;
}

async function openTool(name) {
  try {
    showTool(await api("tool", { name }));
  } catch (err) {
    setStatus(err.message, "bad");
    return;
  }
  renderInspector();
}

const draftKey = (file) => `${state.toolView}/${file}`;

function renderTool(n) {
  const info = state.tool;
  if (!info || info.name !== n.fn) {
    ui.inspector.replaceChildren(el("p", { class: "empty" }, "Loading…"));
    openTool(n.fn);
    return;
  }
  ui.inspectTitle.textContent = `${n.fn} · custom tool in ${info.dir}`;
  const file = info.files.find((f) => f.name === state.toolFile);
  const tabs = info.files.map((f) => el("button", {
    type: "button",
    class: "tab" + (f.name === file.name ? " active" : "") + (state.drafts.has(draftKey(f.name)) ? " changed" : ""),
    onclick: () => { state.toolFile = f.name; renderInspector(); },
  }, f.name));
  const editor = el("textarea", { class: "code-edit", spellcheck: "false", autocapitalize: "off", autocomplete: "off", "aria-label": file.name });
  editor.value = state.drafts.get(draftKey(file.name)) ?? file.text;
  editor.readOnly = file.read_only;
  const saveButton = el("button", { type: "button", onclick: () => saveToolFile() }, "Save");
  const changed = () => state.drafts.has(draftKey(file.name));
  saveButton.disabled = !changed();
  editor.addEventListener("input", () => {
    if (editor.value === file.text) state.drafts.delete(draftKey(file.name));
    else state.drafts.set(draftKey(file.name), editor.value);
    saveButton.disabled = !changed();
    tabs.find((t) => t.textContent === file.name).classList.toggle("changed", changed());
  });
  editor.addEventListener("keydown", (e) => {
    if (e.key === "Tab" && !e.shiftKey && !e.ctrlKey && !e.altKey && !editor.readOnly) {
      e.preventDefault();
      document.execCommand("insertText", false, "    ");
    }
  });
  const build = el("button", { type: "button", title: info.build, onclick: () => buildTool() }, info.build.startsWith("check") ? "Check" : "Build");
  build.disabled = !info.build;
  const test = el("button", { class: "primary", type: "button", onclick: () => testTool(n) }, "Test with the sample");
  test.title = "Save, build if needed, then run the program through this tool";
  const b = state.build;
  ui.inspector.replaceChildren(el("div", { class: "tool" },
    el("div", { class: "tool-head" },
      el("div", { class: "tabs" }, ...tabs),
      el("span", { class: "tool-state " + info.state }, TOOL_STATES[info.state])),
    el("p", { class: "hint-line" }, file.note),
    editor,
    b ? buildOutput(b, editor) : null,
    el("div", { class: "form-actions" }, test, saveButton, build,
      el("button", { type: "button", class: "push", onclick: () => { state.toolView = null; renderInspector(); } }, "Back to the stage"))));
}

// buildOutput shows what the compiler said. A message about a line of the file
// shown moves the cursor there when clicked.
function buildOutput(b, editor) {
  const pre = el("pre", { class: b.ok ? "build-output" : "failure" }, `$ ${b.command}\n`);
  const lines = (b.output || (b.ok ? "(no messages)" : "")).split("\n");
  for (const line of lines) {
    const m = line.match(/^([^:\s]+):(\d+):(?:(\d+):)?/);
    if (m && m[1] === state.toolFile) {
      pre.append(el("span", { class: "jump", title: "Show this line", onclick: () => goToLine(editor, +m[2]) }, line), "\n");
    } else pre.append(line + "\n");
  }
  return pre;
}

function goToLine(editor, line) {
  const text = editor.value;
  let at = 0;
  for (let i = 1; i < line && at >= 0; i++) at = text.indexOf("\n", at) + 1 || -1;
  if (at < 0) return;
  const end = text.indexOf("\n", at);
  editor.focus();
  editor.setSelectionRange(at, end < 0 ? text.length : end);
  const lineHeight = parseFloat(getComputedStyle(editor).lineHeight) || 18;
  editor.scrollTop = Math.max(0, (line - 4) * lineHeight);
}

// saveToolFile saves the file shown, or every changed file of the tool.
async function saveToolFile(all = false) {
  const name = state.toolView;
  const files = all ? state.tool.files.map((f) => f.name) : [state.toolFile];
  let manifest = false;
  for (const file of files) {
    const key = `${name}/${file}`;
    if (!state.drafts.has(key)) continue;
    let res;
    try {
      res = await api("tool/save", { name, file, text: state.drafts.get(key) });
    } catch (err) {
      setStatus(`${file} not saved: ${err.message}`, "bad");
      return false;
    }
    state.drafts.delete(key);
    setFunctions(res.functions);
    state.tool = res.tool;
    manifest ||= file === "manifest.json";
    if (res.tool.name !== name) {
      // The manifest gave the function a new name; drafts follow it.
      for (const [k, v] of [...state.drafts]) {
        if (k.startsWith(name + "/")) { state.drafts.delete(k); state.drafts.set(res.tool.name + k.slice(name.length), v); }
      }
      state.toolView = res.tool.name;
      setStatus(`Saved. The function is now called ${res.tool.name}; use that name in the program.`, "ok");
    } else setStatus(`Saved ${res.tool.dir}/${file}`, "ok");
  }
  if (manifest) await recompileNow();
  renderInspector();
  return true;
}

async function buildTool() {
  if (!(await saveToolFile(true))) return false;
  const name = state.toolView;
  setStatus(`Building ${name}…`);
  let res;
  try {
    res = await api("tool/build", { name });
  } catch (err) {
    setStatus(`Not built: ${err.message}`, "bad");
    return false;
  }
  setFunctions(res.functions);
  state.tool = res.tool;
  state.build = res;
  await recompileNow();
  renderInspector();
  setStatus(res.ok ? `Built ${name}` : `${name} did not build; click a message below the code to see its line`, res.ok ? "ok" : "bad");
  if (!res.ok) ui.inspector.querySelector(".failure")?.scrollIntoView({ block: "nearest" });
  return res.ok;
}

// testTool runs the program through the tool and shows what comes out of it.
async function testTool(n) {
  if (!(await saveToolFile(true))) return;
  if (state.tool.build && state.tool.state !== "ready" && !(await buildTool())) return;
  const node = state.layout.byId.get(n.id) ?? state.layout.nodes.find((m) => m.fn === n.fn);
  const next = node && state.layout.nodes.find((m) => m.inputs.includes(node.id));
  if (next) select({ kind: "pipe", from: node.id, to: next.id });
}

async function nameStream(from) {
  const taken = new Set([...state.good.streams, ...state.functions.keys()]);
  const name = await ask("Name for the stream this pipe carries", "", (v) => {
    if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(v)) return "Use letters, digits and _, starting with a letter";
    if (taken.has(v)) return `${v} is already a stream or a function`;
    return "";
  });
  if (!name) return;
  const error = { set textContent(msg) { if (msg) setStatus(msg, "bad"); } };
  state.pendingBranch = name;
  if (!(await change({ op: "branch", node: from, name }, error, `Named the pipe ${name}`))) state.pendingBranch = null;
}

// change asks the server to edit the program, then puts the result in the
// editor in a way that Ctrl+Z undoes. It reports whether the edit was made.
async function change(edit, error, done) {
  if (stale()) {
    error.textContent = "The program has changed since it last compiled; try again in a moment.";
    return false;
  }
  error.textContent = "";
  let res;
  try {
    res = await api("edit", { source: ui.source.value, edit });
  } catch (err) {
    error.textContent = err.message;
    return false;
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
  return true;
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

// runAll shows what the whole program writes: the data on the pipe into the
// output. As everywhere in the workbench, no file is written.
function runAll() {
  if (!state.good?.root || stale()) {
    setStatus("Fix the errors in the program first.", "bad");
    return;
  }
  state.probes.delete(state.good.root); // run again, even if nothing has changed
  select({ kind: "pipe", from: state.good.root, to: SINK });
}

// copyCommand puts the command that runs the program, with the arguments in
// the boxes, on the clipboard.
async function copyCommand() {
  let res;
  try {
    res = await api("command", { source: ui.source.value, args: argFiles() });
  } catch (err) {
    setStatus("No command: " + err.message, "bad");
    return;
  }
  const more = (res.stdin ? " It reads standard input, so add < and a file." : "") + (!state.path || ui.source.value !== state.saved ? " Save the program first." : "");
  try {
    await navigator.clipboard.writeText(res.command);
    setStatus(`Copied: ${res.command}.${more}`, "ok");
  } catch {
    setStatus(`Run it with: ${res.command}.${more}`, "ok"); // no clipboard here; the text can be selected
  }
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

// ---------- arguments ----------

// A program that reads arg(1), or gives $2 to a parameter, becomes a script
// that takes arguments. The workbench needs examples to show what flows
// through it.
const argsKey = () => "pipesynth.args:" + (state.path || "untitled");

function argFiles() {
  const n = state.good?.args || 0;
  return Array.from({ length: n }, (_, i) => state.argFiles[i] || "");
}

function renderArgs() {
  const n = state.good?.args || 0;
  const names = [...(state.good?.arg_names || []), ...(state.good?.arg_kinds || []), ...(state.good?.arg_hints || [])].join("\n");
  if (ui.args.childElementCount === n + (n ? 1 : 0) && ui.args.dataset.names === names) return; // keep the box being typed in
  ui.args.dataset.names = names;
  ui.args.hidden = n === 0;
  ui.args.replaceChildren();
  if (!n) return;
  ui.args.append(el("p", { class: "hint" }, "The script will take these as arguments. Give examples to try it on; file names are relative to the folder the workbench started in."));
  const what = { path: "a file name", int: "a whole number", regex: "a pattern", string: "text" };
  for (let i = 0; i < n; i++) {
    const id = "arg-file-" + (i + 1);
    const input = el("input", { id, spellcheck: "false", autocomplete: "off", placeholder: state.good.arg_hints[i] || what[state.good.arg_kinds[i]] || "a value" });
    input.value = state.argFiles[i] || "";
    input.addEventListener("input", () => {
      state.argFiles[i] = input.value;
      try { localStorage.setItem(argsKey(), JSON.stringify(state.argFiles)); } catch { /* storage full or off */ }
      reprobe();
    });
    ui.args.append(el("div", { class: "arg-file" }, el("label", { for: id }, "$" + (i + 1), state.good.arg_names[i] ? el("span", { class: "arg-name" }, state.good.arg_names[i]) : null), input));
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

// ask asks for one line of text. choices, if given, are listed under the box:
// clicking one answers with it.
function ask(label, value, check, choices = []) {
  const dialog = $("ask"), input = $("ask-input"), error = $("ask-error"), list = $("ask-list");
  $("ask-label").textContent = label;
  input.value = value;
  error.textContent = "";
  list.hidden = choices.length === 0;
  list.replaceChildren(...choices.map((c) => el("li", {}, el("button", {
    type: "button",
    onclick: () => { input.value = c; $("ask-ok").click(); },
  }, c))));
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

// leave makes another program, or a new one for "", the one being edited,
// and loads the page again for it. Changes that are not saved are lost only
// if the user agrees.
let leaving = false;
async function leave(path) {
  const untouched = !state.path && ui.source.value === STARTER; // a new program, as it was given
  if ((ui.source.value !== state.saved && !untouched) || state.drafts.size) {
    const what = state.drafts.size && ui.source.value === state.saved ? "A tool" : state.path || "This program";
    if (!confirm(`${what} has changes that are not saved. Discard them?`)) return;
  }
  try {
    await api("open", { path });
  } catch (err) {
    setStatus("Not opened: " + err.message, "bad");
    return;
  }
  leaving = true; // the page's own warning about unsaved changes has been given
  location.reload();
}

async function openProgram() {
  let res;
  try {
    res = await api("files");
  } catch (err) {
    setStatus("Could not list the programs: " + err.message, "bad");
    return;
  }
  const others = res.files.filter((f) => f !== res.current);
  const label = others.length
    ? "Open a program: choose one, or type a file name" + (res.more ? " (only the first of many are listed)" : "")
    : "Open a program: type its file name (no other .ps files are in this folder)";
  const path = await ask(label, "", (v) => (v.endsWith(".ps") ? "" : "The name must end in .ps"), others);
  if (path) leave(path);
}

async function exportScript() {
  const base = (state.path || "pipeline.ps").replace(/\.ps$/, "");
  const path = await ask("File name for the compiled script", base + ".sh", (v) => (v ? "" : "Give a file name"));
  if (!path) return;
  try {
    const res = await api("export", { source: ui.source.value, path });
    const run = `./${res.path.replace(/^\.\//, "")}`;
    const needs = res.tools.length
      ? `. It runs custom tools, so put ${res.tools.join(" and ")} on PATH first, or pack them in with pipesynth build -bundle`
      : `. Run it with ${run}`;
    setStatus(`Wrote ${res.path} (${bytes(res.bytes)})${needs}`, "ok");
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
  setFunctions(s.functions);
  state.toolsDir = s.tools;
  $("version").textContent = $("about-version").textContent = s.version || "";
  state.path = s.path;
  state.saved = s.exists ? s.source : "";
  ui.source.value = s.exists ? s.source : STARTER;
  let sample = null;
  try {
    sample = localStorage.getItem(sampleKey());
    const files = JSON.parse(localStorage.getItem(argsKey()) || "[]");
    if (Array.isArray(files)) state.argFiles = files.map((f) => (f == null ? "" : String(f))); // a box left empty is stored as null
  } catch { /* storage off, or not what this page stored */ }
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
$("run-all").addEventListener("click", runAll);
$("copy-command").addEventListener("click", copyCommand);
$("new").addEventListener("click", () => leave(""));
for (const id of ["brand", "about-button"]) $(id).addEventListener("click", () => $("about").showModal());
$("open").addEventListener("click", openProgram);
document.addEventListener("keydown", (e) => {
  if ((e.ctrlKey || e.metaKey) && e.key === "s") {
    e.preventDefault();
    if (e.target.classList?.contains("code-edit") && state.toolView) saveToolFile();
    else save();
  }
});
window.addEventListener("beforeunload", (e) => {
  if (!leaving && (ui.source.value !== state.saved || state.drafts.size)) e.preventDefault();
});

start();
