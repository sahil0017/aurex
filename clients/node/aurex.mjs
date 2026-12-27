// Client for a running AUREX server. Copy this file into your project.
//
//   const db = await connect("/path/to/mydb");
//   await db.rows("FIND RECORDS IN users WHERE name = $1", "Ann");  // array of objects
//   db.close();
//
// Needs `aurex-cli -db /path/to/mydb serve` to be running, and no other packages.
// Whole numbers beyond Number.MAX_SAFE_INTEGER lose precision in JavaScript.
import net from "node:net";
import path from "node:path";

/** The server refused the statements. `results` has those that ran before. */
export class AurexError extends Error {
  constructor(message, results) {
    super(message);
    this.name = "AurexError";
    this.results = results;
  }
}

class Connection {
  #socket;
  #waiting = [];
  #parts = [];
  #failed = null;

  constructor(socket) {
    this.#socket = socket;
    socket.setEncoding("utf8");
    socket.on("data", (text) => this.#read(text));
    socket.on("error", (err) => this.#fail(err));
    socket.on("close", () =>
      this.#fail(new Error("the connection to AUREX is closed; unanswered statements may or may not have been saved")));
  }

  #read(text) {
    for (let end; (end = text.indexOf("\n")) >= 0; text = text.slice(end + 1)) {
      const reply = JSON.parse(this.#parts.join("") + text.slice(0, end));
      this.#parts = [];
      const { resolve, reject } = this.#waiting.shift();
      const results = reply.Results ?? [];
      if (reply.Error) reject(new AurexError(reply.Error, results));
      else resolve(results);
    }
    if (text) this.#parts.push(text);
  }

  #fail(err) {
    this.#failed ??= err;
    for (const { reject } of this.#waiting.splice(0)) reject(this.#failed);
  }

  /** @internal */
  send(message) {
    return new Promise((resolve, reject) => {
      if (this.#failed) return reject(this.#failed);
      const line = JSON.stringify(message) + "\n";
      this.#waiting.push({ resolve, reject });
      this.#socket.write(line);
    });
  }

  /**
   * Runs statements. Fill $1, $2 with args, or $name with a single object.
   * Returns one object per statement, with any of: message, columns, rows, notices.
   * Everything on a connection shares its transaction, so give each one its own.
   */
  execute(aql, ...args) {
    const named = args.length === 1 && args[0] !== null && typeof args[0] === "object" && !Array.isArray(args[0]);
    return this.send({ AQL: aql, Args: named ? args[0] : Object.fromEntries(args.map((v, i) => [i + 1, v])) });
  }

  /** Runs statements and returns the last one's rows as objects. */
  async rows(aql, ...args) {
    const last = (await this.execute(aql, ...args)).at(-1);
    return (last?.rows ?? []).map((row) => Object.fromEntries(row.map((v, i) => [last.columns[i], v])));
  }

  close() {
    this.#socket.end();
  }
}

export async function connect(dir, { agent = "user", locked = false } = {}) {
  const socket = net.connect(path.join(dir, "aurex.sock"));
  await new Promise((resolve, reject) => socket.once("connect", resolve).once("error", reject));
  const db = new Connection(socket);
  try {
    await db.send({ Agent: agent, Locked: locked });
  } catch (err) {
    socket.destroy();
    throw err;
  }
  return db;
}
