// Run PipeSynth pipelines from Node through pipesynthd. Uses only Node's own
// modules; Node 22.18 or later runs this file as it is.
//
//   import { Client } from "./pipesynth.ts";
//   const client = await Client.connect();          // pipesynthd 1=top.ps
//   const top = await client.run(1, "b\na\n");      // Buffer
//   const words = await client.run(2, "", ["essay.txt", 10]);  // a program that takes arguments
//   client.close();
//
// Requests on one client are sent at once and answered in order. The server
// runs a client's requests one after another; open several clients to run
// pipelines in parallel.

import { createConnection, type Socket } from "node:net";
import { join } from "node:path";

/** The pipeline failed, or did not run (exitCode -1). */
export class PipelineError extends Error {
  readonly exitCode: number;

  constructor(message: string, exitCode: number) {
    super(message);
    this.name = "PipelineError";
    this.exitCode = exitCode;
  }
}

interface Pending {
  resolve: (output: Buffer) => void;
  reject: (err: Error) => void;
}

export class Client {
  private readonly socket: Socket;
  private readonly pending: Pending[] = [];
  private chunks: Buffer[] = [];
  private size = 0;
  private head: { status: number; length: number } | null = null;
  private failure: Error | null = null;

  private constructor(socket: Socket) {
    this.socket = socket;
    socket.on("data", (chunk: Buffer) => this.receive(chunk));
    socket.on("error", (err: Error) => this.fail(err));
    socket.on("close", () => this.fail(new Error("pipesynthd closed the connection")));
  }

  /** Connects to pipesynthd, by default at $XDG_RUNTIME_DIR/pipesynth.sock. */
  static connect(path?: string): Promise<Client> {
    if (path === undefined) {
      const runtime = process.env.XDG_RUNTIME_DIR;
      if (!runtime) {
        return Promise.reject(new Error("XDG_RUNTIME_DIR is not set; give the socket path"));
      }
      path = join(runtime, "pipesynth.sock");
    }
    const socketPath = path;
    return new Promise((resolve, reject) => {
      const socket = createConnection(socketPath);
      socket.once("error", reject);
      socket.once("connect", () => {
        socket.off("error", reject);
        resolve(new Client(socket));
      });
    });
  }

  /**
   * Runs the pipeline with this id and resolves to its output. args are the
   * arguments of a program that takes them: file names and values.
   */
  run(pipelineId: number, data: Uint8Array | string = "", args: readonly (string | number)[] = []): Promise<Buffer> {
    let payload = typeof data === "string" ? Buffer.from(data) : data;
    if (args.length > 0) {
      // The arguments go before the input, each with its length.
      if (args.length > 0xffff) {
        return Promise.reject(new RangeError("too many arguments"));
      }
      const count = Buffer.alloc(2);
      count.writeUInt16BE(args.length);
      const parts: Uint8Array[] = [count];
      for (const arg of args) {
        const word = Buffer.from(String(arg));
        if (word.includes(0)) {
          return Promise.reject(new RangeError("an argument contains a NUL byte"));
        }
        const size = Buffer.alloc(4);
        size.writeUInt32BE(word.length);
        parts.push(size, word);
      }
      payload = Buffer.concat([...parts, payload]);
    }
    if (!Number.isInteger(pipelineId) || pipelineId < 0 || pipelineId > 0xffff) {
      return Promise.reject(new RangeError(`pipeline id ${pipelineId} is not between 0 and 65535`));
    }
    if (payload.length > 0xffffffff) {
      return Promise.reject(new RangeError("input is larger than 4 GiB"));
    }
    if (this.failure) {
      return Promise.reject(this.failure);
    }
    const head = Buffer.alloc(10);
    head.write(args.length > 0 ? "PSYA" : "PSYN", 0, "latin1");
    head.writeUInt16BE(pipelineId, 4);
    head.writeUInt32BE(payload.length, 6);
    return new Promise((resolve, reject) => {
      this.pending.push({ resolve, reject });
      this.socket.write(head);
      this.socket.write(payload);
    });
  }

  close(): void {
    this.socket.end();
  }

  private receive(chunk: Buffer): void {
    this.chunks.push(chunk);
    this.size += chunk.length;
    for (;;) {
      if (this.head === null) {
        if (this.size < 8) return;
        const head = this.take(8);
        this.head = { status: head.readInt32BE(0), length: head.readUInt32BE(4) };
      }
      if (this.size < this.head.length) return;
      const body = this.take(this.head.length);
      const { status } = this.head;
      this.head = null;
      const request = this.pending.shift();
      if (!request) {
        this.fail(new Error("pipesynthd answered a request that was not sent"));
        return;
      }
      if (status === 0) request.resolve(body);
      else request.reject(new PipelineError(body.toString("utf8"), status));
    }
  }

  // take joins the chunks only when a whole response has arrived, so large
  // outputs are copied once.
  private take(n: number): Buffer {
    const all = this.chunks.length === 1 ? this.chunks[0] : Buffer.concat(this.chunks, this.size);
    this.chunks = n < all.length ? [all.subarray(n)] : [];
    this.size -= n;
    return all.subarray(0, n);
  }

  private fail(err: Error): void {
    this.failure ??= err;
    for (const request of this.pending.splice(0)) request.reject(this.failure);
    this.socket.destroy();
  }
}
