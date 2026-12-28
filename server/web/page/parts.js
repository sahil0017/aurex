// Menus, dialogs and messages.

import { h, icon } from "./core.js";

// button makes one with an icon, and a label or a title.
export function button(which, label, onclick, more = {}) {
  const { title, cls, ...rest } = more;
  return h("button", { type: "button", class: cls || (label ? "tool" : "tool only"), onclick, title: title || (label ? undefined : more["aria-label"]), "aria-label": label ? undefined : title, ...rest }, icon(which), label);
}

let shownMenu = null;
export function closeMenu() { if (shownMenu) { const m = shownMenu; shownMenu = null; m.el.remove(); m.back?.focus({ preventScroll: true }); } }

// menu shows items, which are { label, icon, run, danger, hint, off } or null for a line.
export function menu(x, y, items) {
  closeMenu();
  const el = h("div", { class: "menu", role: "menu" }, items.filter((i, n, all) => i || (n && n < all.length - 1 && all[n - 1])).map((i) => (i ? h("button", {
    role: "menuitem", class: i.danger ? "danger" : "", disabled: i.off, onclick: () => { closeMenu(); i.run(); },
  }, i.icon ? icon(i.icon) : h("span", { class: "icon" }), h("span", {}, i.label), i.hint && h("kbd", {}, i.hint)) : h("hr"))));
  shownMenu = { el, back: document.activeElement };
  document.body.append(el);
  el.style.left = Math.max(4, Math.min(x, innerWidth - el.offsetWidth - 6)) + "px";
  el.style.top = Math.max(4, Math.min(y, innerHeight - el.offsetHeight - 6)) + "px";
  const all = [...el.querySelectorAll("button:not(:disabled)")];
  all[0]?.focus();
  el.addEventListener("keydown", (e) => {
    const n = all.indexOf(document.activeElement);
    if (e.key === "Escape" || e.key === "Tab") { e.preventDefault(); closeMenu(); }
    if (e.key === "ArrowDown" || e.key === "ArrowUp") { e.preventDefault(); all[(n + (e.key === "ArrowDown" ? 1 : all.length - 1)) % all.length].focus(); }
  });
}
addEventListener("pointerdown", (e) => { if (shownMenu && !shownMenu.el.contains(e.target)) { shownMenu.back = null; closeMenu(); } }, true);
addEventListener("blur", closeMenu);

const stack = h("div", { class: "toasts" });
export function toast(message, bad) {
  if (!stack.isConnected) document.body.append(stack);
  const t = h("div", { class: "toast" + (bad ? " bad" : ""), role: bad ? "alert" : "status" }, h("span", {}, message), h("button", { class: "tool only", "aria-label": "Dismiss", onclick: () => t.remove() }, icon("close")));
  stack.append(t);
  while (stack.children.length > 4) stack.firstChild.remove();
  setTimeout(() => t.remove(), bad ? 12000 : 4000);
}

// ask opens a dialog and calls done with the values of its fields. It stays open with the
// reason if that fails. A field has label, value, hint, required, check or options.
export function ask(title, fields, label, done, { text, danger } = {}) {
  const box = h("dialog", { "aria-label": title, onclose: () => box.remove() });
  const inputs = fields.map((f) => (f.options ? h("select", {}, f.options.map((o) => h("option", { value: o, selected: o === f.value }, o))) :
    h("input", { type: f.check ? "checkbox" : "text", required: f.required, value: f.value || "", class: f.mono ? "mono" : "", spellcheck: "false", autocomplete: "off" })));
  const error = h("p", { class: "error", role: "alert" }), ok = h("button", { class: "main" + (danger ? " danger" : "") }, label);
  box.append(h("form", { onsubmit: async (e) => {
    e.preventDefault();
    error.textContent = ""; ok.disabled = true;
    try { await done(...inputs.map((x, i) => (fields[i].check ? x.checked : x.value))); box.close(); } catch (e) { error.textContent = e.message; ok.disabled = false; }
  } },
  h("h2", {}, title), text && h("p", {}, text),
  fields.map((f, i) => (f.check ? h("label", { class: "check" }, inputs[i], f.label) : h("label", {}, f.label, inputs[i], f.hint && h("small", {}, f.hint)))), error,
  h("div", { class: "row end" }, h("button", { type: "button", onclick: () => box.close() }, "Cancel"), ok)));
  document.body.append(box);
  box.showModal();
}

// sure asks whether to go on.
export function sure(title, text, label) {
  return new Promise((done) => {
    ask(title, [], label, () => done(true), { text, danger: true });
    document.body.lastElementChild.addEventListener("close", () => done(false));
  });
}

// look shows a long value.
export function look(title, text) {
  const box = h("dialog", { class: "wide", "aria-label": title, onclose: () => box.remove() }, h("form", { method: "dialog" }, h("h2", {}, title), h("pre", { tabindex: "0" }, text),
    h("div", { class: "row end" }, h("button", { type: "button", onclick: () => copy(text) }, "Copy"), h("button", { class: "main" }, "Close"))));
  document.body.append(box);
  box.showModal();
}

export async function copy(text) {
  try { await navigator.clipboard.writeText(text); toast("Copied"); } catch { toast("The browser did not allow copying.", true); }
}

export function download(file, type, text) {
  const url = URL.createObjectURL(new Blob([text], { type }));
  h("a", { href: url, download: file }).click();
  setTimeout(() => URL.revokeObjectURL(url), 10000);
}

// drag calls move with how far the pointer has gone since it was pressed on el.
export function drag(el, start, move) {
  el.addEventListener("pointerdown", (e) => {
    if (e.button) return;
    e.preventDefault(); e.stopPropagation();
    el.setPointerCapture(e.pointerId);
    const from = start(), x = e.clientX, y = e.clientY;
    const go = (e) => move(from, e.clientX - x, e.clientY - y);
    el.addEventListener("pointermove", go);
    el.addEventListener("lostpointercapture", () => el.removeEventListener("pointermove", go), { once: true });
  });
}
