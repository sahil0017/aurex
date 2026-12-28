// The editor for statements: a text field with its text drawn in colour behind it, line
// numbers, and a list of words to complete.

import { h } from "./core.js";

export const keywords = `ADD AFTER AGENT AGENTS ALL ALTER AND ANALYZE ANY APPROXIMATE AS ASC ASSIGN AT BECAUSE BEFORE BEGIN BETWEEN BRANCH BRANCHES BUDGET BY CASCADE CASE CHECK CHECKPOINT COLLECTION COLLECTIONS COMMIT COMPLETE CONCURRENT CONFIDENCE CONFIRM CONFLICTS CONNECT CREATE CROSS DATABASE DECIDE DECISIONS DEFAULT DELETE DERIVED DESC DISCARD DISCONNECT DISTINCT DROP ELSE EMBED EMBEDDING END ENTITIES EVERY EVIDENCE EXCEPT EXISTS EXPLAIN FACT FAIL FALSE FIELD FILL FIND FOR FROM GRANT GRAPH GROUP HAVING HELP HISTORY HYPOTHESIS IMPACT IN INCLUDE INDEX INFERENCE INNER INSERT INSPECT INTERSECT INTO INVALIDATE IS JOIN KEY KNOWLEDGE LEFT LIKE LIMIT MATCHING MERGE NEAR NEXT NOT NULL OBSERVATION OFFSET ON OR ORDER OVER PARTITION PATH PREFER PRIMARY RECALL RECONCILE RECORDS REFERENCES REFUSE REGISTER RELEASE REMEMBER REMOVE RENAME RESUME RETRY REVISE REVOKE ROLLBACK ROUTER SANDBOXED SCHEMA SELECT SET SOURCE SOURCES STALE STATE TABLE TASK TASKS TENANT TENANTS THEN TO TOKEN TRACE TRIGGER TRIGGERS TRUE UNION UNIQUE UPDATE USE VALIDATE VALUES VIEW VIEWS WHEN WHERE WHY WITH WRONG BOOL DECIMAL FLOAT INT TEXT TIMESTAMP UUID COUNT SUM AVG MIN MAX`.split(" ");
const known = new Set(keywords);
const token = /(--[^\n]*)|("(?:[^"]|"")*"?|'(?:[^']|'')*'?)|(\$\w+)|(\b\d+(?:\.\d+)?\b)|([A-Za-z_]\w*)|(;)/g;

// statements returns where each starts and ends.
export function statements(text) {
  const out = [];
  let from = 0;
  for (const m of text.matchAll(token)) if (m[6]) { out.push([from, m.index]); from = m.index + 1; }
  out.push([from, text.length]);
  return out.filter(([a, b]) => text.slice(a, b).replace(/--[^\n]*/g, "").trim());
}

function paint(text) {
  if (text.length > 100_000) return [text]; // too slow to do at each key
  const out = [];
  let from = 0;
  for (const m of text.matchAll(token)) {
    const kind = m[1] ? "c" : m[2] ? "s" : m[3] ? "p" : m[4] ? "n" : m[5] && known.has(m[5].toUpperCase()) ? "k" : "";
    if (!kind) continue;
    out.push(text.slice(from, m.index), h("span", { class: "t-" + kind }, m[0]));
    from = m.index + m[0].length;
  }
  out.push(text.slice(from));
  return out;
}

// editor makes one. words returns names to offer: { word, note }.
export function editor({ text, words, onchange, onrun }) {
  const area = h("textarea", { spellcheck: "false", autocapitalize: "off", autocomplete: "off", wrap: "off", "aria-label": "Statements", "aria-autocomplete": "list", placeholder: "SELECT * FROM customers LIMIT 20;\nRECALL *;" });
  const colours = h("pre", { "aria-hidden": "true" }), lines = h("div", { class: "lines", "aria-hidden": "true" }), list = h("ul", { class: "words", role: "listbox", hidden: true });
  const el = h("div", { class: "editor" }, lines, h("div", { class: "code" }, colours, area), list);
  let wrong = 0, offered = [], chosen = 0;

  const follow = () => { colours.style.transform = `translate(${-area.scrollLeft}px, ${-area.scrollTop}px)`; lines.style.setProperty("--up", -area.scrollTop + "px"); };
  const draw = () => {
    colours.replaceChildren(...paint(area.value));
    const n = area.value.split("\n").length;
    if (lines.childElementCount !== n || wrong) lines.replaceChildren(...Array.from({ length: n }, (_, i) => h("span", { class: i + 1 === wrong ? "wrong" : "" }, i + 1)));
    follow();
  };
  const changed = () => { if (wrong) { wrong = 0; lines.replaceChildren(); } draw(); onchange(area.value); };
  const hide = () => { list.hidden = true; offered = []; };

  const typed = () => /[A-Za-z_]\w*$/.exec(area.value.slice(0, area.selectionStart))?.[0] || "";
  function offer(always) {
    const w = typed(), low = w.toLowerCase(), before = area.value.slice(0, area.selectionStart);
    const last = before.split("\n").at(-1);
    if ((!always && w.length < 2) || area.selectionStart !== area.selectionEnd || /--/.test(last) || (last.match(/"/g) || []).length % 2) return hide();
    const seen = new Set();
    offered = [...words(), ...keywords.map((k) => ({ word: k, note: "" }))].filter((x) => x.word.toLowerCase().startsWith(low) && !seen.has(x.word) && seen.add(x.word)).slice(0, 9);
    if (!offered.length || (!always && offered[0].word.toLowerCase() === low)) return hide();
    chosen = 0;
    show();
    list.hidden = false;
    const style = getComputedStyle(area), wide = measure(style.font), high = parseFloat(style.lineHeight);
    const x = lines.offsetWidth + 10 + (last.length - w.length) * wide - area.scrollLeft, y = 8 + before.split("\n").length * high - area.scrollTop;
    list.style.left = Math.max(0, Math.min(x, el.clientWidth - 250)) + "px";
    list.style.top = (y + list.offsetHeight > el.clientHeight && y > list.offsetHeight + high ? y - high - list.offsetHeight : y) + "px";
  }
  const show = () => list.replaceChildren(...offered.map((x, i) => h("li", { role: "option", "aria-selected": String(i === chosen), onpointerdown: (e) => { e.preventDefault(); chosen = i; take(); } }, h("span", {}, x.word), h("small", {}, x.note))));
  function take() {
    const w = typed();
    area.setSelectionRange(area.selectionStart - w.length, area.selectionStart);
    const word = offered[chosen].word;
    hide();
    document.execCommand("insertText", false, /^[A-Za-z_]\w*$/.test(word) ? word : '"' + word.replaceAll('"', '""') + '"');
    hide();
  }

  area.addEventListener("input", () => { changed(); offer(false); });
  area.addEventListener("scroll", () => { follow(); hide(); });
  area.addEventListener("blur", hide);
  area.addEventListener("click", hide);
  let leave = false; // Escape, then Tab, goes to the next control
  area.addEventListener("keydown", (e) => {
    const mod = e.metaKey || e.ctrlKey;
    if (!list.hidden) {
      if (e.key === "ArrowDown" || e.key === "ArrowUp") { e.preventDefault(); chosen = (chosen + (e.key === "ArrowDown" ? 1 : offered.length - 1)) % offered.length; show(); return; }
      if ((e.key === "Enter" && !mod) || e.key === "Tab") { e.preventDefault(); take(); return; }
      if (e.key === "Escape") { e.preventDefault(); hide(); return; }
    }
    if (e.key === "Enter" && mod) { e.preventDefault(); hide(); onrun(e.shiftKey); } else if (e.key === " " && e.ctrlKey) { e.preventDefault(); offer(true); } else if (e.key === "Tab" && !leave && !e.shiftKey) { e.preventDefault(); document.execCommand("insertText", false, "  "); } else if (e.key === "/" && mod) { e.preventDefault(); comment(); }
    leave = e.key === "Escape";
  });
  function comment() {
    const v = area.value, a = v.lastIndexOf("\n", area.selectionStart - 1) + 1;
    let b = v.indexOf("\n", area.selectionEnd);
    if (b < 0) b = v.length;
    const some = v.slice(a, b).split("\n"), off = some.every((l) => /^\s*(--|$)/.test(l));
    const next = some.map((l) => (off ? l.replace(/^(\s*)-- ?/, "$1") : "-- " + l)).join("\n");
    area.setSelectionRange(a, b);
    document.execCommand("insertText", false, next);
    area.setSelectionRange(a, a + next.length);
  }
  area.value = text;
  draw();
  return {
    el, area,
    set(t) { area.focus(); area.select(); document.execCommand("insertText", false, t); hide(); },
    // chosen is the text selected, or else the statement at the cursor, and where it starts.
    selected: () => (area.value.slice(area.selectionStart, area.selectionEnd).trim() ? [area.value.slice(area.selectionStart, area.selectionEnd), area.selectionStart] : null),
    current() {
      const all = statements(area.value), i = area.selectionStart;
      const s = all.find(([, b]) => i <= b + 1) || all.at(-1);
      return s ? [area.value.slice(...s), s[0]] : null;
    },
    fail(place) { // marks where a statement went wrong
      wrong = area.value.slice(0, place).split("\n").length;
      lines.replaceChildren(); draw();
      area.focus(); area.setSelectionRange(place, place);
    },
    clear() { if (wrong) { wrong = 0; lines.replaceChildren(); draw(); } },
  };
}

let canvas;
function measure(font) {
  canvas ||= document.createElement("canvas").getContext("2d");
  canvas.font = font;
  return canvas.measureText("0").width;
}
