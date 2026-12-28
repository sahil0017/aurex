// What every part of the page uses: making elements, and talking to the server. Everything
// from the database is put on the page as text, never as HTML.

export function h(tag, props, ...inside) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith("on")) e.addEventListener(k.slice(2), v);
    else if (["value", "checked", "disabled", "hidden", "selected"].includes(k)) e[k] = v;
    else e.setAttribute(k, v === true ? "" : v);
  }
  e.append(...inside.flat(Infinity).filter((x) => x !== undefined && x !== null && x !== false));
  return e;
}

const shapes = {
  table: "M2 3h12v10H2zM2 6.5h12M2 10h12M6.5 6.5V13", view: "M1.5 8S4 3.5 8 3.5 14.5 8 14.5 8 12 12.5 8 12.5 1.5 8 1.5 8zM8 10a2 2 0 100-4 2 2 0 000 4z",
  query: "M2 3h12v10H2zM4.5 6l2 2-2 2M8 10.5h3", key: "M10.5 7.5a3 3 0 10-2.8-2L2.5 10.7V13H5v-1.5h1.5V10l1.7-1.5a3 3 0 002.3-1z", column: "M5 3h6v10H5zM5 6h6M5 9.5h6",
  claim: "M3 2.5h7l3 3v8H3zM5.5 7.5h5M5.5 10h5", review: "M8 2l6.5 11.5h-13zM8 6.5v3M8 11.3v.4", branch: "M4.5 5v6M4.5 5a1.5 1.5 0 100-3 1.5 1.5 0 000 3zM4.5 14a1.5 1.5 0 100-3 1.5 1.5 0 000 3zM11.5 6.5a1.5 1.5 0 100-3 1.5 1.5 0 000 3zM11.5 6.5c0 3-7 1.5-7 4.5",
  agent: "M8 8a2.7 2.7 0 100-5.4A2.7 2.7 0 008 8zM3 13.5c0-2.8 2.2-4 5-4s5 1.2 5 4", task: "M2.5 2.5h11v11h-11zM5 8l2 2 4-4", list: "M5.5 4h8M5.5 8h8M5.5 12h8M2.5 4h.5M2.5 8h.5M2.5 12h.5",
  graph: "M4 6a2 2 0 100-4 2 2 0 000 4zM12 9a2 2 0 100-4 2 2 0 000 4zM5 14a2 2 0 100-4 2 2 0 000 4zM5.9 4.6l4.2 1.8M10.3 8.2L6.7 11", bolt: "M9 1.5L3.5 9H8l-1 5.5L12.5 7H8z",
  play: "M4.5 2.5l8.5 5.5-8.5 5.5z", stop: "M4 4h8v8H4z", plus: "M8 3v10M3 8h10", minus: "M3 8h10", refresh: "M13 8a5 5 0 11-1.5-3.6M13 2v3h-3", save: "M3 8.5l3.5 3.5L13 4.5", undo: "M6 3L3 6l3 3M3 6h6a4 4 0 010 8H7",
  down: "M8 2.5v8M4.5 7L8 10.5 11.5 7M3 13.5h10", filter: "M2 3.5h12L9.5 8.5V13l-3-1.5v-3z", close: "M4 4l8 8M12 4l-8 8", open: "M6 4l4 4-4 4", menu: "M2.5 4h11M2.5 8h11M2.5 12h11", plan: "M2.5 2.5h4v3h-4zM9.5 6.5h4v3h-4zM9.5 11h4v3h-4zM4.5 5.5v7h5M4.5 8h5",
};

export function icon(which) {
  const ns = "http://www.w3.org/2000/svg";
  const s = document.createElementNS(ns, "svg"), p = document.createElementNS(ns, "path");
  s.setAttribute("viewBox", "0 0 16 16"); s.setAttribute("class", "icon i-" + which); s.setAttribute("aria-hidden", "true");
  p.setAttribute("d", shapes[which]);
  s.append(p);
  return s;
}

// ---- Talking to the server ----

export const at = { agent: "", branch: sessionStorage.aurexBranch || "main", tenant: "", inTransaction: sessionStorage.aurexOpen === "1" };
export const bus = new EventTarget(); // place, moved, ended, lost, out
const tell = (what, detail) => bus.dispatchEvent(new CustomEvent(what, { detail }));

const tab = sessionStorage.aurexTab ||= Math.random().toString(36).slice(2);
let key = localStorage.aurexKey || "";
export const loggedIn = () => !!key;

export class Failed extends Error {
  constructor(message, results) { super(message); this.results = results || []; }
}

async function post(path, body, signal) {
  let r;
  try {
    r = await fetch(path, { method: "POST", signal, body: JSON.stringify(body), headers: { "Content-Type": "application/json", "X-Aurex-Key": key, "X-Aurex-Tab": tab } });
  } catch (e) {
    if (e.name === "AbortError") throw e;
    throw new Failed("The server does not answer. Is it still running?");
  }
  const text = await r.text();
  let out;
  try { out = JSON.parse(text); } catch { throw new Failed(text || r.statusText); }
  if (r.status === 401 && path !== "/api/login") {
    forget();
    tell("out", out.error);
    throw new Failed(out.error);
  }
  if (!r.ok) throw new Failed(out.error || r.statusText);
  return out;
}

export async function login(token) {
  key = (await post("/api/login", { Token: token })).key;
  localStorage.aurexKey = key;
}

export async function logout() {
  try { await post("/api/logout", {}); } finally { forget(); tell("out"); }
}

function forget() {
  key = "";
  delete localStorage.aurexKey;
  for (const k of Object.keys(sessionStorage)) if (k.startsWith("aurex") && k !== "aurexTab") delete sessionStorage[k];
  at.branch = "main"; at.inTransaction = false;
}

const lost = "the transaction was rolled back; these statements were not run";

// run executes statements and returns their results. args are the values of $1, $2, ...
export async function run(aql, args = [], { max = 1000, signal } = {}) {
  const Args = {};
  args.forEach((v, i) => { Args[i + 1] = v; });
  const r = await post("/api/run", { AQL: aql, Args, Max: max, Branch: at.branch, InTransaction: at.inTransaction }, signal);
  if (r.error) r.error = r.error.replace(/\n?the transaction was rolled back$/, ""); // the page says so itself
  const moved = r.branch !== at.branch, was = at.inTransaction;
  at.agent = r.agent; at.branch = r.branch; at.tenant = r.tenant || ""; at.inTransaction = !!r.inTransaction;
  sessionStorage.aurexBranch = at.branch;
  sessionStorage.aurexOpen = at.inTransaction ? "1" : "";
  tell("place");
  if (moved) tell("moved");
  if (r.error && was && !at.inTransaction) tell("lost", r.error.includes(lost) ? "" : r.error + ".");
  else if (was && !at.inTransaction) tell("ended");
  if (r.error) throw new Failed(r.error, r.results);
  return r.results || [];
}

// ---- Names, values and results ----

export const quote = (s) => '"' + String(s).replaceAll('"', '""') + '"';
export const count = (n) => Number(n).toLocaleString("en");
export const plural = (n, one, many) => `${count(n)} ${n === 1 ? one : many || one + "s"}`;

// objects turns a result's rows into objects.
export const objects = (r) => ((r && r.rows) || []).map((row) => Object.fromEntries(r.columns.map((c, i) => [c.toLowerCase(), row[i]])));

// asText is how a value is shown and copied.
export const asText = (v) => (v === null || v === undefined ? "" : typeof v === "object" ? JSON.stringify(v) : String(v));

// split parts "a: INT, b: DECIMAL(8, 2)" at the commas outside brackets and quotes.
export function split(s) {
  const out = [];
  let depth = 0, q = "", from = 0;
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    if (q) { if (c === q) q = ""; } else if (c === '"' || c === "'") q = c;
    else if (c === "(") depth++;
    else if (c === ")") depth--;
    else if (c === "," && !depth) { out.push(s.slice(from, i).trim()); from = i + 1; }
  }
  return [...out, s.slice(from).trim()].filter(Boolean);
}

const bare = (s) => (/^".*"$/s.test(s) ? s.slice(1, -1).replaceAll('""', '"') : s);

// shape reads what INSPECT COLLECTIONS says of a table.
export function shape(t) {
  const columns = [], rules = [];
  for (const f of split(t.fields)) {
    const m = /^("(?:[^"]|"")*"|[^\s:(]+):\s*(.*)$/s.exec(f);
    if (!m) { rules.push(f); continue; }
    const type = /^[A-Za-z]+(\s*\([^)]*\))?/.exec(m[2])[0];
    columns.push({ name: bare(m[1]), type, more: m[2].slice(type.length).trim(), key: /\bPRIMARY KEY\b/.test(m[2]), refers: (/\bREFERENCES\s+("(?:[^"]|"")*"|\S+)/.exec(m[2]) || [])[1] });
  }
  for (const r of rules) {
    const m = /^PRIMARY KEY\s*\((.*)\)$/s.exec(r);
    if (m) for (const k of split(m[1])) for (const c of columns) if (c.name === bare(k)) c.key = true;
  }
  return { name: t.collection, columns, rules, indexes: split(t.indexes || ""), fields: t.fields };
}

const base = (type) => type.replace(/\s*\(.*/s, "").toUpperCase();
export const isNumber = (type) => ["INT", "FLOAT", "DECIMAL"].includes(base(type));

// parse reads what someone typed into a column, or throws why it cannot be that.
export function parse(type, text) {
  const t = text.trim();
  switch (base(type)) {
    case "TEXT": return text;
    case "INT": if (/^-?\d+$/.test(t)) return Number.isSafeInteger(Number(t)) ? Number(t) : t; break;
    case "FLOAT": if (t && Number.isFinite(Number(t))) return Number(t); break;
    case "DECIMAL": if (/^-?\d+(\.\d+)?$/.test(t)) return t; break;
    case "BOOL": if (/^(true|false)$/i.test(t)) return t.toLowerCase() === "true"; break;
    default: if (t) return t;
  }
  if (!t) return null;
  throw new Failed(`“${text}” is not ${{ INT: "a whole number", FLOAT: "a number", DECIMAL: "a decimal number", BOOL: "true or false" }[base(type)] || "a " + type}.`);
}

// literal writes a value into a statement, or adds it to args as a parameter.
export function literal(type, v, args) {
  if (v === null || v === undefined) return "NULL";
  if (typeof v === "boolean") return v ? "true" : "false";
  if (base(type) === "INT" && /^-?\d+$/.test(v)) return String(v); // as a parameter, JavaScript could round it
  args.push(v);
  return "$" + args.length;
}
