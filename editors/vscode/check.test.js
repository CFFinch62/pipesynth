// Run with: PIPESYNTH=/path/to/pipesynth node --test
"use strict";

const assert = require("node:assert/strict");
const { test } = require("node:test");
const { check, span } = require("./check");

const command = process.env.PIPESYNTH || "pipesynth";

test("a correct program has no errors", async () => {
  const r = await check('arg(1) | sort() | take($2 or 5)\n', { command });
  assert.equal(r.ok, true);
  assert.deepEqual(r.errors, []);
  assert.equal(r.arguments.length, 2);
});

test("every problem comes with its place and the file's name", async () => {
  const r = await check("stdin() | srot()\n  | take(x=1)\n", { command, name: "-odd name.ps" });
  assert.equal(r.ok, false);
  assert.equal(r.file, "-odd name.ps");
  assert.deepEqual(r.errors, [
    { line: 1, col: 11, message: "unknown function srot; did you mean sort?" },
    { line: 2, col: 10, message: "take has no parameter x; it takes count" },
  ]);
});

test("a large program is read whole", async () => {
  const r = await check("stdin()\n" + "# a comment that makes the program long\n".repeat(200000) + "  | srot()\n", { command });
  assert.equal(r.errors.length, 1);
  assert.equal(r.errors[0].line, 200002);
});

test("a missing command is reported as such", async () => {
  await assert.rejects(check("stdin()", { command: "/nonexistent/pipesynth" }), { code: "ENOENT" });
});

test("a command that is not pipesynth is an error, not a result", async () => {
  await assert.rejects(check("stdin()", { command: "false" }), /exit status 1/);
  await assert.rejects(check("stdin()", { command: "echo" }));
});

test("a check can be abandoned", async () => {
  const abort = new AbortController();
  const result = check("stdin()", { command: "sleep", signal: abort.signal, name: "5" });
  abort.abort();
  await assert.rejects(result, { name: "AbortError" });
});

test("span covers the token at a column counted in characters", () => {
  assert.deepEqual(span("stdin() | srot()", 11), [10, 14]);
  assert.deepEqual(span("  | take(x=1)", 10), [9, 10]);
  assert.deepEqual(span('file("a b") | x', 6), [5, 10]);
  assert.deepEqual(span("match(/a\\/b/i, 1)", 7), [6, 13]);
  assert.deepEqual(span("take($12)", 6), [5, 8]);
  // An emoji is one character for pipesynth and two units for the editor.
  assert.deepEqual(span('match("😀") | srot()', 14), [14, 18]);
  assert.deepEqual(span("stdin() | @", 11), [10, 11]);
  assert.deepEqual(span("take(", 6), [4, 5]); // past the end: the last character
  assert.deepEqual(span("", 1), [0, 0]);
  assert.deepEqual(span("abc", 99), [2, 3]);
});
