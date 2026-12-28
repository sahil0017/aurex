// A grid of rows: cells to move between with the keys, columns to resize and sort by, and,
// if it can be edited, changes that wait to be saved.

import { asText, h, icon, parse } from "./core.js";
import { button, closeMenu, copy, download, drag, look, menu, toast } from "./parts.js";

// The server sends integers that JavaScript would round as text.
const numeric = (v) => typeof v === "number" || /^-?\d{16,19}$/.test(v);
let grids = 0;

// grid shows rows. Columns are { name, type, key }. With edit, cells can be changed; changed
// is called when what waits to be saved does. items adds to the menu of a cell.
export function grid({ columns, rows, first = 1, sort, onsort, edit, changed, items, onopen }) {
  const id = "g" + ++grids;
  // state is "", "new" or "gone"; old is what is in the database.
  let all = rows.map((v) => ({ now: [...v], old: v, state: "" }));
  const nums = columns.map((c, i) => (c.type ? /^(INT|FLOAT|DECIMAL)/i.test(c.type) : rows.some((r) => typeof r[i] === "number") && rows.every((r) => r[i] === null || numeric(r[i]))));
  const wide = columns.map((c, i) => {
    let most = Math.max(c.name.length + 3, (c.type || "").length);
    for (const r of rows.slice(0, 200)) most = Math.max(most, asText(r[i]).length);
    return Math.max(64, Math.min(380, Math.round(most * 7.9 + 24)));
  });
  let row = -1, col = 0, picked = new Set(), anchor = 0, editing = null;

  const cols = columns.map(() => h("col"));
  const corner = h("th", { class: "no", scope: "col" }, "#");
  const heads = columns.map((c, i) => {
    const grip = h("span", { class: "grip" });
    drag(grip, () => wide[i], (from, dx) => { wide[i] = Math.max(40, from + dx); size(); });
    grip.addEventListener("click", (e) => e.stopPropagation());
    const by = sort && sort.name === c.name;
    return h("th", { scope: "col", class: nums[i] ? "num" : "", "aria-sort": by ? (sort.desc ? "descending" : "ascending") : undefined },
      h(onsort ? "button" : "span", { class: "head", type: onsort ? "button" : undefined, title: c.type ? `${c.name} ${c.type}` : c.name, onclick: onsort && (() => onsort(c, i)) }, c.key && icon("key"), h("b", {}, c.name), by && h("i", {}, sort.desc ? "▼" : "▲"), c.type && h("small", {}, c.type.toLowerCase())), grip);
  });
  const body = h("tbody");
  const table = h("table", { role: "grid", "aria-rowcount": rows.length }, h("colgroup", {}, h("col"), cols, h("col")), h("thead", {}, h("tr", {}, corner, heads, h("th", { class: "rest" }))), body);
  const el = h("div", { class: "grid", tabindex: "0" }, table);
  const size = () => {
    const no = 28 + String(first + all.length).length * 8;
    table.querySelector("col").style.width = no + "px";
    cols.forEach((c, i) => { c.style.width = wide[i] + "px"; });
    table.style.width = `max(100%, ${no + wide.reduce((a, b) => a + b, 0) + 1}px)`;
  };

  function fill(td, r, c) {
    const x = all[r], v = x.now[c];
    td.className = [nums[c] ? "num" : "", x.state === "" && x.now[c] !== x.old[c] ? "changed" : ""].join(" ").trim();
    if (v === null) td.replaceChildren(h("i", {}, "NULL"));
    else if (v === undefined) td.replaceChildren(h("i", {}, columns[c].key ? "required" : "default"));
    else {
      const t = asText(v), some = t.length > 400 ? t.slice(0, 400) + "…" : t;
      if (!edit && /^\s*k\d+$/.test(t)) td.replaceChildren(t.match(/^\s*/)[0].replaceAll(" ", "\u00a0"), h("a", { href: "#/claim/" + t.trim(), tabindex: "-1" }, t.trim()));
      else td.replaceChildren(some.replace(/\r?\n/g, " ↵ "));
    }
  }
  const line = (x, r) => {
    const tr = h("tr", { class: x.state }, h("td", { class: "no" }, x.state === "new" ? "+" : first + r));
    columns.forEach((_, c) => { const td = h("td", { id: `${id}-${r}-${c}` }); fill(td, r, c); tr.append(td); });
    tr.append(h("td", { class: "rest" }));
    return tr;
  };
  function draw() { body.replaceChildren(...all.map(line)); size(); mark(); }
  const at = (r, c) => body.children[r]?.children[c + 1];

  function mark(scroll) {
    for (const e of body.querySelectorAll(".here, .picked")) e.classList.remove("here", "picked");
    for (const r of picked) body.children[r]?.classList.add("picked");
    const td = at(row, col);
    if (!td) { el.removeAttribute("aria-activedescendant"); return; }
    td.classList.add("here");
    el.setAttribute("aria-activedescendant", td.id);
    if (scroll) {
      const head = table.tHead.offsetHeight, left = corner.offsetWidth;
      if (td.offsetTop - head < el.scrollTop) el.scrollTop = td.offsetTop - head;
      else if (td.offsetTop + td.offsetHeight > el.scrollTop + el.clientHeight) el.scrollTop = td.offsetTop + td.offsetHeight - el.clientHeight;
      if (td.offsetLeft - left < el.scrollLeft) el.scrollLeft = td.offsetLeft - left;
      else if (td.offsetLeft + td.offsetWidth > el.scrollLeft + el.clientWidth) el.scrollLeft = Math.min(td.offsetLeft - left, td.offsetLeft + td.offsetWidth - el.clientWidth);
    }
  }
  function move(r, c, extend) {
    if (!all.length) return;
    row = Math.max(0, Math.min(all.length - 1, r)); col = Math.max(0, Math.min(columns.length - 1, c));
    if (extend) { picked = new Set(); for (let i = Math.min(anchor, row); i <= Math.max(anchor, row); i++) picked.add(i); } else { picked = new Set([row]); anchor = row; }
    mark(true);
  }

  function put(r, c, v) {
    all[r].now[c] = v;
    fill(at(r, c), r, c);
    mark();
    changed?.();
  }
  function start(first) {
    if (!edit || row < 0 || all[row].state === "gone") return;
    finish(true);
    const r = row, c = col, td = at(r, c), v = all[r].now[c], type = columns[c].type;
    const input = /^BOOL/i.test(type) ? h("select", { "aria-label": columns[c].name }, ["true", "false", "NULL"].map((o) => h("option", { selected: o === String(v ?? "NULL") }, o))) :
      h("input", { value: first ?? asText(v), "aria-label": columns[c].name, spellcheck: "false" });
    editing = (keep) => {
      if (keep) {
        const same = first === undefined && input.value === asText(v);
        try { if (!same) { const next = input.value === "NULL" && input.tagName === "SELECT" ? null : parse(type, input.value); editing = null; put(r, c, next); } } catch (e) {
          toast(e.message, true);
          if (keep === "stay") { input.focus(); return false; }
        }
      }
      editing = null;
      fill(td, r, c); mark();
      return true;
    };
    td.replaceChildren(input);
    td.classList.add("editing");
    input.focus({ preventScroll: true });
    if (first === undefined) input.select?.();
    input.addEventListener("blur", () => finish(true));
    input.addEventListener("keydown", (e) => {
      e.stopPropagation();
      const next = { Enter: [1, 0], Tab: [0, e.shiftKey ? -1 : 1] }[e.key];
      if (e.key === "Escape") { finish(false); el.focus(); } else if (next) { e.preventDefault(); if (finish("stay")) { el.focus(); move(r + next[0], c + next[1]); } }
    });
  }
  function finish(keep) { return editing ? editing(keep) : true; }

  function remove() {
    if (!edit) return;
    const some = [...picked].sort((a, b) => b - a), undo = some.every((r) => all[r].state === "gone");
    for (const r of some) { if (all[r].state === "new") all.splice(r, 1); else all[r].state = undo ? "" : "gone"; }
    picked.clear(); row = Math.min(row, all.length - 1);
    draw(); changed?.();
  }
  const rowsPicked = () => [...picked].sort((a, b) => a - b).map((r) => all[r].now);
  const tabs = (list) => list.map((r) => r.map((v) => asText(v).replace(/[\t\r\n]+/g, " ")).join("\t")).join("\n");
  const copyHere = () => copy(picked.size > 1 ? tabs(rowsPicked()) : asText(all[row].now[col]));

  const place = (e) => { const td = e.target.closest?.("td"); const tr = td?.parentElement; return tr && tr.parentElement === body && !td.classList.contains("rest") ? [tr.sectionRowIndex, td.cellIndex - 1] : null; };
  body.addEventListener("pointerdown", (e) => {
    const p = place(e);
    if (!p || e.target.closest("input, select, a")) return;
    if (e.button === 2 && picked.has(p[0])) { row = p[0]; col = Math.max(0, p[1]); mark(); return; }
    if (e.metaKey || e.ctrlKey) { row = p[0]; col = Math.max(0, p[1]); if (!picked.delete(row)) picked.add(row); anchor = row; mark(); } else move(p[0], Math.max(0, p[1]), e.shiftKey);
  });
  body.addEventListener("dblclick", (e) => { const p = place(e); if (p && p[1] >= 0 && !editing) open(); });
  const open = () => {
    if (row < 0) return;
    if (edit) start();
    else if (onopen) onopen(all[row].now);
    else look(columns[col].name, all[row].now[col] === null ? "NULL" : pretty(all[row].now[col]));
  };
  function choices(x, y) {
    if (row < 0) return;
    const c = columns[col], v = all[row].now[col], r = row, k = col;
    menu(x, y, [
      { label: picked.size > 1 ? `Copy ${picked.size} rows` : "Copy value", icon: "list", run: copyHere, hint: "⌘C" },
      picked.size === 1 && { label: "Copy row", run: () => copy(tabs(rowsPicked())) },
      { label: "View value", icon: "view", run: () => look(c.name, v === null || v === undefined ? "NULL" : pretty(v)) },
      null, ...(items ? items(c, v, all[row]) : []), null,
      edit && { label: "Edit", icon: "query", run: () => start(), hint: "Enter", off: all[r].state === "gone" },
      edit && { label: "Set to NULL", run: () => { put(r, k, null); el.focus(); }, off: c.key || all[r].state === "gone" },
      edit && { label: [...picked].every((i) => all[i].state === "gone") ? "Keep" : picked.size > 1 ? `Delete ${picked.size} rows` : "Delete row", icon: "minus", danger: true, run: () => { remove(); el.focus(); } },
    ].filter((i) => i !== false && i !== undefined));
  }
  body.addEventListener("contextmenu", (e) => { if (!place(e) || e.target.closest("input")) return; e.preventDefault(); el.focus({ preventScroll: true }); choices(e.clientX, e.clientY); });
  el.addEventListener("focus", () => { if (row < 0 && all.length) move(0, 0); });
  el.addEventListener("scroll", closeMenu);
  el.addEventListener("keydown", (e) => {
    if (e.target !== el || !all.length) return;
    const mod = e.metaKey || e.ctrlKey, page = Math.max(1, Math.floor(el.clientHeight / 26) - 2);
    const to = { ArrowUp: [row - 1, col], ArrowDown: [row + 1, col], ArrowLeft: [row, col - 1], ArrowRight: [row, col + 1], PageUp: [row - page, col], PageDown: [row + page, col], Home: [mod ? 0 : row, 0], End: [mod ? all.length : row, columns.length] }[e.key];
    if (to) { e.preventDefault(); move(...to, e.shiftKey); } else if (mod && e.key === "c") { if (!String(getSelection())) { e.preventDefault(); copyHere(); } } else if (mod && e.key === "a") { e.preventDefault(); picked = new Set(all.keys()); mark(); } else if (e.key === "Enter" || e.key === "F2") { e.preventDefault(); open(); } else if ((e.key === "ContextMenu" || (e.key === "F10" && e.shiftKey)) && row >= 0) { e.preventDefault(); const b = at(row, col).getBoundingClientRect(); choices(b.left + 10, b.bottom); } else if (edit && (e.key === "Delete" || e.key === "Backspace")) { e.preventDefault(); remove(); } else if (edit && !mod && !e.altKey && e.key.length === 1) { e.preventDefault(); start(e.key); }
  });
  draw();
  return {
    el, finish: () => finish(true), remove, any: () => picked.size > 0,
    add() {
      all.push({ now: columns.map(() => undefined), old: [], state: "new" });
      draw(); changed?.(); el.focus(); move(all.length - 1, 0); start();
    },
    // pending lists what waits to be saved.
    pending: () => all.filter((x) => x.state || x.now.some((v, i) => v !== x.old[i])),
    reset() { all = rows.map((v) => ({ now: [...v], old: v, state: "" })); picked.clear(); row = -1; draw(); changed?.(); },
  };
}

const pretty = (v) => (typeof v === "object" ? JSON.stringify(v, null, 2) : String(v));

const csvCell = (v) => { const t = asText(v); return /[",\r\n]/.test(t) ? '"' + t.replaceAll('"', '""') + '"' : t; };

// exports is a button that saves rows as a file. get returns { columns, rows }, perhaps later.
export function exports(file, get) {
  const save = async (kind) => {
    try {
      const { columns, rows, note } = await get();
      if (kind === "csv") download(file + ".csv", "text/csv", [columns, ...rows].map((r) => r.map(csvCell).join(",")).join("\r\n") + "\r\n");
      else download(file + ".json", "application/json", JSON.stringify(rows.map((r) => Object.fromEntries(columns.map((c, i) => [c, r[i]]))), null, 2) + "\n");
      if (note) toast(note, true);
    } catch (e) { toast(e.message, true); }
  };
  return button("down", "Export", (e) => { const b = e.currentTarget.getBoundingClientRect(); menu(b.left, b.bottom + 3, [{ label: "CSV", run: () => save("csv") }, { label: "JSON", run: () => save("json") }]); }, { "aria-haspopup": "menu" });
}
