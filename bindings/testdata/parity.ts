// Runs the cases on standard input through pipesynthd and prints the results
// as JSON. Used by hosts_test.go.

import { Client, PipelineError } from "../node/pipesynth.ts";

interface Case {
  id: number;
  input: string;
  args: string[] | null;
}

const chunks: Buffer[] = [];
for await (const chunk of process.stdin) chunks.push(chunk as Buffer);
const cases: Case[] = JSON.parse(Buffer.concat(chunks).toString("utf8"));

const client = await Client.connect(process.argv[2]);
const results = [];
for (const c of cases) {
  try {
    const output = await client.run(c.id, Buffer.from(c.input, "base64"), c.args ?? []);
    results.push({ socket: { output: output.toString("base64") } });
  } catch (err) {
    if (!(err instanceof PipelineError)) throw err;
    results.push({ socket: { status: err.exitCode, error: err.message } });
  }
}
client.close();
process.stdout.write(JSON.stringify(results));
