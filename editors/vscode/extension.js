// PipeSynth for VS Code: marks the problems that "pipesynth check" finds in a
// .ps program. Highlighting needs no code; see syntaxes/.
"use strict";

const path = require("node:path");
const vscode = require("vscode");
const { check, span } = require("./check");

const DELAY_MS = 300; // after the last keystroke

let diagnostics;
const pending = new Map(); // document uri -> { timer, abort }
let toldMissing = false;

function activate(context) {
  diagnostics = vscode.languages.createDiagnosticCollection("pipesynth");
  context.subscriptions.push(
    diagnostics,
    vscode.workspace.onDidOpenTextDocument((doc) => schedule(doc, 0)),
    vscode.workspace.onDidChangeTextDocument((e) => {
      if (mode(e.document) === "onType") schedule(e.document, DELAY_MS);
    }),
    vscode.workspace.onDidSaveTextDocument((doc) => schedule(doc, 0)),
    vscode.workspace.onDidCloseTextDocument(forget),
    vscode.workspace.onDidChangeConfiguration((e) => {
      if (e.affectsConfiguration("pipesynth")) {
        toldMissing = false;
        checkAll();
      }
    }),
    vscode.workspace.onDidGrantWorkspaceTrust(checkAll),
    vscode.commands.registerCommand("pipesynth.check", () => {
      const editor = vscode.window.activeTextEditor;
      if (editor && isProgram(editor.document)) {
        toldMissing = false;
        run(editor.document, true);
      }
    }),
    { dispose: () => [...pending.values()].forEach(cancel) },
  );
  checkAll();
}

function deactivate() {}

function isProgram(doc) {
  return doc.languageId === "pipesynth" && (doc.uri.scheme === "file" || doc.uri.scheme === "untitled");
}

function mode(doc) {
  return vscode.workspace.getConfiguration("pipesynth", doc.uri).get("check", "onType");
}

function checkAll() {
  vscode.workspace.textDocuments.forEach((doc) => schedule(doc, 0));
}

function cancel(job) {
  clearTimeout(job.timer);
  if (job.abort) job.abort.abort();
}

function forget(doc) {
  const key = doc.uri.toString();
  if (pending.has(key)) cancel(pending.get(key));
  pending.delete(key);
  diagnostics.delete(doc.uri);
}

function schedule(doc, delay) {
  if (!isProgram(doc)) return;
  const key = doc.uri.toString();
  if (pending.has(key)) cancel(pending.get(key));
  if (mode(doc) === "off" || !vscode.workspace.isTrusted) {
    pending.delete(key);
    diagnostics.delete(doc.uri);
    return;
  }
  const job = { timer: setTimeout(() => run(doc, false), delay), abort: null };
  pending.set(key, job);
}

async function run(doc, asked) {
  if (!vscode.workspace.isTrusted) {
    if (asked) vscode.window.showWarningMessage("PipeSynth checks programs only in a folder you trust.");
    return;
  }
  const key = doc.uri.toString();
  if (pending.has(key)) cancel(pending.get(key));
  const job = { timer: undefined, abort: new AbortController() };
  pending.set(key, job);

  const settings = vscode.workspace.getConfiguration("pipesynth", doc.uri);
  const folder = vscode.workspace.getWorkspaceFolder(doc.uri);
  const onDisk = doc.uri.scheme === "file";
  let tools = settings.get("tools", "");
  if (tools && !path.isAbsolute(tools) && folder) tools = path.join(folder.uri.fsPath, tools);
  const version = doc.version;
  let result;
  try {
    result = await check(doc.getText(), {
      command: settings.get("path", "pipesynth") || "pipesynth",
      tools,
      name: onDisk ? path.basename(doc.uri.fsPath) : "program.ps",
      cwd: onDisk ? path.dirname(doc.uri.fsPath) : undefined,
      signal: job.abort.signal,
    });
  } catch (err) {
    if (pending.get(key) !== job) return; // a newer check has taken over
    pending.delete(key);
    if (err.name === "AbortError") return;
    diagnostics.delete(doc.uri);
    report(err, asked);
    return;
  }
  if (pending.get(key) !== job) return;
  pending.delete(key);
  if (doc.isClosed || doc.version !== version) return;

  diagnostics.set(doc.uri, result.errors.map((e) => {
    const line = Math.max(0, Math.min(e.line - 1, doc.lineCount - 1));
    const [start, end] = span(doc.lineAt(line).text, e.col);
    const d = new vscode.Diagnostic(new vscode.Range(line, start, line, end), e.message, vscode.DiagnosticSeverity.Error);
    d.source = "pipesynth";
    return d;
  }));
  if (asked && result.ok) vscode.window.setStatusBarMessage("PipeSynth: no problems", 3000);
}

// report says once that the command is missing; other failures are said only
// when the check was asked for, so that typing is not interrupted.
function report(err, asked) {
  if (err.code === "ENOENT") {
    if (toldMissing && !asked) return;
    toldMissing = true;
    vscode.window.showWarningMessage(
      "PipeSynth: the pipesynth command was not found, so programs are not checked. Put it on PATH, or set its path.",
      "Open Settings",
    ).then((choice) => {
      if (choice) vscode.commands.executeCommand("workbench.action.openSettings", "pipesynth.path");
    });
  } else if (asked) {
    vscode.window.showErrorMessage(`PipeSynth: the check failed: ${err.message}`);
  } else {
    console.error("pipesynth check:", err.message);
  }
}

module.exports = { activate, deactivate };
