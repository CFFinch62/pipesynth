// Runs "pipesynth check" on a program's text. This file does not use the
// editor, so that it can be tested with Node alone.
"use strict";

const { spawn } = require("node:child_process");

const MAX_OUTPUT = 4 << 20; // bytes of the command's output to keep
const TIMEOUT_MS = 10000;

// check gives the program's text to "pipesynth check -json -" and resolves to
// what it printed: { ok, errors: [{ line, col, message }], ... }. It rejects
// if the command cannot be run or prints something else; the error's code is
// "ENOENT" if the command was not found. options: { command, tools, name,
// cwd, signal }.
function check(source, options) {
  const args = ["check", "-json", "-name=" + (options.name || "program.ps")];
  if (options.tools) args.push("-tools=" + options.tools);
  args.push("-");
  return new Promise((resolve, reject) => {
    let child;
    try {
      child = spawn(options.command || "pipesynth", args, {
        cwd: options.cwd,
        signal: options.signal,
        timeout: TIMEOUT_MS,
        windowsHide: true,
        stdio: ["pipe", "pipe", "pipe"],
      });
    } catch (err) {
      reject(err);
      return;
    }
    let out = "", errOut = "", size = 0;
    const keep = (chunk, isOut) => {
      size += chunk.length;
      if (size > MAX_OUTPUT) {
        child.kill();
      } else if (isOut) {
        out += chunk;
      } else {
        errOut += chunk;
      }
    };
    child.stdout.setEncoding("utf8").on("data", (c) => keep(c, true));
    child.stderr.setEncoding("utf8").on("data", (c) => keep(c, false));
    child.on("error", reject);
    child.stdin.on("error", () => {}); // the command may stop before reading everything
    child.on("close", (code, signal) => {
      let result;
      try {
        result = JSON.parse(out);
      } catch {
        result = null;
      }
      if (result && typeof result.ok === "boolean" && Array.isArray(result.errors)) {
        resolve(result);
        return;
      }
      const why = errOut.trim() || (signal ? `stopped by ${signal}` : `exit status ${code}`);
      reject(new Error(why));
    });
    child.stdin.end(source);
  });
}

// span returns where a problem is in its line, as offsets in UTF-16 units,
// which is how the editor counts: [start, end). col counts characters from 1,
// as pipesynth does. The span covers the word, string or regex that starts
// there, or one character.
function span(lineText, col) {
  const chars = Array.from(lineText); // by code point
  const at = Math.max(0, Math.min(col - 1, chars.length));
  const start = chars.slice(0, at).join("").length;
  const rest = lineText.slice(start);
  const token = /^(?:[A-Za-z_][A-Za-z0-9_]*|\$?[0-9]+(?:\.[0-9]+)?|"(?:[^"\\]|\\.)*"?|\/(?:[^\/\\]|\\.)*\/?[A-Za-z_]*)/.exec(rest);
  let length = token ? token[0].length : Array.from(rest).slice(0, 1).join("").length;
  if (length === 0 && start > 0) {
    // At the end of the line: mark the last character, so that there is something to see.
    const last = Array.from(lineText.slice(0, start)).pop().length;
    return [start - last, start];
  }
  return [start, start + length];
}

module.exports = { check, span };
