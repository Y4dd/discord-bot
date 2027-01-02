import { QueuePage, Session } from "./player.js";
import * as pages from "./pages.js";
import { api, avatar, fill, h, icon, iconButton, run } from "./util.js";

const app = document.getElementById("app");
const NAV = [
  ["overview", "Overview", "home"], ["queue", "Queue", "music"], ["playlists", "Playlists", "list"], ["leaderboard", "Leaderboard", "rank"],
  ["events", "Events", "calendar"], ["moderation", "Moderation", "shield", "can_moderate"], ["settings", "Settings", "settings", "can_manage"],
];
const LOGIN = {
  expired: "That sign-in took too long. Please try again.", cancelled: "Sign-in was cancelled.",
  denied: "Your Discord account isn't on Jester's list of allowed users.",
  failed: "Discord didn't accept the sign-in. If you run this bot, its log says why.",
};

function signIn() {
  const reason = LOGIN[new URLSearchParams(location.search).get("login")];
  history.replaceState(null, "", location.pathname + location.hash);
  fill(app, h("main", { class: "signin" }, h("img", { src: "icon.svg", alt: "" }), h("h1", null, "Jester"),
    reason && h("p", { class: "note bad", role: "alert" }, reason),
    h("p", { class: "muted" }, "Manage music, playlists and settings for the servers you share with Jester."),
    h("a", { class: "btn primary", href: "/auth/login" }, "Sign in with Discord")));
}

function logout(e) {
  run(e.currentTarget, async () => { await api("POST", "/auth/logout"); location.reload(); });
}

let me, guild, session, main, nav, current, shown = 0;

/** #/<server>/<page>/<args>?<query> */
function route() {
  const [path, query] = location.hash.slice(1).split("?");
  const [id, name, ...args] = path.split("/").filter(Boolean);
  return { id, name: name ?? "overview", args, query: new URLSearchParams(query) };
}

const hash = (name, query) => `#/${guild.id}/${name}${query ? `?${query}` : ""}`;

function openGuild(g) {
  guild = g;
  localStorage.setItem("guild", g.id);
  session?.close();
  session = new Session(g.id);
  nav = h("nav", { "aria-label": "Pages" }, NAV.filter(([, , , need]) => !need || g[need]).map(([name, label, ic]) =>
    h("a", { href: hash(name), "data-page": name }, icon(ic), label)));
  main = h("main", { tabindex: "-1" });
  fill(app, h("div", { class: "frame" },
    h("header", { class: "nav" },
      h("div", { class: "row server" }, avatar(g, "square"), me.guilds.length > 1
        ? h("select", { "aria-label": "Server", onchange: (e) => { location.hash = `#/${e.target.value}/${current?.name ?? "overview"}`; } }, me.guilds.map((x) => h("option", { value: x.id, selected: x.id === g.id }, x.name)))
        : h("b", { class: "clip" }, g.name)),
      nav,
      h("div", { class: "row me" }, avatar(me.user), h("span", { class: "grow clip who" }, me.user.name), iconButton("out", "Sign out", logout))),
    main, session.bar.el));
}

let ctx, lastHash = location.hash;

async function show() {
  if (ctx?.dirty?.() && location.hash !== lastHash && !confirm("Leave without saving your changes?")) {
    history.replaceState(null, "", lastHash);
    const picker = app.querySelector(".server select");
    if (picker) picker.value = guild.id;
    return;
  }
  lastHash = location.hash;
  const r = route();
  const g = me.guilds.find((x) => x.id === r.id) ?? me.guilds.find((x) => x.id === localStorage.getItem("guild")) ?? me.guilds[0];
  if (g !== guild) openGuild(g);
  const entry = NAV.find(([name, , , need]) => name === r.name && (!need || g[need])) ?? NAV[0];
  const name = entry[0], samePage = current?.name === name && current?.guild === g;
  current = { name, guild: g };
  document.title = `${entry[1]} · ${g.name}`;
  for (const a of nav.children) a.dataset.page === name ? a.setAttribute("aria-current", "page") : a.removeAttribute("aria-current");
  nav.querySelector("[aria-current]").scrollIntoView({ block: "nearest", inline: "center" });
  session.page = null;

  const turn = ++shown; // a slow page must not replace one opened after it
  if (name === "queue") {
    ctx = null;
    session.page = new QueuePage(session, g);
    fill(main, session.page.el);
    session.page.render(true);
    return;
  }
  const next = { guild: g, base: session.base, session, page: name, args: r.args, query: r.query, link: hash, reload: show,
    go: (page, arg, query) => { const to = hash(arg ? `${page}/${arg}` : page, query); if (to === location.hash) show(); else location.hash = to; } };
  let el;
  try {
    el = await pages[name](next);
  } catch (e) {
    if (e.status === 401) return location.reload();
    el = h("div", { class: "page" }, h("h1", null, entry[1]), h("p", { class: "note bad", role: "alert" }, e.message),
      h("div", null, h("button", { type: "button", class: "btn", onclick: show }, "Try again")));
  }
  if (turn !== shown) return;
  ctx = next;
  fill(main, el);
  if (!samePage) { main.scrollTop = 0; main.focus({ preventScroll: true }); }
}

try {
  me = await api("GET", "/api/me");
  if (me.guilds.length) {
    addEventListener("hashchange", show);
    addEventListener("beforeunload", (e) => { if (ctx?.dirty?.()) e.preventDefault(); });
    show();
  } else {
    fill(app, h("main", { class: "signin" }, h("h1", null, `Hi ${me.user.name}`), h("p", null, "You don't share a server with Jester yet. Once you do, reload this page."),
      h("button", { type: "button", class: "btn", onclick: logout }, "Sign out")));
  }
} catch (e) {
  if (e.status === 401) signIn();
  else fill(app, h("main", { class: "signin" }, h("h1", null, "The dashboard couldn't load"), h("p", null, e.message),
    h("button", { type: "button", class: "btn primary", onclick: () => location.reload() }, "Try again")));
}
