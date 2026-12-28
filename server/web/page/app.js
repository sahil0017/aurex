// The page for using AUREX in a browser. Everything from the database is put on the page
// as text, never as HTML, and values go into statements as parameters.

const app = document.getElementById("app");

function h(tag, props, ...inside) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith("on")) e.addEventListener(k.slice(2), v);
    else if (k === "value" || k === "checked" || k === "disabled" || k === "hidden" || k === "selected") e[k] = v;
    else e.setAttribute(k, v === true ? "" : v);
  }
  e.append(...inside.flat(Infinity).filter((x) => x !== undefined && x !== null && x !== false));
  return e;
}

// ---- Talking to the server ----

const tab = sessionStorage.aurexTab ||= Math.random().toString(36).slice(2);
const at = { agent: "", branch: sessionStorage.aurexBranch || "main", tenant: "", inTransaction: sessionStorage.aurexOpen === "1" };
let key = localStorage.aurexKey || "";

class Failed extends Error {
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
    leave(out.error);
    throw new Failed(out.error);
  }
  if (!r.ok) throw new Failed(out.error || r.statusText);
  return out;
}

// run executes statements and returns their results. args are the values of $1, $2, ...
async function run(aql, args = [], { max = 1000, signal } = {}) {
  const Args = {};
  args.forEach((v, i) => { Args[i + 1] = v; });
  const r = await post("/api/run", { AQL: aql, Args, Max: max, Branch: at.branch, InTransaction: at.inTransaction }, signal);
  const moved = r.branch !== at.branch;
  at.agent = r.agent; at.branch = r.branch; at.tenant = r.tenant || ""; at.inTransaction = !!r.inTransaction;
  sessionStorage.aurexBranch = at.branch;
  sessionStorage.aurexOpen = at.inTransaction ? "1" : "";
  showPlace();
  if (moved) loadSide();
  if (r.error && r.error.includes(lost)) tellLost();
  if (r.error) throw new Failed(r.error, r.results);
  return r.results || [];
}

const lost = "the transaction was rolled back; these statements were not run";

// tellLost makes sure it is seen, since what is run next would be saved at once.
function tellLost() {
  if (!frame) return;
  frame.lost.hidden = false;
}

const name = (s) => '"' + String(s).replaceAll('"', '""') + '"';
const count = (n) => Number(n).toLocaleString("en");
const plural = (n, one, many) => `${count(n)} ${n === 1 ? one : many || one + "s"}`;

// objects turns a result's rows into objects.
function objects(r) {
  return ((r && r.rows) || []).map((row) => Object.fromEntries(r.columns.map((c, i) => [c.toLowerCase(), row[i]])));
}

// ---- Logging in ----

function leave(why) {
  key = "";
  delete localStorage.aurexKey;
  delete sessionStorage.aurexBranch;
  delete sessionStorage.aurexOpen;
  at.branch = "main"; at.inTransaction = false;
  frame = null;
  const input = h("input", { id: "token", type: "password", autocomplete: "off", spellcheck: "false", required: true, placeholder: "aurex_…" });
  const error = h("p", { class: "error", role: "alert" }, why || "");
  const go = h("button", { class: "main" }, "Log in");
  app.replaceChildren(h("div", { class: "login" }, h("form", {
    onsubmit: async (e) => {
      e.preventDefault();
      go.disabled = true; error.textContent = "";
      try {
        key = (await post("/api/login", { Token: input.value })).key;
        localStorage.aurexKey = key;
        start();
      } catch (e) { error.textContent = e.message; go.disabled = false; input.select(); }
    },
  }, h("img", { src: "icon.svg", alt: "" }), h("h1", {}, "AUREX"),
    h("label", { for: "token" }, "Token"), input, error, go,
    h("p", {}, "To make a token for a database in Docker, run this, with your container's name for ", h("code", {}, "mydb"), ":"),
    h("pre", {}, "docker exec mydb aurex-cli -db /data -c 'CREATE TOKEN FOR user'"),
    h("p", {}, "Paste the token or the whole address it prints. It is shown only once."))));
  input.focus();
}

// ---- The frame around each page ----

let frame = null;

function start() {
  const main = h("main", { tabindex: "-1" });
  const branch = h("select", { onchange: () => act(() => run("USE BRANCH " + name(branch.value))) });
  frame = {
    main, branch, tables: h("ul"), filter: h("input", { type: "search", placeholder: "Find a table", "aria-label": "Find a table", oninput: () => showTables() }),
    review: h("span", { class: "count", hidden: true }), agent: h("strong"), open: h("div", { class: "open-tx", role: "status", hidden: true }), all: [],
    lost: h("div", { class: "open-tx", role: "alert", hidden: true }, h("span", {}, "Your transaction was rolled back, because it was left idle or the server restarted. Nothing in it was saved. What you run now is saved at once."),
      h("button", { onclick: () => { frame.lost.hidden = true; } }, "OK")),
  };
  const link = (to, text, extra) => h("li", {}, h("a", { href: "#/" + to }, h("span", {}, text), extra));
  frame.links = h("nav", { "aria-label": "Pages" }, h("ul", {}, link("query", "Query"), link("claims", "Claims"), link("review", "Review", frame.review)));
  app.replaceChildren(h("div", { class: "frame" },
    h("div", { class: "side" },
      h("div", { class: "brand" }, h("img", { src: "icon.svg", alt: "" }), "AUREX"),
      frame.links,
      h("nav", { class: "tables", "aria-label": "Tables" }, h("h2", {}, "Tables"), frame.filter, frame.tables),
      h("div", { class: "who" }, h("label", {}, "Branch", branch),
        h("div", {}, frame.agent, h("button", { class: "plain", onclick: async () => { try { await post("/api/logout", {}); } finally { leave(); } } }, "Log out")))),
    h("div", { class: "work" }, frame.lost, frame.open, main)));
  frame.open.append(h("span", {}, "A transaction is open. Its changes are not saved yet, and it ends by itself if left idle."),
    h("button", { onclick: () => act(() => run("ROLLBACK")) }, "Roll back"), h("button", { onclick: () => act(() => run("COMMIT")) }, "Commit"));
  loadSide();
  route();
}

// act runs something that changes the database, then shows everything again.
async function act(what) {
  try {
    await what();
  } catch (e) {
    if (!frame) return;
    route();
    say(e.message);
    return;
  }
  loadSide();
  route();
}

function say(message) {
  frame.main.prepend(h("div", { class: "box error", role: "alert" }, message));
  frame.main.scrollTop = 0;
}

function showPlace() {
  if (!frame) return;
  frame.agent.textContent = at.tenant ? `${at.agent} in ${at.tenant}` : at.agent;
  frame.open.hidden = !at.inTransaction;
}

async function loadSide() {
  const f = frame;
  // Each may be refused by the agent's permissions without the others.
  const ask = async (q) => { try { return objects((await run(q))[0]); } catch { return null; } };
  const tables = await ask("INSPECT COLLECTIONS");
  const branches = await ask("INSPECT BRANCHES");
  const conflicts = await ask("INSPECT CONFLICTS");
  const stale = await ask('RECALL * INCLUDE STALE WHERE state = "stale"');
  if (f !== frame || !f) return;
  f.all = tables || [];
  showTables();
  const open = (branches || []).filter((b) => b.state === "open").map((b) => b.branch);
  if (!open.includes(at.branch)) open.push(at.branch);
  f.branch.replaceChildren(...open.map((b) => h("option", { value: b, selected: b === at.branch }, b)));
  const n = (conflicts || []).length + (stale || []).length;
  f.review.hidden = !n;
  f.review.textContent = n >= 1000 ? "999+" : n;
  f.review.setAttribute("aria-label", `${n} to review`);
}

function showTables() {
  const want = frame.filter.value.toLowerCase();
  const some = frame.all.filter((t) => t.collection.toLowerCase().includes(want));
  frame.filter.hidden = frame.all.length < 8;
  frame.tables.replaceChildren(...some.map((t) => h("li", {}, h("a", { href: "#/table/" + encodeURIComponent(t.collection), title: t.collection }, h("span", {}, t.collection)))));
  if (!some.length) frame.tables.append(h("li", {}, h("p", {}, frame.all.length ? "None has this name." : "No tables yet.")));
  mark();
}

function mark() {
  const here = location.hash.split("?")[0] || "#/query";
  for (const a of app.querySelectorAll(".side a")) {
    const to = a.getAttribute("href");
    if (to === here || to === "#/claims" && here.startsWith("#/claim/")) a.setAttribute("aria-current", "page");
    else a.removeAttribute("aria-current");
  }
}

const pages = { query, claims, claim, review, table };
let turn = 0;

function route() {
  if (!frame) return;
  const [path, search] = (location.hash.slice(2) || "query").split("?");
  const [page, ...rest] = path.split("/");
  const mine = ++turn;
  mark();
  // put replaces the page, unless another has been opened since.
  const put = (...x) => { if (mine === turn && frame) frame.main.replaceChildren(...x.flat(Infinity).filter(Boolean)); return mine === turn; };
  const wait = setTimeout(() => put(h("p", { class: "dim", role: "status" }, "Loading…")), 250);
  Promise.resolve((pages[page] || query)(put, new URLSearchParams(search), rest.map(decodeURIComponent).join("/")))
    .catch((e) => put(h("div", { class: "box error", role: "alert" }, e.message)))
    .finally(() => clearTimeout(wait));
}
window.addEventListener("hashchange", () => { route(); if (frame) { frame.main.scrollTop = 0; } });

const go = (page, params) => {
  const s = new URLSearchParams(Object.entries(params || {}).filter(([, v]) => v !== "" && v !== undefined && v !== false && v !== null)).toString();
  location.hash = "#/" + page + (s ? "?" + s : "");
};

// ---- Tables of results ----

// The server sends integers that JavaScript would round as text.
const numeric = (v) => typeof v === "number" || /^-?\d{16,19}$/.test(v);

function cell(v, num) {
  if (v === null || v === undefined) return h("td", {}, h("i", {}, "null"));
  const text = typeof v === "object" ? JSON.stringify(v) : String(v);
  if (/^\s*k\d+$/.test(text)) return h("td", {}, text.match(/^\s*/)[0].replaceAll(" ", "\u00a0"), h("a", { href: "#/claim/" + text.trim() }, text.trim()));
  return h("td", { class: num ? "num" : text.length > 60 ? "wrap" : "", title: text.length > 300 ? text.slice(0, 2000) : undefined }, text);
}

function grid(r, heading) {
  // A column that is empty in every row says nothing.
  const keep = r.columns.map((_, i) => i).filter((i) => heading || r.rows.some((row) => row[i] !== "" && row[i] !== null));
  const nums = r.columns.map((_, i) => r.rows.some((row) => typeof row[i] === "number") && r.rows.every((row) => row[i] === null || numeric(row[i])));
  return h("div", { class: "grid", tabindex: "0", role: "region", "aria-label": "Rows" }, h("table", {},
    h("thead", {}, h("tr", {}, keep.map((i) => h("th", { class: nums[i] ? "num" : "", scope: "col" }, heading ? heading(r.columns[i]) : r.columns[i])))),
    h("tbody", {}, r.rows.map((row) => h("tr", {}, keep.map((i) => cell(row[i], nums[i])))))));
}

function shown(r) {
  const notes = [r.message, r.total && `Only the first ${count(r.rows.length)} of ${count(r.total)} rows are shown. Add LIMIT, or use aurex-cli for all of them.`, ...(r.notices || [])].filter(Boolean);
  if (!r.message && !r.rows) notes.unshift("Nothing found.");
  return h("div", { class: "box" }, r.rows && r.rows.length > 0 && grid(r), notes.length > 0 && h("ul", { class: "notes" }, notes.map((n) => h("li", {}, n))));
}

// ---- Query ----

const recent = () => { try { return JSON.parse(sessionStorage.aurexRecent || "[]"); } catch { return []; } };
let outcome = []; // what the last query showed, kept while other pages are open

function query(put, params) {
  const text = h("textarea", { class: "code", spellcheck: "false", autocapitalize: "off", "aria-label": "Statements", placeholder: "RECALL *;\nSELECT * FROM customers LIMIT 20;" });
  text.value = params.get("q") ?? sessionStorage.aurexText ?? "";
  text.addEventListener("input", () => { sessionStorage.aurexText = text.value; });
  const out = h("div", { class: "group", "aria-live": "polite" }, outcome);
  const past = h("select", { "aria-label": "Earlier queries", onchange: () => { text.value = recent()[past.value]; sessionStorage.aurexText = text.value; past.value = ""; text.focus(); } });
  const list = () => {
    past.replaceChildren(h("option", { value: "" }, "Earlier queries"), ...recent().map((q, i) => h("option", { value: i }, q.replace(/\s+/g, " ").slice(0, 70))));
    past.disabled = !recent().length;
  };
  let stop = null;
  const show = (...x) => { outcome = x.flat(); out.replaceChildren(...outcome); };
  const start = async () => {
    const chosen = text.selectionStart !== text.selectionEnd && text.value.slice(text.selectionStart, text.selectionEnd).trim();
    const q = chosen || text.value;
    if (stop || !q.trim()) return;
    sessionStorage.aurexText = text.value;
    try { sessionStorage.aurexRecent = JSON.stringify([q, ...recent().filter((x) => x !== q)].slice(0, 30)); } catch { /* too long to keep */ }
    list();
    stop = new AbortController();
    runs.textContent = "Stop";
    const began = performance.now();
    let after;
    try {
      const rs = await run(q, [], { signal: stop.signal });
      show(rs.map(shown), h("p", { class: "dim" }, `Finished in ${Math.round(performance.now() - began)} ms.`));
      after = true;
    } catch (e) {
      if (!frame) return;
      show((e.results || []).map(shown), h("div", { class: "box error", role: "alert" }, e.name === "AbortError" ? "Stopped. The statement that was running changed nothing." : e.message));
      const place = !chosen && /^line (\d+), column (\d+)/.exec(e.message);
      if (place) {
        const lines = text.value.split("\n");
        const i = lines.slice(0, place[1] - 1).reduce((n, l) => n + l.length + 1, 0) + Number(place[2]) - 1;
        text.focus();
        text.setSelectionRange(i, i);
      }
    } finally {
      stop = null;
      runs.textContent = "Run";
    }
    if (after) loadSide();
  };
  const runs = h("button", { class: "main", onclick: () => (stop ? stop.abort() : start()), title: "Ctrl or ⌘ with Enter" }, "Run");
  text.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) { e.preventDefault(); start(); }
  });
  list();
  put(h("div", { class: "head" }, h("h1", {}, "Query"), past, runs), text,
    h("p", { class: "dim" }, "AQL or SQL. Select part of it to run only that."), out);
  text.focus();
}

// ---- Tables ----

// split parts "a: INT, b: DECIMAL(8, 2)" at the commas outside brackets and quotes.
function split(s) {
  const out = [];
  let depth = 0, quote = "", from = 0;
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    if (quote) { if (c === quote) quote = ""; } else if (c === '"' || c === "'") quote = c;
    else if (c === "(") depth++;
    else if (c === ")") depth--;
    else if (c === "," && !depth) { out.push(s.slice(from, i).trim()); from = i + 1; }
  }
  return [...out, s.slice(from).trim()].filter(Boolean);
}

const pageSize = 100;

async function table(put, params, which) {
  const where = params.get("where") || "", sort = params.get("sort") || "", desc = params.has("desc"), page = Math.max(0, Number(params.get("page")) || 0);
  const open = (more) => go("table/" + encodeURIComponent(which), { where, sort, desc: desc ? 1 : "", page: page || "", ...more });
  const input = h("input", { type: "text", class: "mono", value: where, placeholder: 'total > 100 AND name = "Acme"', "aria-label": "Condition that rows must meet" });
  const condition = where ? " WHERE " + where : "";
  const find = `FIND RECORDS IN ${name(which)}${condition}${sort ? ` ORDER BY ${name(sort)}${desc ? " DESC" : ""}` : ""}`;
  const top = [
    h("div", { class: "head" }, h("h1", {}, which), h("a", { class: "button", href: "#/query?" + new URLSearchParams({ q: find + ` LIMIT ${pageSize};` }) }, "Open as a query")),
    h("form", { class: "bar", onsubmit: (e) => { e.preventDefault(); open({ where: input.value.trim(), page: "" }); } },
      h("label", {}, "Where"), input, h("button", {}, "Filter"), where && h("button", { type: "button", onclick: () => open({ where: "", page: "" }) }, "Clear")),
  ];
  let all, r, n;
  try {
    all = objects((await run("INSPECT COLLECTIONS"))[0]);
    // The condition is AQL by design, but it must stay a condition.
    if (/;/.test(where.replace(/"[^"]*"|'[^']*'/g, ""))) throw new Failed("A condition cannot contain ; outside quotes.");
    [r] = await run(`${find} LIMIT ${pageSize} OFFSET ${page * pageSize}`);
    n = (await run(`FIND COUNT(*) AS n IN ${name(which)}${condition}`))[0].rows[0][0];
  } catch (e) {
    put(top, h("div", { class: "box error", role: "alert" }, e.message));
    return;
  }
  const about = all.find((t) => t.collection === which);
  const types = {};
  for (const f of about ? split(about.fields) : []) {
    const m = /^("(?:[^"]|"")*"|[^:]+):\s*(.*)$/.exec(f);
    if (m) types[m[1].replace(/^"|"$/g, "").replaceAll('""', '"')] = m[2];
  }
  const rows = r.rows || [];
  put(top,
    rows.length ? h("div", { class: "box" }, grid(r, (c) => [
      h("button", { onclick: () => open({ sort: c, desc: sort === c && !desc ? 1 : "", page: "" }), title: "Sort by " + c }, c + (sort === c ? (desc ? " ↓" : " ↑") : "")),
      h("small", {}, types[c] || ""),
    ])) : h("div", { class: "box empty" }, h("strong", {}, where ? "No row meets this condition" : "This table is empty"), h("span", {}, where ? "" : "Add rows with INSERT on the Query page.")),
    h("div", { class: "bar" }, h("span", { class: "dim" }, rows.length ? `${count(page * pageSize + 1)} to ${count(page * pageSize + rows.length)} of ${plural(n, "row")}` : plural(n, "row")),
      n > pageSize && [h("button", { disabled: page === 0, onclick: () => open({ page: page - 1 || "" }) }, "Previous"),
        h("button", { disabled: (page + 1) * pageSize >= n, onclick: () => open({ page: page + 1 }) }, "Next")]),
    about && about.indexes && h("p", { class: "dim" }, "Indexes: ", h("code", {}, about.indexes)));
}

// ---- Claims ----

// state shows the word, and why gives the rest, of "stale: k1 was revised".
const word = (s) => String(s || "").split(":")[0];
const why = (s) => String(s || "").split(":").slice(1).join(":").trim();
const badge = (s) => h("span", { class: "state " + word(s) }, word(s));

function card(c, { link = true, buttons } = {}) {
  const id = String(c.id).trim();
  const known = /^k\d+$/.test(id);
  return h("div", { class: "box claim" },
    h("div", {}, known && link ? h("a", { class: "text", href: "#/claim/" + id }, c.claim) : h("span", { class: "text" }, c.claim), badge(c.state)),
    h("div", { class: "dim" }, h("span", {}, id), h("span", {}, c.kind), typeof c.confidence === "number" && h("span", {}, `confidence ${c.confidence}`), c.source && h("span", {}, c.source)),
    why(c.state) && h("div", { class: "note" }, why(c.state)),
    c.evidence && h("div", { class: "dim" }, "Evidence: " + c.evidence),
    buttons && h("div", { class: "bar" }, buttons));
}

async function claims(put, params) {
  const words = params.get("q") || "", all = params.has("all");
  const input = h("input", { type: "search", value: words, placeholder: "Search claims by their words", "aria-label": "Search claims" });
  const every = h("input", { type: "checkbox", checked: all, onchange: () => go("claims", { q: input.value.trim(), all: every.checked ? 1 : "" }) });
  const top = [h("div", { class: "head" }, h("h1", {}, "Claims")),
    h("form", { class: "bar", onsubmit: (e) => { e.preventDefault(); go("claims", { q: input.value.trim(), all: every.checked ? 1 : "" }); } },
      input, h("button", {}, "Search"), h("label", {}, every, "Include stale and withdrawn"))];
  const [r] = await run(`RECALL *${words ? " MATCHING $1" : ""}${all ? " INCLUDE ALL" : ""} LIMIT 200`, words ? [words] : []);
  const found = objects(r);
  put(top, found.length ? h("div", { class: "group" }, found.map((c) => card(c))) :
    h("div", { class: "box empty" }, h("strong", {}, words ? "No claim has these words" : "No claims yet"),
      words ? "" : [h("span", {}, "A claim is something an agent holds to be true, and why. Save one on the Query page:"), h("code", {}, 'REMEMBER acme.size = "large" EVIDENCE "contract";')]),
  r.message && h("p", { class: "dim" }, found.length === 200 ? "The first 200 claims. Search to find others." : r.message), (r.notices || []).map((n) => h("p", { class: "note" }, n.replace("; INCLUDE ALL shows everything", ""))));
}

// value reads what someone typed as a number, true, false, or else as text.
function value(s) {
  const t = s.trim();
  if (/^-?(0|[1-9]\d*)(\.\d+)?$/.test(t) && String(Number(t)) === t) return Number(t);
  if (t === "true" || t === "false") return t === "true";
  if (/^"[^]*"$/.test(t) && t.length > 1) return t.slice(1, -1);
  return s;
}

// ask opens a dialog, and calls done with the values of its fields.
function ask(title, fields, button, done) {
  const box = h("dialog", { "aria-label": title, onclose: () => box.remove() });
  const inputs = fields.map((f) => h("input", { type: f.check ? "checkbox" : "text", required: f.required, value: f.value || "" }));
  box.append(h("form", { onsubmit: (e) => { e.preventDefault(); const got = inputs.map((x, i) => (fields[i].check ? x.checked : x.value)); box.close(); act(() => done(...got)); } },
    h("h2", {}, title), fields.map((f, i) => (f.check ? h("label", { class: "check" }, inputs[i], f.label) : h("label", {}, f.label, inputs[i], f.hint && h("small", { class: "dim" }, f.hint)))),
    h("div", { class: "bar" }, h("button", { type: "button", onclick: () => box.close() }, "Cancel"), h("button", { class: "main" }, button))));
  document.body.append(box);
  box.showModal();
}

const because = (n) => ` BECAUSE $${n}`;
const reason = { label: "Why (optional)" };

function actions(c, stale) {
  const id = String(c.id).trim();
  return [
    stale && h("button", { onclick: () => act(() => run("VALIDATE " + id)), title: "It still follows from what it rests on, as that is now" }, "Still true"),
    !stale && h("button", { onclick: () => ask(`Confirm ${id}`, [reason], "Confirm", (w) => run(`CONFIRM ${id}${w ? because(1) : ""}`, w ? [w] : [])), title: "It proved right, which raises trust in its source" }, "Confirm"),
    h("button", { onclick: () => ask(`Revise ${id}`, [{ label: "New value", required: true, hint: 'A number, true or false is read as such. Put it in "quotes" to keep it text.' }, reason], "Revise",
      (v, w) => run(`REVISE ${id} TO $1${w ? because(2) : ""}`, w ? [value(v), w] : [value(v)])) }, "Revise"),
    h("button", { onclick: () => ask(`Withdraw ${id}`, [reason, { label: "It was wrong, so trust its source less", check: true }], "Withdraw",
      (w, wrong) => run(`INVALIDATE ${id}${wrong ? " AS WRONG" : ""}${w ? because(1) : ""}`, w ? [w] : [])) }, "Withdraw"),
  ];
}

const depth = (c) => Math.floor(String(c.id).match(/^ */)[0].length / 2) - 1; // those directly below are 0

// A claim can be judged only once those it rests on have been.
const waits = (c) => (/(k\d+) is stale/.exec(why(c.state)) || [])[1];

async function claim(put, params, id) {
  if (!/^k\d+$/.test(id)) throw new Failed("There is no such claim.");
  const [basis, impact, history] = await run(`WHY ${id}; IMPACT ${id}; HISTORY ${id}`);
  const [c, ...rests] = objects(basis);
  const [, ...on] = objects(impact);
  const chain = (list, none) => (list.length ? h("ol", { class: "chain" }, list.map((x, i) => h("li", { class: "d" + Math.min(3, depth(x)) + (i && depth(x) > depth(list[i - 1]) ? " under" : "") }, card(x)))) : h("p", { class: "dim" }, none));
  const stale = word(c.state) === "stale";
  put(h("div", { class: "head" }, h("h1", { class: "mono" }, c.claim), word(c.state) !== "invalidated" && !waits(c) && h("div", { class: "bar" }, actions(c, stale))),
    h("dl", { class: "facts" }, [["State", badge(c.state)], ["Claim", id], ["Kind", c.kind], ["Confidence", c.confidence], ["Source", c.source], ["Evidence", c.evidence]]
      .filter(([, v]) => v !== "" && v !== null && v !== undefined).map(([k, v]) => h("div", {}, h("dt", {}, k), h("dd", {}, v)))),
    why(c.state) && h("p", { class: "note" }, why(c.state), waits(c) && [". Settle ", h("a", { href: "#/claim/" + waits(c) }, waits(c)), " first."]), c.note && h("p", {}, c.note),
    h("div", { class: "cols" },
      h("section", {}, h("h2", {}, "What it rests on"), chain(rests, "Nothing else in the database.")),
      h("section", {}, h("h2", {}, "What rests on it"), chain(on, "Nothing, so changing it affects no other claim."))),
    h("h2", {}, "History"), h("div", { class: "box" }, grid(history)));
}

// ---- Review ----

async function review(put) {
  const [conflicts] = await run("INSPECT CONFLICTS");
  const [old] = await run('RECALL * INCLUDE STALE WHERE state = "stale" LIMIT 200');
  const disputed = objects(conflicts), stale = objects(old);
  const about = {};
  for (let i = 0; i < disputed.length; i += 200) {
    const ids = disputed.slice(i, i + 200).map((c) => `'${c.id}'`).join(",");
    for (const k of objects((await run(`SELECT id, subject, attribute FROM knowledge WHERE id IN (${ids})`))[0])) about[k.id] = k;
  }
  const groups = Map.groupBy ? Map.groupBy(disputed, (c) => (about[c.id] ? JSON.stringify([about[c.id].subject, about[c.id].attribute]) : c.id)) : new Map(disputed.map((c) => [c.id, [c]]));
  if (!disputed.length && !stale.length) {
    put(h("div", { class: "head" }, h("h1", {}, "Review")), h("div", { class: "box empty" }, h("strong", {}, "Nothing needs review"),
      "Claims that contradict each other, or rest on something that has changed, appear here."));
    return;
  }
  put(h("div", { class: "head" }, h("h1", {}, "Review")),
    disputed.length > 0 && [h("h2", {}, "Contradictions"), h("p", { class: "dim" }, "These cannot all be true. Keeping one withdraws the others."),
      [...groups.values()].map((g) => h("div", { class: "group" }, g.map((c) => card(c, { buttons: about[c.id] && [h("button", {
        onclick: () => ask(`Keep ${c.id}`, [reason], "Keep it", (w) => run(`RECONCILE ${name(about[c.id].subject)}.${name(about[c.id].attribute)} PREFER ${c.id}${w ? because(1) : ""}`, w ? [w] : [])),
      }, "Keep this one")] }))))],
    stale.length > 0 && [h("h2", {}, "Stale"), h("p", { class: "dim" }, "Something these rest on has changed. Start with those that do not wait for another."),
      h("div", { class: "group" }, [...stale].sort((a, b) => !!waits(a) - !!waits(b)).map((c) => card(c, { buttons: waits(c) ? null : actions(c, true) })))]);
}

if (key) start(); else leave();
