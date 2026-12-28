// Client for AUREX. Copy this file into your project.
//
//   const db = await connect("/path/to/mydb");
//   await db.rows("FIND RECORDS IN users WHERE name = $1", "Ann");  // array of objects
//   db.close();
//
// Needs the aurex-cli command, and no other packages. If no server is running for the database,
// this starts one, which stops when nothing has used it for a minute. AUREX_CLI can say where the
// command is. For a server elsewhere, which needs no command here, use the address that CREATE
// TOKEN gives in place of the path, set AUREX_URL to it, or give its parts:
//
//   await connect("aurex://AGENT:TOKEN@host:7878?cert=FINGERPRINT")
//   await connect()   // uses AUREX_URL
//   await connect({ host: "host", user: "AGENT", token: "TOKEN", cert: "FINGERPRINT" })
//
// The address of a cluster has several hosts: @a:7878,b:7878,c:7878. This finds the one that
// takes changes, waiting up to 10 seconds, and otherwise one that can be read. If it is lost
// later, statements are rejected; connect again to go on.
//
// Whole numbers beyond Number.MAX_SAFE_INTEGER lose precision in JavaScript.
import { spawn } from "node:child_process";
import net from "node:net";
import path from "node:path";
import tls from "node:tls";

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
  /** @internal */
  copy = false;

  constructor(socket) {
    this.#socket = socket;
    socket.setEncoding("utf8");
    socket.on("data", (text) => this.#read(text));
    socket.on("error", (err) => this.#fail(err));
    socket.on("close", () => {
      const err = new Error("the connection to AUREX is closed; unanswered statements may or may not have been saved");
      this.#fail(Object.assign(err, { stopped: true }));
    });
  }

  #read(text) {
    for (let end; (end = text.indexOf("\n")) >= 0; text = text.slice(end + 1)) {
      const reply = JSON.parse(this.#parts.join("") + text.slice(0, end));
      this.#parts = [];
      const { resolve, reject } = this.#waiting.shift();
      const results = reply.Results ?? [];
      this.copy = reply.Copy ?? false;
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

/** Splits an address into what dial takes, for each of its hosts. */
function parts(address) {
  const bad = new Error("an address looks like aurex://AGENT:TOKEN@host:7878?cert=FINGERPRINT");
  const [, before, hosts, rest] = /^([^@]*@)([^/?]+)(.*)$/.exec(address) ?? [];
  if (!hosts) throw bad;
  const url = new URL(before + "host" + rest);
  const cert = url.searchParams.get("cert") ?? "";
  let user = decodeURIComponent(url.username);
  let token = decodeURIComponent(url.password);
  // An address from an earlier version has only the token.
  if (!token && !address.slice(0, address.indexOf("@")).includes(":", "aurex://".length)) [user, token] = ["", user];
  if (!token || cert.length !== 64) throw bad;
  return hosts.split(",").map((h) => {
    if (!h) throw bad;
    const one = new URL("aurex://" + h);
    return { host: one.hostname.replace(/^\[|\]$/g, ""), port: Number(one.port || 7878), user, token, cert };
  });
}

/** Connects to a server on a network and returns the socket and the login. */
async function dial({ host, port = 7878, user = "", token, cert }, timeout = 10_000) {
  if (!host || !token || !cert)
    throw new Error("a server on a network needs host, token and cert, which CREATE TOKEN gives in its address");
  // The certificate is not signed by an authority. It must be exactly the one expected.
  const socket = tls.connect({ host, port, rejectUnauthorized: false, minVersion: "TLSv1.3" });
  socket.setTimeout(timeout, () => socket.destroy(new Error("timed out connecting to AUREX")));
  await new Promise((resolve, reject) => socket.once("secureConnect", resolve).once("error", reject));
  socket.setTimeout(0);
  if (socket.getPeerCertificate().fingerprint256?.replaceAll(":", "").toLowerCase() !== cert.toLowerCase()) {
    socket.destroy();
    throw new Error("this is not the expected server: its certificate has another fingerprint");
  }
  return { socket, hello: { Agent: user, Token: token } };
}

/** Starts a server for the database in the background, unless there is one. */
async function start(dir) {
  const command = process.env.AUREX_CLI || "aurex-cli";
  const child = spawn(command, ["-db", dir, "start"], { stdio: ["ignore", "ignore", "pipe"] });
  let said = "";
  child.stderr.setEncoding("utf8").on("data", (text) => (said += text));
  const code = await new Promise((resolve, reject) => child.once("close", resolve).once("error", reject)).catch((err) => {
    if (err.code !== "ENOENT") throw err;
    throw new Error(`no server is running for ${dir}, and there is no command ${command} to start one. ` +
      "Install it with: go install github.com/sahil0017/aurex/cmd/aurex-cli@latest");
  });
  if (code === 2) throw new Error(`${command} is an earlier version, which cannot start a server by itself; update it`);
  if (code !== 0) throw new Error(said.trim() || `${command} failed`);
}

async function open(dir) {
  const socket = net.connect(path.join(dir, "aurex.sock"));
  await new Promise((resolve, reject) => socket.once("connect", resolve).once("error", reject));
  return socket;
}

async function begin(socket, hello) {
  const db = new Connection(socket);
  try {
    await db.send(hello);
  } catch (err) {
    socket.destroy();
    throw err;
  }
  return db;
}

/** Connects to the server that takes changes, or after some time to one that can be read. */
async function find(servers) {
  for (const end = Date.now() + 10_000; ; await new Promise((resolve) => setTimeout(resolve, 300))) {
    const late = Date.now() > end;
    let wait = false, refused = false, error;
    for (const server of servers) {
      let timer;
      try {
        const { socket, hello } = await dial(server, 2_000);
        timer = setTimeout(() => socket.destroy(new Error("timed out connecting to AUREX")), 10_000);
        const db = await begin(socket, hello);
        if (!db.copy || late) return db;
        wait = true;
        db.close();
      } catch (err) {
        error = err;
        refused ||= err.message.startsWith("login refused");
        wait ||= err.message.includes("not ready");
      } finally {
        clearTimeout(timer);
      }
    }
    if (late ? error : refused && !wait) throw error;
  }
}

/**
 * Connects to a database folder, or to an aurex:// address or its parts, whose token decides the
 * agent. Without either, uses AUREX_URL.
 */
export async function connect(where = process.env.AUREX_URL, { agent = "user", locked = false } = {}) {
  if (!where) throw new Error("give the folder or address of a database, or set AUREX_URL");
  if (typeof where === "object" || where.startsWith("aurex://")) {
    const servers = typeof where === "object" ? [where] : parts(where);
    if (servers.length > 1) return find(servers);
    const { socket, hello } = await dial(servers[0]);
    return begin(socket, hello);
  }
  for (let attempt = 1; ; attempt++) {
    try {
      return await begin(await open(where), { Agent: agent, Locked: locked });
    } catch (err) {
      // There is no server, or one that was just stopping.
      const none = err.stopped || ["ENOENT", "ECONNREFUSED", "ECONNRESET", "EPIPE"].includes(err.code);
      if (!none || attempt === 5) throw err;
    }
    await start(where);
  }
}
