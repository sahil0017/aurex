// The page for using AUREX in a browser: objects on the left, what is open in tabs.

import { at, bus, count, Failed, h, icon, literal, loggedIn, login, logout, objects, plural, quote, parse, run, shape } from "./core.js";
import { ask, button, copy, drag, menu, sure, toast } from "./parts.js";
import { editor } from "./editor.js";
import { exports, grid } from "./grid.js";

const app = document.getElementById("app");
let frame = null;

// ---- Logging in ----

function leave(why) {
  frame = null;
  tabs = [];
  const input = h("input", { id: "token", type: "password", autocomplete: "off", spellcheck: "false", required: true, placeholder: "aurex_… or aurex://…" });
  const error = h("p", { class: "error", role: "alert" }, why || ""), enter = h("button", { class: "main" }, "Connect");
  app.replaceChildren(h("div", { class: "login" }, h("form", {
    onsubmit: async (e) => {
      e.preventDefault();
      enter.disabled = true; error.textContent = "";
      try { await login(input.value); start(); } catch (e) { error.textContent = e.message; enter.disabled = false; input.select(); }
    },
  }, h("div", { class: "brand" }, h("img", { src: "icon.svg", alt: "" }), "AUREX"), h("h1", {}, "Connect to the database"),
  h("dl", {}, h("dt", {}, "Server"), h("dd", {}, location.host)),
  h("label", { for: "token" }, "Token"), input, error, enter,
  h("details", {}, h("summary", {}, "How do I get a token?"), h("p", {}, "For a database in Docker, with your container's name for ", h("code", {}, "mydb"), ":"),
    h("pre", {}, "docker exec mydb aurex-cli -db /data -c 'CREATE TOKEN FOR user'"),
    h("p", {}, "Paste the token, or the whole address it prints. It is shown only once.")))));
  input.focus();
}
bus.addEventListener("out", (e) => leave(e.detail));

// ---- The frame ----

const known = { tables: [], views: [] }; // for the tree and for completing words

function start() {
  const branch = h("select", { "aria-label": "Branch", onchange: () => change(branch) });
  const f = frame = {
    branch, tree: h("nav", { class: "tree", "aria-label": "Objects" }), strip: h("div", { class: "tabs", role: "tablist", "aria-label": "Open" }), panes: h("main"),
    find: h("input", { type: "search", placeholder: "Filter objects", "aria-label": "Filter objects", oninput: () => showTree() }),
    open: h("div", { class: "row open-tx", role: "status", hidden: true }, h("span", {}, "Transaction open"), h("button", { class: "tool", onclick: () => act(() => run("COMMIT"), "Committed") }, "Commit"), h("button", { class: "tool", onclick: () => act(() => run("ROLLBACK"), "Rolled back") }, "Roll back")),
    lost: h("div", { class: "lost", role: "alert", hidden: true }), who: h("span"), place: h("span"), said: h("span", { role: "status" }), review: 0, load: 0,
  };
  const side = h("aside", { class: "side" }, h("div", { class: "row" }, f.find, button("refresh", "", refreshAll, { title: "Refresh" })), f.tree);
  const grip = h("div", { class: "split x", role: "separator", "aria-orientation": "vertical" });
  const wide = (w) => { const n = Math.max(160, Math.min(520, w)); shell.style.setProperty("--side", n + "px"); localStorage.aurexSide = n; };
  drag(grip, () => side.offsetWidth, (from, dx) => wide(from + dx));
  const shell = h("div", { class: "shell" },
    h("header", {}, button("menu", "", () => shell.classList.toggle("side-open"), { title: "Objects", cls: "tool only burger" }),
      h("div", { class: "brand" }, h("img", { src: "icon.svg", alt: "" }), "AUREX"), button("plus", "New query", () => newQuery(), { title: "Open a query tab" }),
      f.open, h("span", { class: "gap" }), h("label", { class: "row" }, icon("branch"), branch),
      h("button", { class: "tool", "aria-haspopup": "menu", onclick: (e) => { const b = e.currentTarget.getBoundingClientRect(); menu(b.right - 170, b.bottom + 4, [{ label: "Keyboard shortcuts", icon: "list", run: shortcuts }, null, { label: "Log out", run: async () => { if (await mayLeave()) logout().catch(() => {}); } }]); } }, icon("agent"), f.who)),
    side, grip, h("div", { class: "work" }, f.lost, f.strip, f.panes),
    h("footer", {}, h("span", { class: "dot" }), location.host, f.place, h("span", { class: "gap" }), f.said));
  if (Number(localStorage.aurexSide)) wide(Number(localStorage.aurexSide));
  side.addEventListener("click", (e) => { if (e.target.closest("a")) shell.classList.remove("side-open"); });
  app.replaceChildren(shell);
  try { tabs = JSON.parse(sessionStorage.aurexTabs || "[]").map((x) => ({ key: keyOf(x), hash: x })); } catch { tabs = []; }
  showPlace();
  showTree();
  loadSide();
  route();
}

function shortcuts() {
  const mac = /Mac/.test(navigator.platform) ? "⌘" : "Ctrl ";
  ask("Keyboard shortcuts", [], "Close", () => {}, { text: h("table", { class: "keys" }, [
    [mac + "Enter", "Run everything, or what is selected"], [mac + "Shift Enter", "Run the statement at the cursor"], ["Ctrl Space", "Complete a word"], [mac + "/", "Comment lines"], ["Esc, then Tab", "Leave the editor"],
    ["Arrows", "Move between cells"], ["Enter", "Edit a cell"], ["Delete", "Mark a row for deletion"], [mac + "C", "Copy a cell, or the rows selected"], [mac + "S", "Save changes to rows"],
  ].map(([k, v]) => h("tr", {}, h("td", {}, h("kbd", {}, k)), h("td", {}, v)))) });
}

const status = (text) => { if (frame) frame.said.textContent = text || ""; };

function showPlace() {
  if (!frame) return;
  frame.who.textContent = at.agent || "…";
  frame.place.textContent = [at.tenant && `tenant ${at.tenant}`, `branch ${at.branch}`].filter(Boolean).join(" · ");
  frame.open.hidden = !at.inTransaction;
  if (frame.branch.value !== at.branch && [...frame.branch.options].some((o) => o.value === at.branch)) frame.branch.value = at.branch;
}
bus.addEventListener("place", showPlace);
bus.addEventListener("moved", () => { stale(); loadSide(); });
bus.addEventListener("ended", () => { stale(); loadSide(); });
bus.addEventListener("lost", (e) => {
  if (!frame) return;
  // It must be seen, since what is run next would be saved at once.
  frame.lost.replaceChildren(h("span", {}, e.detail ? "Your transaction was rolled back because of an error, so nothing in it was saved: " + e.detail : "Your transaction was rolled back, because it was left idle or the server restarted. Nothing in it was saved.", " What you run now is saved at once."),
    h("button", { onclick: () => { frame.lost.hidden = true; } }, "OK"));
  frame.lost.hidden = false;
  stale();
});

const unsaved = () => tabs.filter((t) => t.dirty?.());
async function mayLeave() { return !unsaved().length || sure("Discard unsaved changes?", `Changes in ${unsaved().map((t) => t.title).join(", ")} have not been saved.`, "Discard"); }
addEventListener("beforeunload", (e) => { if (frame && (unsaved().length || at.inTransaction)) e.preventDefault(); });

async function change(select) {
  const to = select.value;
  select.value = at.branch;
  if (await mayLeave()) act(() => run("USE BRANCH " + quote(to)), "On branch " + to);
}

// act runs something that changes the database, then shows everything again.
async function act(what, done) {
  try { await what(); } catch (e) { if (frame) toast(e.message, true); return false; }
  if (done) toast(done);
  refreshAll();
  return true;
}

// done is act for a dialog, which shows the error itself.
const change1 = (what, said) => async (...x) => { await what(...x); if (said) toast(said); refreshAll(); };

function refreshAll() { stale(); loadSide(); route(); }

async function loadSide() {
  const f = frame;
  if (!f || at.inTransaction) return; // a refusal here would undo the transaction
  const mine = ++f.load;
  // Each may be refused by the agent's permissions without the others.
  const get = async (q) => { try { return at.inTransaction ? [] : objects((await run(q))[0]); } catch { return []; } };
  const tables = await get("INSPECT COLLECTIONS"), views = await get("INSPECT VIEWS"), branches = await get("INSPECT BRANCHES");
  if (f !== frame || mine !== f.load) return;
  known.tables = tables.map(shape);
  known.views = views.map((v) => ({ name: v.view, query: v.query }));
  const open = branches.filter((b) => b.state === "open").map((b) => b.branch);
  if (!open.includes(at.branch)) open.push(at.branch);
  f.branch.replaceChildren(...open.map((b) => h("option", { value: b, selected: b === at.branch }, b)));
  showTree();
  const conflicts = await get("INSPECT CONFLICTS"), old = await get('RECALL * INCLUDE STALE WHERE state = "stale"');
  if (f !== frame || mine !== f.load) return;
  f.review = conflicts.length + old.length;
  showTree();
}

// ---- The tree of objects ----

const opened = new Set(JSON.parse(localStorage.aurexTree || '["Tables","Views","Knowledge","Server"]'));
function toggle(what) { if (!opened.delete(what)) opened.add(what); localStorage.aurexTree = JSON.stringify([...opened]); showTree(); }

function showTree() {
  if (!frame) return;
  const want = frame.find.value.trim().toLowerCase(), has = (s) => s.toLowerCase().includes(want);
  const node = (href, ic, text, more, on = {}) => h("a", { href, title: text, ...on }, icon(ic), h("span", {}, text), more);
  const twist = (what, label) => h("button", { class: "twist", "aria-expanded": String(opened.has(what) || !!want), "aria-label": label, onclick: () => toggle(what) }, icon("open"));
  const folder = (what, n, inside, add) => h("section", {}, h("div", { class: "folder" }, h("button", { "aria-expanded": String(opened.has(what)), onclick: () => toggle(what) }, icon("open"), what, n !== undefined && h("small", {}, count(n))), add),
    (opened.has(what) || want) && h("ul", {}, inside.length ? inside : h("li", { class: "none" }, want ? "No match" : "None")));
  const plain = (list) => list.filter(([, , t]) => has(t)).map(([to, ic, t, more]) => h("li", {}, node("#/" + to, ic, t, more)));
  const tables = known.tables.filter((t) => has(t.name) || (want && t.columns.some((c) => has(c.name))));
  const views = known.views.filter((v) => has(v.name));
  const top = frame.tree.scrollTop;
  frame.tree.replaceChildren(
    folder("Tables", known.tables.length, tables.map((t) => h("li", {}, h("div", { class: "item" }, twist("t:" + t.name, `Columns of ${t.name}`),
      node("#/table/" + encodeURIComponent(t.name), "table", t.name, null, { oncontextmenu: (e) => { e.preventDefault(); tableMenu(e.clientX, e.clientY, t); } })),
    (opened.has("t:" + t.name) || (want && !has(t.name))) && h("ul", { class: "columns" }, t.columns.map((c) => h("li", { title: `${c.name} ${c.type} ${c.more}` }, icon(c.key ? "key" : "column"), h("span", {}, c.name), h("small", {}, c.type.toLowerCase())))))),
    button("plus", "", newTable, { title: "New table" })),
    folder("Views", known.views.length, views.map((v) => h("li", {}, node("#/view/" + encodeURIComponent(v.name), "view", v.name, null, { oncontextmenu: (e) => { e.preventDefault(); viewMenu(e.clientX, e.clientY, v); } })))),
    folder("Knowledge", undefined, plain([["claims", "claim", "Claims"], ["review", "review", "Needs review", frame.review > 0 && h("b", { class: "count" }, frame.review >= 1000 ? "999+" : frame.review)], ["list/decisions", "save", "Decisions"], ["list/sources", "list", "Sources"], ["list/entities", "graph", "Entities"]])),
    folder("Server", undefined, plain([["list/branches", "branch", "Branches"], ["list/tasks", "task", "Tasks"], ["list/agents", "agent", "Agents"], ["list/triggers", "bolt", "Triggers"], ["list/advice", "plan", "Index advice"]])));
  frame.tree.scrollTop = top;
  markTree();
}

function markTree() {
  const here = location.hash.split("?")[0];
  for (const a of frame.tree.querySelectorAll("a")) if (a.getAttribute("href") === here) a.setAttribute("aria-current", "page"); else a.removeAttribute("aria-current");
}

const example = (c) => (/^(INT|FLOAT|DECIMAL)/i.test(c.type) ? "0" : /^BOOL/i.test(c.type) ? "false" : '""');

function tableMenu(x, y, t) {
  const n = plainName(t.name);
  menu(x, y, [
    { label: "Open data", icon: "table", run: () => go("table/" + encodeURIComponent(t.name)) },
    { label: "Open structure", icon: "column", run: () => go("table/" + encodeURIComponent(t.name), { show: "structure" }) }, null,
    { label: "New SELECT", icon: "query", run: () => newQuery(`SELECT ${t.columns.map((c) => plainName(c.name)).join(", ")}\nFROM ${n}\nLIMIT 100;`) },
    { label: "New INSERT", run: () => newQuery(`INSERT INTO ${n} {\n${t.columns.map((c) => `  ${plainName(c.name)}: ${example(c)}`).join(",\n")}\n};`) },
    { label: "New UPDATE", run: () => { const k = t.columns.filter((c) => c.key), o = t.columns.find((c) => !c.key) || k[0]; newQuery(`UPDATE ${n}\nSET ${plainName(o.name)} = ${example(o)}\nWHERE ${k.map((c) => `${plainName(c.name)} = ${example(c)}`).join(" AND ")};`); } }, null,
    { label: "Copy name", run: () => copy(t.name) },
    { label: "Drop table…", icon: "minus", danger: true, run: () => drop("table", t.name, "COLLECTION") },
  ]);
}

function viewMenu(x, y, v) {
  menu(x, y, [{ label: "Open data", icon: "view", run: () => go("view/" + encodeURIComponent(v.name)) }, { label: "Open definition", icon: "query", run: () => newQuery(v.query + ";") }, { label: "Copy name", run: () => copy(v.name) }, null,
    { label: "Drop view…", icon: "minus", danger: true, run: () => drop("view", v.name, "VIEW") }]);
}

function drop(what, which, word) {
  ask(`Drop ${what} ${which}?`, [{ label: `Type ${which} to confirm`, required: true }], "Drop", async (typed) => {
    if (typed !== which) throw new Failed("That is not its name.");
    await run(`DROP ${word} ${quote(which)}`);
    close(tabs.find((t) => t.key === `${what}/${which}`), true);
    toast(`Dropped ${which}`); refreshAll();
  }, { danger: true, text: what === "table" ? "This deletes the table and all its rows. It cannot be undone." : "This deletes the view, but not the rows it shows." });
}

// plainName quotes a name only if it has to be.
const plainName = (s) => (/^[a-z_]\w*$/.test(s) ? s : quote(s));

const newTable = () => newQuery("CREATE COLLECTION new_table WITH SCHEMA {\n  id: INT PRIMARY KEY,\n  name: TEXT NOT NULL,\n  created_at: TIMESTAMP\n};");

// ---- Tabs ----

// A tab is { key, hash, title, icon, pane, old, dirty }. The hash says all that it shows, so links,
// reloading and the browser's Back work. old means that it must be read again when next seen.
let tabs = [];
const pages = { query, table, view, claims, claim, review, list };

function read(hash) {
  const [path, search] = hash.replace(/^#\/?/, "").split("?"), [page, ...rest] = path.split("/");
  let which = rest.join("/");
  try { which = decodeURIComponent(which); } catch { /* as it is */ }
  return { page: Object.hasOwn(pages, page) ? page : "query", which, params: new URLSearchParams(search) };
}
const keyOf = (hash) => { const r = read(hash); return r.page + "/" + r.which; };

function newQuery(text = "") {
  const n = 1 + Math.max(0, ...tabs.filter((t) => t.key.startsWith("query/")).map((t) => Number(t.key.slice(6)) || 0));
  sessionStorage["aurexText" + n] = text;
  location.hash = "#/query/" + n;
}

function route() {
  if (!frame) return;
  let r = read(location.hash);
  if (r.page === "query" && !r.which) {
    const q = r.params.get("q"), last = tabs.findLast((t) => t.key.startsWith("query/"));
    if (q === null && last) { history.replaceState(null, "", last.hash); r = read(location.hash); } else { // a new one, in place of this address
      history.replaceState(null, "", "#/query/" + (1 + Math.max(0, ...tabs.filter((t) => t.key.startsWith("query/")).map((t) => Number(t.key.slice(6)) || 0))));
      r = read(location.hash);
      sessionStorage["aurexText" + r.which] = q ?? "";
    }
  }
  const key = r.page + "/" + r.which, hash = location.hash || "#/query/" + r.which;
  let t = tabs.find((t) => t.key === key);
  if (!t) tabs.push(t = { key, hash });
  const again = !t.pane || t.hash !== hash || (t.old && !t.dirty?.());
  t.hash = hash;
  if (again) paint(t, r);
  for (const o of tabs) if (o.pane) o.pane.hidden = o !== t;
  showTabs();
  markTree();
  status(t.said);
}
addEventListener("hashchange", route);

function paint(t, r) {
  t.old = false;
  const mine = t.turn = (t.turn || 0) + 1;
  if (!t.pane) frame.panes.append(t.pane = h("section", { class: "pane", role: "tabpanel", tabindex: "-1" }));
  const ours = () => mine === t.turn && frame && tabs.includes(t);
  // put replaces what the tab shows, unless it has been asked for something else since.
  const put = (...x) => { if (ours()) t.pane.replaceChildren(...x.flat(Infinity).filter(Boolean)); return ours(); };
  const say = (text) => { if (ours()) { t.said = text; if (!t.pane.hidden) status(text); } };
  const wait = setTimeout(() => { if (ours() && !t.pane.childElementCount) put(h("p", { class: "loading", role: "status" }, "Loading…")); }, 250);
  Promise.resolve(pages[r.page](put, r.params, r.which, t, say)).catch((e) => put(failed(e.message, () => paint(t, read(t.hash))))).finally(() => { clearTimeout(wait); if (ours()) showTabs(); });
}

const failed = (message, again) => h("div", { class: "empty", role: "alert" }, icon("review"), h("strong", {}, "This could not be shown"), h("p", {}, message), again && h("button", { onclick: again }, "Try again"));

function stale() { for (const t of tabs) if (!t.key.startsWith("query/")) t.old = true; }

const ofPage = { query: ["query", (w) => "Query " + w], table: ["table", (w) => w], view: ["view", (w) => w], claims: ["claim", () => "Claims"], claim: ["claim", (w) => w], review: ["review", () => "Needs review"], list: ["list", (w) => (lists[w] || [w])[0]] };

function showTabs() {
  if (!frame) return;
  const now = keyOf(location.hash);
  frame.strip.replaceChildren(...tabs.map((t) => {
    const { page, which } = read(t.hash), [ic, title] = ofPage[page];
    t.title = title(which);
    const dirty = t.dirty?.();
    return h("div", { class: "tab" + (t.key === now ? " on" : ""), onauxclick: (e) => { if (e.button === 1) close(t); }, oncontextmenu: (e) => { e.preventDefault(); menu(e.clientX, e.clientY, [{ label: "Close", run: () => close(t) }, { label: "Close others", off: tabs.length < 2, run: async () => { location.hash = t.hash; for (const o of tabs.filter((o) => o !== t)) if (!await close(o)) break; } }]); } },
    h("button", { role: "tab", "aria-selected": String(t.key === now), title: t.title, onclick: () => { location.hash = t.hash; }, onkeydown: (e) => { const to = tabs[tabs.indexOf(t) + ({ ArrowRight: 1, ArrowLeft: -1 }[e.key] || 0)]; if (to && to !== t) { location.hash = to.hash; setTimeout(() => frame.strip.querySelector("[aria-selected=true]")?.focus(), 30); } } }, icon(ic), h("span", {}, t.title)),
    h("button", { class: "x" + (dirty ? " dirty" : ""), "aria-label": `Close ${t.title}` + (dirty ? ", which has unsaved changes" : ""), onclick: () => close(t) }, icon("close")));
  }), button("plus", "", () => newQuery(), { title: "New query" }));
  frame.strip.querySelector(".on")?.scrollIntoView({ block: "nearest", inline: "nearest" });
  sessionStorage.aurexTabs = JSON.stringify(tabs.map((t) => t.hash));
}

async function close(t, force) {
  if (!t || !tabs.includes(t)) return true;
  if (!force && t.dirty?.() && !await sure(`Close ${t.title}?`, "Its changes have not been saved.", "Discard changes")) return false;
  const i = tabs.indexOf(t), here = t.key === keyOf(location.hash);
  t.stop?.();
  tabs.splice(i, 1);
  t.pane?.remove();
  if (t.key.startsWith("query/")) delete sessionStorage["aurexText" + t.key.slice(6)];
  if (here) { const next = tabs[Math.min(i, tabs.length - 1)]; if (next) location.hash = next.hash; else { location.hash = "#/query"; route(); } }
  showTabs();
  return true;
}

const go = (page, params) => {
  const s = new URLSearchParams(Object.entries(params || {}).filter(([, v]) => v !== "" && v !== undefined && v !== false && v !== null)).toString();
  location.hash = "#/" + page + (s ? "?" + s : "");
};

// ---- Query ----

const recent = () => { try { return JSON.parse(sessionStorage.aurexRecent || "[]"); } catch { return []; } };

const words = () => [...known.tables.map((t) => ({ word: t.name, note: "table" })), ...known.views.map((v) => ({ word: v.name, note: "view" })), ...known.tables.flatMap((t) => t.columns.map((c) => ({ word: c.name, note: `${t.name} · ${c.type.toLowerCase()}` })))];

function query(put, params, which, t, say) {
  const kept = "aurexText" + which;
  let stop = null, results = [], messages = [], shown = "";
  const ed = editor({ text: sessionStorage[kept] || "", words, onchange: (v) => { try { sessionStorage[kept] = v; } catch { /* too long to keep */ } }, onrun: (one) => start(one ? ed.current() : ed.selected()) });
  const strip = h("div", { class: "row sub", role: "tablist", "aria-label": "Results" }), out = h("div", { class: "out" });
  const runs = button("play", "Run", () => (stop ? stop.abort() : start(ed.selected())), { title: "Run everything, or what is selected (⌘ or Ctrl Enter)", cls: "tool go" });

  const show = (what) => {
    shown = what;
    const n = results.findIndex((r) => r.id === what);
    const tab = (id, label, mark) => h("button", { role: "tab", "aria-selected": String(id === what), onclick: () => show(id) }, label, mark);
    strip.replaceChildren(...results.map((r, i) => tab(r.id, results.length > 1 ? `Result ${i + 1}` : "Result", h("small", {}, count(r.total || r.rows.length)))), tab("messages", "Messages", messages.some((m) => m.bad) && h("small", { class: "bad" }, "!")), tab("history", "History"), h("span", { class: "gap" }),
      n >= 0 && exports("result", () => ({ columns: results[n].columns, rows: results[n].rows })));
    if (n >= 0) {
      const r = results[n];
      r.grid ||= grid({ columns: r.columns.map((c) => ({ name: c })), rows: r.rows });
      out.replaceChildren(...[r.total && h("p", { class: "note" }, `The first ${count(r.rows.length)} of ${count(r.total)} rows. Add LIMIT, or use aurex-cli for all of them.`), ...(r.notices || []).map((x) => h("p", { class: "note" }, x)), r.grid.el].filter(Boolean));
    } else if (what === "messages") out.replaceChildren(h("ul", { class: "messages" }, messages.length ? messages.map((m) => h("li", { class: m.bad ? "bad" : m.note ? "note" : "" }, m.text)) : h("li", { class: "dim" }, "Run a statement to see what it did.")));
    else {
      const past = recent();
      out.replaceChildren(past.length ? h("ul", { class: "history" }, past.map((q) => h("li", {}, h("button", { title: "Put it in the editor", onclick: () => ed.set(q.text) }, h("time", {}, new Date(q.at).toLocaleTimeString()), h("span", { class: q.bad ? "bad" : "ok" }, q.bad ? "failed" : q.ms + " ms"), h("code", {}, q.text.replace(/\s+/g, " ").slice(0, 300)))))) : h("p", { class: "empty" }, "Nothing has been run yet."));
    }
  };

  // start runs what is chosen, which is [text, where it begins], or everything.
  async function start(chosen, before = "") {
    const [text, from] = chosen || [ed.area.value, 0];
    if (stop || !text.trim()) return;
    ed.clear();
    stop = new AbortController();
    t.stop = () => stop?.abort();
    runs.replaceChildren(icon("stop"), "Stop");
    runs.classList.add("busy");
    say("Running…");
    const began = performance.now(), took = () => Math.round(performance.now() - began);
    let rs, error = null;
    try { rs = await run(before + text, [], { signal: stop.signal }); } catch (e) { error = e; rs = e.results || []; }
    stop = null;
    if (!frame) return;
    runs.replaceChildren(icon("play"), "Run");
    runs.classList.remove("busy");
    const ms = took();
    results = rs.filter((r) => r.rows?.length).map((r, i) => ({ ...r, id: "r" + i }));
    messages = rs.flatMap((r) => [{ text: r.message || (r.rows?.length ? plural(r.total || r.rows.length, "row") : "Nothing found.") }, ...(r.notices || []).map((x) => ({ text: x, note: true }))]);
    if (error) messages.push({ bad: true, text: error.name === "AbortError" ? "Stopped. The statement that was running changed nothing." : error.message });
    else messages.push({ text: `Finished in ${count(ms)} ms.` });
    try { sessionStorage.aurexRecent = JSON.stringify([{ text, at: Date.now(), ms, bad: !!error }, ...recent().filter((q) => q.text !== text)].slice(0, 50)); } catch { /* too long to keep */ }
    show(error || !results.length ? "messages" : results.at(-1).id);
    say(error ? "Failed" : `${results.length ? plural(results.at(-1).total || results.at(-1).rows.length, "row") + " · " : ""}${count(ms)} ms`);
    const place = error && /^line (\d+), column (\d+)/.exec(error.message);
    if (place) {
      const lines = (before + text).split("\n");
      ed.fail(Math.max(0, from - before.length + lines.slice(0, place[1] - 1).reduce((n, l) => n + l.length + 1, 0) + Number(place[2]) - 1));
    }
    if (rs.some((r) => r.message && !r.rows)) { stale(); loadSide(); }
  }

  const top = h("div", { class: "editing" }, ed.el), split = h("div", { class: "split y", role: "separator", "aria-orientation": "horizontal", tabindex: "0", "aria-label": "Height of the editor" });
  const high = (n) => { top.style.height = Math.max(70, Math.min(n, (t.pane?.offsetHeight || 700) - 150)) + "px"; localStorage.aurexHigh = parseInt(top.style.height, 10); };
  drag(split, () => top.offsetHeight, (from, dx, dy) => high(from + dy));
  split.addEventListener("keydown", (e) => { const d = { ArrowUp: -24, ArrowDown: 24 }[e.key]; if (d) { e.preventDefault(); high(top.offsetHeight + d); } });
  put(h("div", { class: "row bar" }, runs, button("open", "Run current", () => start(ed.current()), { title: "Run the statement at the cursor (⇧⌘ or Ctrl Shift Enter)" }),
    button("plan", "Explain", () => { const c = ed.selected() || ed.current(); if (c) start([c[0].replace(/^\s+/, ""), c[1] + /^\s*/.exec(c[0])[0].length], /^\s*EXPLAIN\b/i.test(c[0]) ? "" : "EXPLAIN "); }, { title: "Show how the statement at the cursor would run" }), h("span", { class: "gap" }), h("span", { class: "dim" }, "AQL or SQL")),
  top, split, strip, out);
  if (Number(localStorage.aurexHigh)) high(Number(localStorage.aurexHigh));
  show("messages");
  if (!t.pane.hidden) ed.area.focus();
}

// ---- Tables and views ----

const operators = { "=": "=", "≠": "!=", ">": ">", "≥": ">=", "<": "<", "≤": "<=", "is NULL": "IS NULL", "is not NULL": "IS NOT NULL" };

// condition writes a comparison with a value, which stays a value whatever is in it.
function condition(c, op, v) {
  if (v === null || v === undefined || op.includes("NULL")) return `${plainName(c.name)} ${op === "!=" || op === "IS NOT NULL" ? "IS NOT NULL" : "IS NULL"}`;
  return `${plainName(c.name)} ${op} ${typeof v === "number" || typeof v === "boolean" || /^INT/i.test(c.type) ? v : quote(v)}`;
}

const both = (a, b) => (a ? (/\bOR\b/i.test(a) ? `(${a})` : a) + " AND " + b : b);

async function table(put, params, which, t, say) {
  known.tables = objects((await run("INSPECT COLLECTIONS"))[0]).map(shape); // it may have changed
  const about = known.tables.find((x) => x.name === which);
  if (!about) throw new Failed(`There is no table ${which}, or you may not see it.`);
  t.dirty = null;
  const base = "table/" + encodeURIComponent(which), to = (show) => async () => { if (!t.dirty?.() || await sure("Discard changes?", "Changes to the rows have not been saved.", "Discard")) { t.dirty = null; go(base, { show }); } };
  const structure = params.get("show") === "structure";
  const sub = h("div", { class: "row sub", role: "tablist", "aria-label": which }, h("button", { role: "tab", "aria-selected": String(!structure), onclick: to("") }, "Data"), h("button", { role: "tab", "aria-selected": String(structure), onclick: to("structure") }, "Structure"));
  if (structure) return showStructure(put, sub, about, say);
  return rowsOf(put, sub, params, t, say, { which, base, columns: about.columns, edit: about.columns.some((c) => c.key), empty: () => "Add one with Add row, or with INSERT in a query." });
}

async function view(put, params, which, t, say) {
  const about = known.views.find((v) => v.name === which);
  return rowsOf(put, h("div", { class: "row sub" }, h("span", { class: "dim" }, "View"), h("span", { class: "gap" }), about && button("query", "Open definition", () => newQuery(about.query + ";"))), params, t, say, { which, base: "view/" + encodeURIComponent(which), sql: true, empty: () => "The view finds nothing now." });
}

// rowsOf shows the rows of a table, or with sql, of a view.
async function rowsOf(put, sub, params, t, say, { which, base, columns, edit, sql, empty }) {
  const where = params.get("where") || "", sort = params.get("sort") || "", desc = params.has("desc"), size = Number(params.get("size")) || 100, page = Math.max(0, Number(params.get("page")) || 0);
  let g = null;
  const open = async (more, force) => {
    g?.finish();
    if (!force && t.dirty?.() && !await sure("Discard changes?", "Changes to the rows have not been saved.", "Discard")) return;
    t.dirty = null;
    const now = location.hash;
    go(base, { where, sort, desc: desc ? 1 : "", page: page || "", size: size === 100 ? "" : size, ...more });
    if (location.hash === now) paint(t, read(t.hash));
  };
  const input = h("input", { type: "text", class: "mono", value: where, placeholder: 'seats > 10 AND name = "Acme"', "aria-label": "Rows where", spellcheck: "false" });
  const saves = button("save", "Save", () => save(), { cls: "tool go", hidden: true }), undo = button("undo", "Discard", () => g.reset(), { hidden: true });
  const less = button("minus", "Delete row", () => { if (g?.any()) g.remove(); else toast("Select a row first."); });
  const more = button("plus", "Add row", () => g.add());
  const adds = () => { const pick = columns.map((c) => c.name); ask("Add a filter", [{ label: "Column", options: pick }, { label: "Is", options: Object.keys(operators) }, { label: "Value" }], "Add", (c, op, v) => { const col = columns.find((x) => x.name === c); open({ where: both(input.value.trim(), condition(col, operators[op], operators[op].includes("NULL") ? null : parse(col.type || "TEXT", v))), page: "" }); }); };
  const from = sql ? `FROM ${quote(which)}` : `IN ${quote(which)}`, cond = where ? " WHERE " + where : "";
  let rows = [], n = 0, names = [];
  const bar = h("form", { class: "row bar", onsubmit: (e) => { e.preventDefault(); open({ where: input.value.trim(), page: "" }); } },
    button("refresh", "", () => open({}), { title: "Refresh" }), edit && [more, less, saves, undo], h("span", { class: "line" }),
    h("label", { class: "row where" }, icon("filter"), h("span", {}, "WHERE"), input), h("button", { class: "tool" }, "Apply"), !sql && button("plus", "Filter", adds, { title: "Choose a column to filter by" }), where && h("button", { type: "button", class: "tool", onclick: () => open({ where: "", page: "" }) }, "Clear"), h("span", { class: "gap" }),
    exports(which, async () => { const [r] = await run(ordered(), [], { max: 10000 }); return { columns: r.columns || names, rows: r.rows || [], note: r.total ? `Only the first ${count(r.rows.length)} of ${count(r.total)} rows were exported.` : "" }; }));
  const ordered = () => (sql ? `SELECT * ${from}${cond}${sort && names.includes(sort) ? ` ORDER BY ${names.indexOf(sort) + 1}${desc ? " DESC" : ""}` : ""}` : `FIND RECORDS ${from}${cond}${sort ? ` ORDER BY ${quote(sort)}${desc ? " DESC" : ""}` : ""}`);
  const began = performance.now();
  try {
    // The condition is a part of a statement by design, but it must stay a condition.
    if (/;|--/.test(where.replace(/"(?:[^"]|"")*"|'(?:[^']|'')*'/g, ""))) throw new Failed("A condition cannot contain ; or -- outside quotes.");
    if (sql && sort) names = (await run(`SELECT * ${from} LIMIT 1`))[0].columns || [];
    const [r] = await run(`${ordered()} LIMIT ${size} OFFSET ${page * size}`);
    n = (await run(sql ? `SELECT COUNT(*) AS n ${from}${cond}` : `FIND COUNT(*) AS n ${from}${cond}`))[0].rows[0][0];
    rows = r.rows || [];
    if (r.columns) names = r.columns;
  } catch (e) {
    g = null; more.disabled = less.disabled = true;
    put(sub, bar, h("div", { class: "out" }, failed(e.message)));
    return;
  }
  columns = columns && !sql ? columns.filter((c) => !names.length || names.includes(c.name)) : names.map((c) => ({ name: c, type: "" }));
  const order = names.length ? columns.map((c) => names.indexOf(c.name)) : [];
  g = grid({
    columns, rows: rows.map((r) => order.map((i) => r[i])), first: page * size + 1, sort: sort && { name: sort, desc }, edit,
    onsort: (c) => open(sort !== c.name ? { sort: c.name, desc: "", page: "" } : !desc ? { desc: 1, page: "" } : { sort: "", desc: "", page: "" }),
    changed: () => { const k = g.pending().length; saves.hidden = undo.hidden = !k; saves.lastChild.textContent = `Save ${plural(k, "change")}`; showTabs(); },
    items: (c, v) => (v === undefined ? [] : [{ label: v === null ? "Filter: is NULL" : "Filter by this value", icon: "filter", run: () => open({ where: both(where, condition(c, "=", v)), page: "" }) }, { label: v === null ? "Filter: is not NULL" : "Filter out this value", run: () => open({ where: both(where, condition(c, "!=", v)), page: "" }) },
      c.refers && v !== null && { label: `Open in ${c.refers}`, icon: "table", run: () => { const other = known.tables.find((x) => quote(x.name) === c.refers || x.name === c.refers), k = other?.columns.find((x) => x.key); if (k) go("table/" + encodeURIComponent(other.name), { where: condition(k, "=", v) }); } }].filter(Boolean)),
  });
  if (edit) t.dirty = () => g.pending().length > 0;

  async function save() {
    g.finish();
    const args = [], keys = columns.filter((c) => c.key), put1 = (c, v) => literal(c.type, v, args), gone = [], set = [], add = [];
    for (const x of g.pending()) {
      const mine = () => keys.map((c) => `${quote(c.name)} = ${put1(c, x.old[columns.indexOf(c)])}`).join(" AND ");
      if (x.state === "new") {
        const some = columns.map((c, i) => [c, x.now[i]]).filter(([, v]) => v !== undefined);
        const need = keys.find((c) => !some.some(([o, v]) => o === c && v !== null));
        if (need) { toast(`A new row needs a value for ${need.name}, its key.`, true); return; }
        add.push(`INSERT INTO ${quote(which)} {${some.map(([c, v]) => `${quote(c.name)}: ${put1(c, v)}`).join(", ")}}`);
      } else if (x.state === "gone") gone.push(`REMOVE FROM ${quote(which)} WHERE ${mine()}`);
      else set.push(`UPDATE ${quote(which)} SET ${columns.map((c, i) => [c, i]).filter(([, i]) => x.now[i] !== x.old[i]).map(([c, i]) => `${quote(c.name)} = ${put1(c, x.now[i])}`).join(", ")} WHERE ${mine()}`);
    }
    const all = [...gone, ...set, ...add];
    if (!all.length) return;
    saves.disabled = true;
    try {
      const rs = await run(at.inTransaction ? all.join("; ") : `BEGIN; ${all.join("; ")}; COMMIT`, args);
      const missed = rs.filter((r) => /^(updated|removed) 0 /.test(r.message || "")).length;
      if (missed) toast(`${plural(missed, "row")} had been deleted by someone else, so ${missed === 1 ? "its change was" : "their changes were"} not made.`, true);
      else toast(at.inTransaction ? "Changed. Commit the transaction to keep it." : `Saved ${plural(all.length, "change")}`);
      t.dirty = null;
      refreshAll();
    } catch (e) { toast("Nothing was saved: " + e.message.replace(/^line \d+, column \d+: /, "") + ".", true); } finally { saves.disabled = false; }
  }
  t.save = edit && save;
  const sizes = h("select", { "aria-label": "Rows on a page", onchange: () => { const v = Number(sizes.value); sizes.value = size; open({ size: v === 100 ? "" : v, page: "" }); } }, [50, 100, 500, 1000].map((x) => h("option", { value: x, selected: x === size }, x + " rows")));
  const last = Math.max(0, Math.ceil(n / size) - 1), pager = (label, title, p, off) => h("button", { class: "tool", title, "aria-label": title, disabled: off, onclick: () => open({ page: p || "" }) }, label);
  const blank = h("div", { class: "empty over" }, h("strong", {}, where ? "No row meets this condition" : "No rows"), h("span", {}, where ? "" : empty()));
  put(sub, bar, h("div", { class: "out" }, g.el, !rows.length && blank), h("div", { class: "row bar foot" }, h("span", { class: "dim" }, rows.length ? `${count(page * size + 1)}–${count(page * size + rows.length)} of ${plural(n, "row")}` : plural(n, "row")), h("span", { class: "gap" }),
    pager("«", "First page", 0, page === 0), pager("‹", "Previous page", page - 1, page === 0), h("span", { class: "dim" }, `Page ${count(page + 1)} of ${count(last + 1)}`), pager("›", "Next page", page + 1, page >= last), pager("»", "Last page", last, page >= last), sizes));
  more.addEventListener("click", () => blank.remove());
  say(`${plural(n, "row")} · ${Math.round(performance.now() - began)} ms`);
}

addEventListener("keydown", (e) => {
  if ((e.metaKey || e.ctrlKey) && e.key === "s" && frame) { e.preventDefault(); const t = tabs.find((t) => t.key === keyOf(location.hash)); if (t?.dirty?.() || document.activeElement?.closest?.(".grid td")) t.save?.(); }
});

const types = ["TEXT", "INT", "FLOAT", "DECIMAL(12, 2)", "BOOL", "TIMESTAMP", "UUID"];

function showStructure(put, sub, t, say) {
  const n = quote(t.name);
  const columns = t.columns.map((c) => [c.name, c.type, c.key ? "PRIMARY KEY" : "", /\bNOT NULL\b/.test(c.more) || c.key ? "no" : "yes", (/\bDEFAULT\s+("(?:[^"]|"")*"|\S+)/.exec(c.more) || [])[1] ?? "", c.refers || ""]);
  const list = (heads, rows, none, dropping) => (rows.length ? h("table", { class: "facts" }, h("thead", {}, h("tr", {}, heads.map((x) => h("th", { scope: "col" }, x)), h("th"))), h("tbody", {}, rows.map((r) => h("tr", {}, r.map((x) => h("td", {}, x)), h("td", {}, dropping(r)))))) : h("p", { class: "dim" }, none));
  const minus = (title, text, q) => button("minus", "", () => ask(title + "?", [], "Drop", change1(() => run(q), "Dropped"), { text, danger: true }), { title });
  put(sub, h("div", { class: "row bar" }, button("refresh", "", refreshAll, { title: "Refresh" }),
    button("plus", "Add column", () => ask("Add a column", [{ label: "Name", required: true }, { label: "Type", options: types }, { label: "Value for existing rows (optional)", hint: "Needed if it must not be NULL and there are rows." }, { label: "Must not be NULL", check: true }], "Add", change1((c, type, fill, need) => {
      const args = [];
      return run(`ALTER COLLECTION ${n} ADD FIELD ${quote(c)}: ${type}${need ? " NOT NULL" : ""}${fill ? " FILL " + literal(type, parse(type, fill), args) : ""}`, args);
    }, "Added"))),
    button("plus", "Add index", () => ask("Add an index", [{ label: "Name", required: true }, { label: "Columns", required: true, hint: "In order, with commas between: " + t.columns.map((c) => c.name).join(", ") }, { label: "Unique", check: true }], "Add", change1((i, fields, unique) => run(`CREATE ${unique ? "UNIQUE " : ""}INDEX ${quote(i)} ON ${n} (${fields.split(",").map((f) => quote(f.trim())).join(", ")})`), "Added")))),
  h("div", { class: "out pad" }, h("h2", {}, "Columns"),
    list(["Name", "Type", "Key", "NULL", "Default", "References"], columns, "", (r) => !r[2] && minus(`Drop column ${r[0]}`, "This deletes its value in every row. It cannot be undone.", `ALTER COLLECTION ${n} DROP FIELD ${quote(r[0])}`)),
    h("h2", {}, "Indexes"), list(["Name", "Columns", "Kind"], t.indexes.map((x) => { const m = /^("(?:[^"]|"")*"|\S+)\s*\((.*?)\)\s*(.*)$/s.exec(x) || [x, x, "", ""]; return [m[1], m[2], m[3] || "index"]; }), "None. The primary key and references are indexed anyway.", (r) => minus(`Drop index ${r[0]}`, "Queries that use it become slower. No rows are deleted.", `DROP INDEX ${r[0]} ON ${n}`)),
    t.rules.length > 0 && [h("h2", {}, "Rules"), h("ul", {}, t.rules.map((r) => h("li", {}, h("code", {}, r))))],
    h("h2", {}, "Definition"), h("pre", { class: "ddl" }, `CREATE COLLECTION ${plainName(t.name)} WITH SCHEMA {\n${[...t.columns.map((c) => `  ${plainName(c.name)}: ${c.type}${c.more ? " " + c.more : ""}`), ...t.rules.map((r) => "  " + r)].join(",\n")}\n};`)));
  say(plural(t.columns.length, "column"));
}

// ---- Lists that INSPECT gives ----

const lists = {
  branches: ["Branches", "INSPECT BRANCHES", "", () => [button("plus", "New branch", () => ask("New branch", [{ label: "Name", required: true }], "Create", change1((b) => run("BRANCH " + quote(b)), "Created, and switched to it"), { text: `It starts from ${at.branch}.` }))],
    (r) => (r.state === "open" ? [{ label: "Switch to it", icon: "branch", off: r.branch === at.branch, run: () => act(() => run("USE BRANCH " + quote(r.branch)), "On branch " + r.branch) }, { label: "Preview its merge", icon: "query", off: r.branch === "main", run: () => newQuery(`INSPECT MERGE ${quote(r.branch)};\n-- MERGE ${quote(r.branch)};`) }] : [])],
  tasks: ["Tasks", "INSPECT TASKS", 'Give one to an agent with ASSIGN TASK "title" TO agent.'], agents: ["Agents", "INSPECT AGENTS", ""], triggers: ["Triggers", "INSPECT TRIGGERS", "Make one with CREATE TRIGGER."],
  advice: ["Index advice", "INSPECT ADVICE", "No index would have helped what has run since the database was opened."], decisions: ["Decisions", "INSPECT DECISIONS", 'Save one with DECIDE "what" BECAUSE k1.'],
  sources: ["Sources", "INSPECT SOURCES", ""], entities: ["Entities", "INSPECT ENTITIES", "Connect things with CONNECT."],
};

async function list(put, params, which, t, say) {
  if (!Object.hasOwn(lists, which)) throw new Failed("There is no such page.");
  const [title, q, none, tools, items] = lists[which];
  const [r] = await run(q), rows = r.rows || [], names = (r.columns || []).map((c) => c.toLowerCase());
  put(h("div", { class: "row bar" }, button("refresh", "", refreshAll, { title: "Refresh" }), tools?.(), h("span", { class: "gap" }), rows.length > 0 && exports(which, () => ({ columns: r.columns, rows }))), (r.notices || []).map((x) => h("p", { class: "note" }, x)),
    h("div", { class: "out" }, rows.length ? grid({ columns: r.columns.map((c) => ({ name: c.toLowerCase() })), rows, items: items && ((c, v, row) => items(Object.fromEntries(names.map((k, i) => [k, row.now[i]])))) }).el : h("div", { class: "empty" }, h("strong", {}, `No ${title.toLowerCase()}`), none)));
  say(plural(rows.length, "row"));
}

// ---- Claims ----

async function claims(put, params, which, t, say) {
  const words = params.get("q") || "", all = params.has("all");
  const input = h("input", { type: "search", value: words, placeholder: "Search claims by their words", "aria-label": "Search claims" });
  const search = () => go("claims", { q: input.value.trim(), all: every.checked ? 1 : "" });
  const every = h("input", { type: "checkbox", checked: all, onchange: search });
  const [r] = await run(`RECALL *${words ? " MATCHING $1" : ""}${all ? " INCLUDE ALL" : ""} LIMIT 1000`, words ? [words] : []);
  const rows = r.rows || [];
  put(h("form", { class: "row bar", onsubmit: (e) => { e.preventDefault(); search(); } }, button("refresh", "", refreshAll, { title: "Refresh" }), input, h("button", { class: "tool" }, "Search"), h("label", { class: "row" }, every, "Include stale and withdrawn"), h("span", { class: "gap" }), rows.length > 0 && exports("claims", () => ({ columns: r.columns, rows }))),
    (r.notices || []).map((x) => h("p", { class: "note" }, x.replace("; INCLUDE ALL shows everything", ""))), rows.length === 1000 && h("p", { class: "note" }, "The first 1,000 claims. Search to find others."),
    h("div", { class: "out" }, rows.length ? grid({ columns: r.columns.map((c) => ({ name: c.toLowerCase() })), rows, onopen: (row) => go("claim/" + String(row[0]).trim()), items: (c, v, row) => [{ label: "Open claim", icon: "claim", run: () => go("claim/" + String(row.now[0]).trim()) }] }).el :
      h("div", { class: "empty" }, h("strong", {}, words ? "No claim has these words" : "No claims yet"), !words && [h("span", {}, "A claim is something an agent holds to be true, and why. Save one in a query:"), h("code", {}, 'REMEMBER acme.size = "large" EVIDENCE "contract";')])));
  say(plural(rows.length, "claim"));
}

// word shows the state, and why gives the rest, of "stale: k1 was revised".
const word = (s) => String(s || "").split(":")[0];
const why = (s) => String(s || "").split(":").slice(1).join(":").trim();
const badge = (s) => h("span", { class: "state " + word(s) }, word(s));

function card(c, { buttons } = {}) {
  const id = String(c.id).trim();
  return h("div", { class: "claim" },
    h("div", {}, /^k\d+$/.test(id) ? h("a", { class: "text", href: "#/claim/" + id }, c.claim) : h("span", { class: "text" }, c.claim), badge(c.state)),
    h("div", { class: "dim" }, h("span", {}, id), h("span", {}, c.kind), typeof c.confidence === "number" && h("span", {}, `confidence ${c.confidence}`), c.source && h("span", {}, c.source)),
    why(c.state) && h("div", { class: "note" }, why(c.state)), c.evidence && h("div", { class: "dim" }, "Evidence: " + c.evidence), buttons && h("div", { class: "row" }, buttons));
}

// value reads what someone typed as a number, true, false, or else as text.
function value(s) {
  const t = s.trim();
  if (/^-?(0|[1-9]\d*)(\.\d+)?$/.test(t) && String(Number(t)) === t) return Number(t);
  if (t === "true" || t === "false") return t === "true";
  if (/^"[^]*"$/.test(t) && t.length > 1) return t.slice(1, -1);
  return s;
}

const because = (n) => ` BECAUSE $${n}`, reason = { label: "Why (optional)" };

function actions(c, old) {
  const id = String(c.id).trim();
  return [
    old && h("button", { onclick: () => act(() => run("VALIDATE " + id), `${id} still holds`), title: "It still follows from what it rests on, as that is now" }, "Still true"),
    !old && h("button", { onclick: () => ask(`Confirm ${id}`, [reason], "Confirm", change1((w) => run(`CONFIRM ${id}${w ? because(1) : ""}`, w ? [w] : []), "Confirmed")), title: "It proved right, which raises trust in its source" }, "Confirm"),
    h("button", { onclick: () => ask(`Revise ${id}`, [{ label: "New value", required: true, hint: 'A number, true or false is read as such. Put it in "quotes" to keep it text.' }, reason], "Revise", change1((v, w) => run(`REVISE ${id} TO $1${w ? because(2) : ""}`, w ? [value(v), w] : [value(v)]), "Revised")) }, "Revise"),
    h("button", { onclick: () => ask(`Withdraw ${id}`, [reason, { label: "It was wrong, so trust its source less", check: true }], "Withdraw", change1((w, wrong) => run(`INVALIDATE ${id}${wrong ? " AS WRONG" : ""}${w ? because(1) : ""}`, w ? [w] : []), "Withdrawn")) }, "Withdraw"),
  ];
}

const depth = (c) => Math.floor(String(c.id).match(/^ */)[0].length / 2) - 1; // those directly below are 0
const waits = (c) => (/(k\d+) is stale/.exec(why(c.state)) || [])[1]; // it can be judged only once that has been

async function claim(put, params, id, t, say) {
  if (!/^k\d+$/.test(id)) throw new Failed("There is no such claim.");
  const [basis, impact, history] = await run(`WHY ${id}; IMPACT ${id}; HISTORY ${id}`);
  const [c, ...rests] = objects(basis), [, ...on] = objects(impact);
  const chain = (l, none) => (l.length ? h("ol", { class: "chain" }, l.map((x, i) => h("li", { class: "d" + Math.min(3, depth(x)) + (i && depth(x) > depth(l[i - 1]) ? " under" : "") }, card(x)))) : h("p", { class: "dim" }, none));
  put(h("div", { class: "row bar" }, button("refresh", "", refreshAll, { title: "Refresh" }), word(c.state) !== "invalidated" && !waits(c) && actions(c, word(c.state) === "stale")),
    h("div", { class: "out pad" }, h("h1", { class: "mono" }, c.claim),
      h("dl", {}, [["State", badge(c.state)], ["Claim", id], ["Kind", c.kind], ["Confidence", c.confidence], ["Source", c.source], ["Evidence", c.evidence]].filter(([, v]) => v !== "" && v !== null && v !== undefined).map(([k, v]) => h("div", {}, h("dt", {}, k), h("dd", {}, v)))),
      why(c.state) && h("p", { class: "note" }, why(c.state), waits(c) && [". Settle ", h("a", { href: "#/claim/" + waits(c) }, waits(c)), " first."]), c.note && h("p", {}, c.note),
      h("div", { class: "cols" }, h("section", {}, h("h2", {}, "What it rests on"), chain(rests, "Nothing else in the database.")), h("section", {}, h("h2", {}, "What rests on it"), chain(on, "Nothing, so changing it affects no other claim."))),
      h("h2", {}, "History"), h("div", { class: "inline" }, grid({ columns: history.columns.map((x) => ({ name: x.toLowerCase() })), rows: history.rows }).el)));
  say(id);
}

async function review(put, params, which, t, say) {
  const [conflicts] = await run("INSPECT CONFLICTS"), [old] = await run('RECALL * INCLUDE STALE WHERE state = "stale" LIMIT 200');
  const disputed = objects(conflicts), aged = objects(old), about = {};
  for (let i = 0; i < disputed.length; i += 200) {
    const ids = disputed.slice(i, i + 200).map((c) => `'${c.id}'`).join(",");
    for (const k of objects((await run(`SELECT id, subject, attribute FROM knowledge WHERE id IN (${ids})`))[0])) about[k.id] = k;
  }
  const groups = new Map();
  for (const c of disputed) { const k = about[c.id] ? JSON.stringify([about[c.id].subject, about[c.id].attribute]) : c.id; groups.set(k, [...(groups.get(k) || []), c]); }
  const bar = h("div", { class: "row bar" }, button("refresh", "", refreshAll, { title: "Refresh" }));
  say(`${plural(disputed.length + aged.length, "claim")} to review`);
  if (!disputed.length && !aged.length) { put(bar, h("div", { class: "out" }, h("div", { class: "empty" }, h("strong", {}, "Nothing needs review"), "Claims that contradict each other, or rest on something that has changed, appear here."))); return; }
  put(bar, h("div", { class: "out pad" },
    disputed.length > 0 && [h("h2", {}, "Contradictions"), h("p", { class: "dim" }, "These cannot all be true. Keeping one withdraws the others."),
      [...groups.values()].map((g) => h("div", { class: "group" }, g.map((c) => card(c, { buttons: about[c.id] && [h("button", { onclick: () => ask(`Keep ${c.id}`, [reason], "Keep it", change1((w) => run(`RECONCILE ${quote(about[c.id].subject)}.${quote(about[c.id].attribute)} PREFER ${c.id}${w ? because(1) : ""}`, w ? [w] : []), `Kept ${c.id}`)) }, "Keep this one")] }))))],
    aged.length > 0 && [h("h2", {}, "Stale"), h("p", { class: "dim" }, "Something these rest on has changed. Start with those that do not wait for another."),
      h("div", { class: "group" }, [...aged].sort((a, b) => !!waits(a) - !!waits(b)).map((c) => card(c, { buttons: waits(c) ? null : actions(c, true) })))]));
}

if (loggedIn()) start(); else leave();
