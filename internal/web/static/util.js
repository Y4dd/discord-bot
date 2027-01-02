// DOM, formatting and API helpers.

/** Creates an element. Strings become text nodes, so server data is never parsed as HTML. */
export function h(tag, props, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(props ?? {})) {
    if (v == null || v === false) continue;
    if (k === "class") el.className = v;
    else if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k in el && typeof v !== "string") el[k] = v;
    else el.setAttribute(k, v === true ? "" : v);
  }
  add(el, children);
  return el;
}

export function add(el, children) {
  for (const c of children.flat(Infinity)) if (c != null && c !== false) el.append(c);
  return el;
}

export const fill = (el, ...children) => { el.replaceChildren(); return add(el, children); };

const paths = {
  home: "M4 11l8-7 8 7v8a1 1 0 0 1-1 1h-4v-6H9v6H5a1 1 0 0 1-1-1z",
  music: "M9 18V6l10-2v12M9 18a2.5 2.5 0 1 1-5 0 2.5 2.5 0 0 1 5 0zM19 16a2.5 2.5 0 1 1-5 0 2.5 2.5 0 0 1 5 0z",
  list: "M4 6h16M4 12h9M4 18h9M17 12v8l4-4z",
  rank: "M5 20v-7M12 20V5M19 20v-11",
  calendar: "M5 6h14a1 1 0 0 1 1 1v12a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1zM4 11h16M8 3v4M16 3v4",
  shield: "M12 3l7 3v6c0 4.5-3 7.5-7 9-4-1.5-7-4.500-7-9V6z",
  settings: "M4 7h9M17 7h3M4 17h3M11 17h9M17 7a2 2 0 1 1-4 0 2 2 0 0 1 4 0zM11 17a2 2 0 1 1-4 0 2 2 0 0 1 4 0z",
  play: "M8 5v14l11-7z", pause: "M7 5h3v14H7zM14 5h3v14h-3z", skip: "M6 5v14l9-7zM18 5v14", stop: "M6 6h12v12H6z",
  shuffle: "M4 7h3c5 0 5 10 10 10h3M4 17h3c1.500 0 2.500-1 3.300-2.300M20 7h-3c-1.500 0-2.500 1-3.300 2.300M18 4l3 3-3 3M18 14l3 3-3 3",
  loop: "M17 3l3 3-3 3M4 11V9a3 3 0 0 1 3-3h13M7 21l-3-3 3-3M20 13v2a3 3 0 0 1-3 3H4",
  heart: "M12 20s-7.500-4.600-7.500-10A4.200 4.200 0 0 1 12 7.500 4.200 4.200 0 0 1 19.500 10c0 5.400-7.500 10-7.500 10z",
  volume: "M4 10v4h3l5 4V6l-5 4zM16 9a4 4 0 0 1 0 6M18.500 6.500a8 8 0 0 1 0 11",
  x: "M6 6l12 12M18 6L6 18", grip: "M9 6h.01M9 12h.01M9 18h.01M15 6h.01M15 12h.01M15 18h.01",
  edit: "M4 20h4L19 9l-4-4L4 16zM13 7l4 4", trash: "M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13", plus: "M12 5v14M5 12h14",
  out: "M14 4h5v16h-5M10 8l-4 4 4 4M6 12h9", undo: "M8 5L4 9l4 4M4 9h10a5 5 0 0 1 0 10h-3", back: "M14 6l-6 6 6 6",
};

export function icon(name) {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("class", "i");
  svg.setAttribute("aria-hidden", "true");
  const p = document.createElementNS(svg.namespaceURI, "path");
  p.setAttribute("d", paths[name]);
  svg.append(p);
  return svg;
}

export const iconButton = (name, label, onclick, cls = "") =>
  h("button", { type: "button", class: `icon ${cls}`, title: label, "aria-label": label, onclick }, icon(name));

/** An image that falls back to other content when it can't load. */
export function picture(cls, src, fallback) {
  const box = h("span", { class: cls, "aria-hidden": "true" }, fallback);
  if (src) {
    const img = h("img", { alt: "", referrerpolicy: "no-referrer" });
    img.addEventListener("load", () => box.replaceChildren(img), { once: true });
    img.src = src;
  }
  return box;
}
export const avatar = (p, cls = "") => picture(`avatar ${cls}`, p.avatar ?? p.icon, [...p.name][0]?.toUpperCase());

export function thumb(track) {
  let id;
  try {
    const u = new URL(track.url);
    if (/(^|\.)youtube\.com$/.test(u.hostname)) id = u.searchParams.get("v");
    if (u.hostname === "youtu.be") id = u.pathname.slice(1);
  } catch { /* no link */ }
  return picture("thumb", id && `https://i.ytimg.com/vi/${encodeURIComponent(id)}/default.jpg`, icon("music"));
}

export function trackTitle(t) {
  return /^https?:\/\//.test(t.url) ? h("a", { href: t.url, target: "_blank", rel: "noreferrer", title: t.title }, t.title) : t.title;
}

export function clock(s) {
  s = Math.max(0, Math.floor(s));
  const m = Math.floor(s / 60) % 60, hrs = Math.floor(s / 3600), sec = String(s % 60).padStart(2, "0");
  return hrs ? `${hrs}:${String(m).padStart(2, "0")}:${sec}` : `${m}:${sec}`;
}
export function span(s) {
  const units = [[86400, "day"], [3600, "hour"], [60, "minute"]];
  for (const [n, u] of units) if (s >= n) { const v = Math.floor(s / n); return `${v} ${u}${v === 1 ? "" : "s"}`; }
  return "under a minute";
}
export const count = (n, one, many = one + "s") => `${n.toLocaleString()} ${n === 1 ? one : many}`;
export const when = (d) => new Date(d).toLocaleString([], { weekday: "short", month: "short", day: "numeric", hour: "numeric", minute: "2-digit" });
export const day = (d) => new Date(d).toLocaleDateString([], { year: "numeric", month: "short", day: "numeric" });

// ---- API ----

export class ApiError extends Error {
  constructor(status, message) { super(message); this.status = status; }
}

export async function api(method, path, body) {
  let res;
  try {
    res = await fetch(path, { method, headers: body ? { "Content-Type": "application/json" } : {}, body: body && JSON.stringify(body) });
  } catch {
    throw new ApiError(0, "Can't reach the bot. Check that it's running.");
  }
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new ApiError(res.status, data.error ?? `The bot answered with an error (${res.status}).`);
  return data;
}

// ---- feedback ----

export function toast(text, bad = false) {
  const el = h("div", { class: bad ? "toast bad" : "toast" }, text);
  const box = document.getElementById("toasts");
  box.append(el);
  while (box.children.length > 3) box.firstChild.remove();
  setTimeout(() => el.remove(), bad ? 7000 : 3500);
}

/** Runs an action, disabling the button that started it and showing the outcome. Resolves to undefined on failure. */
export async function run(button, fn) {
  if (button) button.disabled = true;
  try {
    const out = await fn();
    if (out?.message) toast(out.message);
    return out ?? {};
  } catch (e) {
    if (e.status === 401) location.reload();
    toast(e.message, true);
  } finally {
    if (button) button.disabled = false;
  }
}

/**
 * Shows a dialog; resolves to the form's values, or null when dismissed. With save, it resolves to what that returns, and
 * stays open with the error if it fails, so nothing has to be typed again.
 */
export function ask({ title, text, fields = [], confirm, danger, save }) {
  return new Promise((resolve) => {
    const error = h("p", { class: "note bad", role: "alert", hidden: true });
    let out, saving = false;
    const submit = async (e) => {
      if (!save) return;
      e.preventDefault();
      if (saving) return;
      saving = true;
      error.hidden = true;
      try {
        out = await save(Object.fromEntries(new FormData(form)));
        if (out?.message) toast(out.message);
        dlg.close("ok");
      } catch (err) {
        if (err.status === 401) location.reload();
        error.textContent = err.message;
        error.hidden = false;
      }
      saving = false;
    };
    const form = h("form", { method: "dialog", onsubmit: submit },
      h("h2", null, title), text && h("p", null, text), fields, error,
      h("div", { class: "actions" },
        h("button", { type: "button", class: "btn", onclick: () => dlg.close() }, "Cancel"),
        h("button", { type: "submit", value: "ok", class: danger ? "btn primary danger" : "btn primary" }, confirm)));
    const dlg = h("dialog", null, form);
    dlg.addEventListener("close", () => {
      resolve(save ? out ?? null : dlg.returnValue === "ok" ? Object.fromEntries(new FormData(form)) : null);
      dlg.remove();
    });
    document.body.append(dlg);
    dlg.showModal();
  });
}

let nextId = 0;
export function field(label, control, hint) {
  control.id ||= `f${++nextId}`;
  return h("div", null, h("label", { for: control.id }, label), control, hint && h("p", { class: "small muted" }, hint));
}

/** Redraws the rows of a sortable list. Whoever moves a row with the keyboard stays on it. */
export function refill(list, rows) {
  const focused = list.contains(document.activeElement) && document.activeElement.closest(".track")?.dataset.id;
  fill(list, rows);
  if (focused) list.querySelector(`[data-id="${CSS.escape(focused)}"] .grip`)?.focus();
}

/** Makes the rows of a list reorderable by dragging their .grip, or with the arrow keys on it. */
export function sortable(list, onMove) {
  list.addEventListener("keydown", (e) => {
    const grip = e.target.closest(".grip");
    const step = { ArrowUp: -1, ArrowDown: 1 }[e.key];
    if (!grip || !step) return;
    e.preventDefault();
    const rows = [...list.children], row = grip.closest(".track"), from = rows.indexOf(row), to = from + step;
    if (to < 0 || to >= rows.length) return;
    step < 0 ? rows[to].before(row) : rows[to].after(row);
    grip.focus();
    onMove(row.dataset.id, to + 1);
  });
  list.addEventListener("pointerdown", (e) => {
    const grip = e.target.closest(".grip");
    if (!grip || e.button !== 0) return;
    e.preventDefault();
    const rows = [...list.children], row = grip.closest(".track"), from = rows.indexOf(row);
    const scroller = list.closest("main");
    const tops = rows.map((r) => r.offsetTop), height = row.offsetHeight;
    const startY = e.clientY + scroller.scrollTop;
    let to = from, pointerY = e.clientY, frame;
    grip.setPointerCapture(e.pointerId);
    row.classList.add("drag");
    list.classList.add("dragging");
    const update = () => {
      const box = scroller.getBoundingClientRect();
      if (pointerY < box.top + 50) scroller.scrollTop -= 9;
      if (pointerY > box.bottom - 50) scroller.scrollTop += 9;
      const dy = pointerY + scroller.scrollTop - startY, mid = tops[from] + dy + height / 2;
      to = Math.max(0, tops.findLastIndex((t) => mid >= t));
      row.style.transform = `translateY(${dy}px)`;
      rows.forEach((r, i) => {
        if (r !== row) r.style.transform = i > from && i <= to ? `translateY(${-height}px)` : i < from && i >= to ? `translateY(${height}px)` : "";
      });
      frame = requestAnimationFrame(update);
    };
    const move = (ev) => { pointerY = ev.clientY; };
    const end = (ev) => {
      cancelAnimationFrame(frame);
      grip.removeEventListener("pointermove", move);
      grip.removeEventListener("pointerup", end);
      grip.removeEventListener("pointercancel", end);
      row.classList.remove("drag");
      list.classList.remove("dragging");
      rows.forEach((r) => { r.style.transform = ""; });
      if (ev.type === "pointercancel" || to === from) return;
      to < from ? rows[to].before(row) : rows[to].after(row);
      onMove(row.dataset.id, to + 1);
    };
    grip.addEventListener("pointermove", move);
    grip.addEventListener("pointerup", end);
    grip.addEventListener("pointercancel", end);
    update();
  });
}
