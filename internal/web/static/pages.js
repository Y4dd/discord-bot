// The pages other than the queue. Each takes a context { guild, base, session, args, go } and returns its element.
import { addForm, trackRow } from "./player.js";
import { api, ask, avatar, count, day, field, fill, h, icon, iconButton, refill, run, sortable, span, when } from "./util.js";

const head = (title, sub, ...actions) =>
  h("div", { class: "head" }, h("div", null, h("h1", null, title), sub && h("p", { class: "muted" }, sub)), h("div", { class: "row wrap" }, actions));
const page = (...children) => h("div", { class: "page" }, children);
const panel = (title, action, ...body) => h("section", { class: "panel" }, h("div", { class: "head" }, h("h2", null, title), action), body);

function pager(ctx, p, size, total, params = "") {
  const pages = Math.max(1, Math.ceil(total / size));
  if (pages === 1) return null;
  const link = (n, text) => n >= 1 && n <= pages ? h("a", { class: "btn", href: ctx.link(ctx.page, `page=${n}${params}`) }, text) : h("span");
  return h("div", { class: "pager" }, link(p - 1, "Previous"), h("span", { class: "muted num" }, `Page ${p} of ${pages}`), link(p + 1, "Next"));
}

// ---- overview ----

const dateBox = (d) => { d = new Date(d); return h("div", { class: "date" }, h("b", { class: "num" }, d.getDate()), d.toLocaleDateString([], { month: "short" })); };

export async function overview(ctx) {
  const o = await api("GET", `${ctx.base}/overview`), g = ctx.guild;
  const fact = (label, value) => h("div", null, h("dt", null, label), h("dd", { class: "num" }, value));
  return page(
    head(g.name),
    h("dl", { class: "facts" },
      fact(g.members === 1 ? "member" : "members", g.members.toLocaleString()), fact("in voice", o.in_voice),
      fact("online", span(o.uptime)), o.latency >= 0 && fact("to Discord", `${o.latency} ms`)),
    h("div", { class: "cols" },
      panel("Coming up", h("a", { href: ctx.link("events") }, "All events"),
        o.events.length ? h("ul", { class: "list" }, o.events.map((e) => h("li", null, dateBox(e.start),
          h("div", { class: "grow" }, h("b", { class: "clip", title: e.name }, e.name), h("div", { class: "small muted" }, `${when(e.start)}, ${e.where}`)))))
          : h("p", { class: "muted" }, "No events planned. Create one in Discord with /event create.")),
      panel("Most active", h("a", { href: ctx.link("leaderboard") }, "Leaderboard"),
        o.top.length ? h("ol", { class: "list" }, o.top.map((r) => h("li", null, h("span", { class: "num muted" }, r.rank), avatar(r.user),
          h("span", { class: "grow clip" }, r.user.name), h("span", { class: "muted num" }, `Level ${r.level}`))))
          : h("p", { class: "muted" }, "Nobody has earned XP yet.")),
      o.cases && panel("Recent moderation", h("a", { href: ctx.link("moderation") }, "All cases"),
        o.cases.length ? h("ul", { class: "list" }, o.cases.map((c) => h("li", null, avatar(c.target),
          h("div", { class: "grow" }, h("div", { class: "clip" }, c.target.name), h("div", { class: "small muted clip", title: c.reason }, c.reason || "No reason given")), tag(c))))
          : h("p", { class: "muted" }, "No cases yet."))));
}

// ---- playlists ----

export async function playlists(ctx) {
  if (ctx.args[0]) return playlist(ctx, ctx.args[0]);
  const { playlists: all, can_edit_server: canServer } = await api("GET", `${ctx.base}/playlists`);
  const create = async (e) => {
    const button = e.currentTarget;
    const v = await ask({ title: "New playlist", confirm: "Create", fields: [
      field("Name", h("input", { name: "name", maxlength: "50", required: true, autofocus: true })),
      canServer && field("Who it's for", h("select", { name: "scope" }, h("option", { value: "user" }, "Just me, in every server"), h("option", { value: "guild" }, `Everyone in ${ctx.guild.name}`))),
    ] });
    if (!v) return;
    const p = await run(button, () => api("POST", `${ctx.base}/playlists`, v));
    if (p) ctx.go("playlists", p.id);
  };
  const group = (title, scope, none) => {
    const list = all.filter((p) => p.scope === scope);
    return h("section", { class: "stack" }, h("h2", null, title), list.length
      ? h("div", { class: "tiles" }, list.map((p) => h("div", { class: "tile" },
        h("a", { href: ctx.link(`playlists/${p.id}`) }, h("b", { class: "clip", title: p.name }, p.name), h("span", { class: "small muted" }, count(p.tracks, "track"))),
        p.tracks > 0 && iconButton("play", `Play ${p.name}`, (e) => play(ctx, e.currentTarget, p.id)))))
      : h("p", { class: "muted" }, none));
  };
  return page(
    head("Playlists", null, h("button", { type: "button", class: "btn primary", onclick: create }, icon("plus"), "New playlist")),
    group("Yours", "user", "You have no playlists yet. Create one, or press the heart while a song plays."),
    group(ctx.guild.name, "guild", canServer ? "This server has no playlists yet." : "This server has no playlists yet. DJs and admins can create them."));
}

async function play(ctx, button, id, next = false) {
  await run(button, () => api("POST", `${ctx.base}/playlists/${id}/play`, { next }));
  ctx.session.poll();
}

async function playlist(ctx, id) {
  const path = `${ctx.base}/playlists/${id}`;
  const list = h("ol", { class: "tracks" }), sub = h("p", { class: "muted" }), title = h("h1"), empty = h("p", { class: "empty" }, "This playlist is empty. Add a song above.");
  let p;
  const load = async () => {
    const d = await api("GET", path);
    p = d.playlist;
    title.textContent = p.name;
    sub.textContent = `${p.scope === "guild" ? `Shared with ${ctx.guild.name}` : "Only you can see this"}, ${count(d.tracks.length, "track")}, ${span(d.tracks.reduce((n, t) => n + t.duration, 0))}`;
    empty.hidden = d.tracks.length > 0;
    refill(list, d.tracks.map((t, i) => trackRow(t, i, { people: d.people, grip: p.editable, buttons: p.editable
      ? [iconButton("x", `Remove ${t.title}`, async (e) => { await run(e.currentTarget, () => api("DELETE", `${path}/tracks/${t.id}`)); await refresh(); })] : [] })));
  };
  const refresh = () => run(null, load);
  await load();
  sortable(list, async (track, to) => { await run(null, () => api("PATCH", `${path}/tracks/${track}`, { to })); await refresh(); });

  const rename = async (e) => {
    const button = e.currentTarget;
    const v = await ask({ title: "Rename playlist", confirm: "Rename", fields: [field("Name", h("input", { name: "name", maxlength: "50", required: true, value: p.name }))] });
    if (v && await run(button, () => api("PATCH", path, v))) await refresh();
  };
  const remove = async (e) => {
    const button = e.currentTarget;
    if (await ask({ title: `Delete ${p.name}?`, text: "This can't be undone.", confirm: "Delete playlist", danger: true })
      && await run(button, () => api("DELETE", path))) ctx.go("playlists");
  };
  return page(
    h("div", { class: "stack" },
      h("a", { href: ctx.link("playlists"), class: "row" }, icon("back"), "Playlists"),
      h("div", { class: "head" }, h("div", null, title, sub), h("div", { class: "row wrap" },
        h("button", { type: "button", class: "btn primary", onclick: (e) => play(ctx, e.currentTarget, id) }, icon("play"), "Add to queue"),
        h("button", { type: "button", class: "btn", onclick: (e) => play(ctx, e.currentTarget, id, true) }, "Play next"),
        p.editable && [iconButton("edit", "Rename playlist", rename), iconButton("trash", "Delete playlist", remove)]))),
    p.editable && addForm("Add to the playlist", async (b, v) => {
      const out = await run(b, () => api("POST", `${path}/tracks`, { from: "query", ...v }));
      if (out) await refresh();
      return out;
    }),
    h("section", { class: "panel flush", "aria-label": "Tracks" }, list, empty));
}

// ---- leaderboard ----

export async function leaderboard(ctx) {
  const p = Number(ctx.query.get("page")) || 1, d = await api("GET", `${ctx.base}/leaderboard?page=${p}`);
  return page(head("Leaderboard", d.total ? `${count(d.total, "member")} with XP` : null),
    !d.enabled && h("p", { class: "note" }, "Leveling is turned off, so nobody is earning XP right now.", ctx.guild.can_manage && [" ", h("a", { href: ctx.link("settings") }, "Turn it on in settings.")]),
    h("section", { class: "panel flush" }, d.entries.length ? h("div", { class: "scroll" }, h("table", null,
      h("thead", null, h("tr", null, ["Rank", "Member", "Level", "Next level", "XP", "Messages"].map((t, i) => h("th", { class: i > 3 ? "r" : "" }, t)))),
      h("tbody", null, d.entries.map((e) => h("tr", null,
        h("td", { class: "num" }, e.rank), h("td", null, h("div", { class: "row" }, avatar(e.user), h("span", { class: "clip" }, e.user.name))),
        h("td", { class: "num" }, e.level),
        h("td", null, h("progress", { max: e.needed, value: e.into, title: `${e.into} of ${e.needed} XP` }, `${e.into} of ${e.needed}`)),
        h("td", { class: "num r" }, e.xp.toLocaleString()), h("td", { class: "num r" }, e.messages.toLocaleString())))))) : h("p", { class: "empty" }, "Nobody is on this page yet."),
    pager(ctx, p, d.page_size, d.total)));
}

// ---- events ----

export async function events(ctx) {
  const d = await api("GET", `${ctx.base}/events`);
  return page(head("Events", "Create and edit events in Discord with /event, and giveaways with /giveaway."),
    panel("Upcoming", null, d.events.length ? h("ul", { class: "list" }, d.events.map((e) => h("li", null, dateBox(e.start),
      h("div", { class: "grow" }, h("b", null, e.name), h("div", { class: "muted" }, `${when(e.start)}, ${e.where}`), e.description && h("p", null, e.description),
        h("div", { class: "small muted" }, [`${e.going} going`, e.maybe && `${e.maybe} maybe`, e.repeats && `repeats ${e.repeats.toLowerCase()}`].filter(Boolean).join(", "))),
      e.url && h("a", { class: "btn", href: e.url, target: "_blank", rel: "noreferrer" }, "Open in Discord"))))
      : h("p", { class: "muted" }, "No events planned.")),
    panel("Giveaways", null, d.giveaways.length ? h("ul", { class: "list" }, d.giveaways.map((g) => h("li", null, dateBox(g.ends_at),
      h("div", { class: "grow" }, h("b", null, g.prize), h("div", { class: "muted" }, `Ends ${when(g.ends_at)} in #${g.channel}`),
        h("div", { class: "small muted" }, `${count(g.entries, "entry", "entries")}, ${count(g.winners, "winner")}`)),
      h("a", { class: "btn", href: g.url, target: "_blank", rel: "noreferrer" }, "Open in Discord"))))
      : h("p", { class: "muted" }, "No giveaways running.")));
}

// ---- moderation ----

const actions = { warn: "Warning", kick: "Kick", ban: "Ban", tempban: "Temporary ban", unban: "Unban", timeout: "Timeout", untimeout: "Timeout removed", purge: "Purge", lock: "Lock", unlock: "Unlock" };
const tag = (c) => h("span", { class: `tag ${c.active ? c.action : ""}` }, actions[c.action] ?? c.action, !c.active && " (no longer counts)");

export async function moderation(ctx) {
  const p = Number(ctx.query.get("page")) || 1, action = ctx.query.get("action") ?? "", user = ctx.query.get("user") ?? "";
  const params = new URLSearchParams({ action, user });
  const d = await api("GET", `${ctx.base}/cases?page=${p}&${params}`);
  const filter = (a, u) => ctx.go("moderation", null, new URLSearchParams([["action", a], ["user", u]].filter(([, v]) => v)));
  const edit = (c) => async (e) => {
    const button = e.currentTarget;
    const v = await ask({ title: `Case #${c.no}`, confirm: "Save reason", fields: [field("Reason", h("textarea", { name: "reason", maxlength: "400", required: true }, c.reason))] });
    if (v && await run(button, () => api("PATCH", `${ctx.base}/cases/${c.no}`, v))) ctx.reload();
  };
  const revoke = (c) => async (e) => {
    const button = e.currentTarget;
    if (await ask({ title: `Revoke warning #${c.no}?`, text: `It will no longer count towards ${c.target.name}'s warnings.`, confirm: "Revoke warning" })
      && await run(button, () => api("POST", `${ctx.base}/cases/${c.no}/revoke`))) ctx.reload();
  };
  const onlyUser = user && d.cases[0]?.target.name;
  return page(head("Moderation", d.total ? count(d.total, "case") : null),
    h("div", { class: "filters" },
      h("select", { "aria-label": "Type of case", onchange: (e) => filter(e.target.value, user) },
        h("option", { value: "" }, "All types"), Object.entries(actions).map(([k, v]) => h("option", { value: k, selected: k === action }, v))),
      user && h("button", { type: "button", class: "btn", onclick: () => filter(action, "") }, icon("x"), `Only ${onlyUser || user}`)),
    h("section", { class: "panel flush" }, d.cases.length ? h("div", { class: "scroll" }, h("table", null,
      h("thead", null, h("tr", null, ["Case", "Member", "Type", "Reason", "By", "Date", ""].map((t) => h("th", null, t || h("span", { class: "sr" }, "Actions"))))),
      h("tbody", null, d.cases.map((c) => h("tr", null,
        h("td", { class: "num" }, `#${c.no}`),
        h("td", null, h("a", { class: "row", href: ctx.link("moderation", `user=${c.target.id}`), title: `Show only ${c.target.name}` }, avatar(c.target), h("span", { class: "clip" }, c.target.name))),
        h("td", null, tag(c), c.duration > 0 && h("div", { class: "small muted" }, span(c.duration))),
        h("td", { class: "reason" }, c.reason || h("span", { class: "muted" }, "No reason given")),
        h("td", { class: "clip" }, c.moderator.name), h("td", { class: "clip num", title: when(c.created_at) }, day(c.created_at)),
        h("td", null, h("div", { class: "row" }, iconButton("edit", `Edit the reason of case ${c.no}`, edit(c)),
          c.action === "warn" && c.active && iconButton("undo", `Revoke warning ${c.no}`, revoke(c))))))))) : h("p", { class: "empty" }, action || user ? "No cases match." : "No cases yet."),
    pager(ctx, p, d.page_size, d.total, `&${params}`)));
}

// ---- settings ----

export async function settings(ctx) {
  const d = await api("GET", `${ctx.base}/settings`);
  let saved = d.settings, changes = {};
  const body = h("div", { class: "stack" });
  const bar = h("div", { class: "savebar", hidden: true }, h("span", null, "You have unsaved changes."), h("div", { class: "row" },
    h("button", { type: "button", class: "btn", onclick: () => { changes = {}; draw(); } }, "Discard"),
    h("button", { type: "button", class: "btn primary", onclick: async (e) => {
      body.inert = true; // what's changed while saving would be lost
      const out = await run(e.currentTarget, async () => ({ ...await api("PATCH", `${ctx.base}/settings`, changes), message: "Settings saved" }));
      body.inert = false;
      if (out) { saved = out.settings; changes = {}; draw(); }
    } }, "Save changes")));
  ctx.dirty = () => Object.keys(changes).length > 0;

  const get = (k, zero) => (k in changes ? changes[k] : saved[k]) ?? zero;
  const set = (k, v, zero) => {
    if (JSON.stringify(v) === JSON.stringify(saved[k] ?? zero)) delete changes[k]; else changes[k] = v;
    bar.hidden = !ctx.dirty();
  };

  const row = (label, hint, control) => {
    const single = control.matches("input, select, textarea");
    const text = single ? h("label", null, label) : h("div", { class: "label" }, label);
    if (single) { control.id = `s-${label.toLowerCase().replaceAll(" ", "-")}`; text.setAttribute("for", control.id); } else { control.setAttribute("role", "group"); control.setAttribute("aria-label", label); }
    return h("div", { class: "setting" }, h("div", null, text, hint && h("p", { class: "small muted" }, hint)), control);
  };
  const choose = (k, options, none) => h("select", { onchange: (e) => set(k, e.target.value, "0") },
    h("option", { value: "0" }, none), options(get(k, "0")).map(([v, t]) => h("option", { value: v, selected: v === get(k, "0") }, t)));
  const withMissing = (list, cur, what) => cur === "0" || list.some(([v]) => v === cur) ? list : [...list, [cur, `Deleted ${what}`]];
  const channel = (k, none = "Off") => choose(k, (cur) => withMissing(d.channels.map((c) => [c.id, `#${c.name}`]), cur, "channel"), none);
  const role = (k, none, given) => choose(k, (cur) => withMissing(d.roles.filter((r) => !given || r.assignable || r.id === cur).map((r) => [r.id, r.name]), cur, "role"), none);
  const number = (k, max, placeholder) => h("input", { type: "number", min: "0", max: String(max), value: String(get(k, 0) || ""), placeholder: String(placeholder), oninput: (e) => set(k, Math.trunc(Number(e.target.value)) || 0, 0) });
  const textarea = (k, placeholder) => h("textarea", { maxlength: "1500", placeholder, oninput: (e) => set(k, e.target.value, "") }, get(k, ""));
  const toggle = (k, text) => h("label", { class: "check" }, h("input", { type: "checkbox", checked: get(k, false), onchange: (e) => set(k, e.target.checked, false) }), text);
  const wrapped = (control) => h("div", null, control);
  const roleName = (id) => d.roles.find((r) => r.id === id)?.name ?? "Deleted role";
  const assignable = d.roles.filter((r) => r.assignable);

  const autoRoles = () => {
    const box = h("div", { class: "stack" });
    const render = () => {
      const cur = get("auto_roles", []);
      fill(box,
        h("div", { class: "chips" }, cur.map((id) => h("span", { class: "chip" }, roleName(id),
          iconButton("x", `Remove ${roleName(id)}`, () => { set("auto_roles", cur.filter((x) => x !== id), []); render(); })))),
        h("select", { "aria-label": "Add a role", onchange: (e) => { set("auto_roles", [...cur, e.target.value], []); render(); } },
          h("option", { value: "" }, "Add a role"), assignable.filter((r) => !cur.includes(r.id)).map((r) => h("option", { value: r.id }, r.name))));
    };
    render();
    return box;
  };
  const rewards = () => {
    const box = h("div", { class: "stack" });
    const render = () => {
      const cur = get("level_rewards", {});
      const level = h("input", { type: "number", min: "1", max: "500", placeholder: "Level", "aria-label": "Level" });
      const pick = h("select", { "aria-label": "Role" }, assignable.map((r) => h("option", { value: r.id }, r.name)));
      fill(box,
        h("div", { class: "chips" }, Object.keys(cur).map((l) => h("span", { class: "chip" }, `Level ${l}: ${roleName(cur[l])}`,
          iconButton("x", `Remove the reward for level ${l}`, () => { const { [l]: _, ...rest } = cur; set("level_rewards", rest, {}); render(); })))),
        assignable.length > 0 && h("div", { class: "row" }, level, pick, h("button", { type: "button", class: "btn", onclick: () => {
          const l = Number(level.value);
          if (!Number.isInteger(l) || l < 1 || l > 500) { level.focus(); return; }
          set("level_rewards", { ...cur, [l]: pick.value }, {});
          render();
        } }, "Add")));
    };
    render();
    return box;
  };

  const draw = () => {
    bar.hidden = true;
    fill(body,
      panel("General", null,
        row("Timezone", "Used for events, reminders and birthdays unless someone sets their own.",
          h("select", { onchange: (e) => set("timezone", e.target.value, "UTC") }, [...new Set([get("timezone", "UTC"), ...d.timezones])].sort().map((t) => h("option", { value: t, selected: t === get("timezone", "UTC") }, t.replaceAll("_", " ")))))),
      panel("Music", null,
        row("Who can use music", "Without a DJ role, everyone can. Admins always can.", wrapped(toggle("music_open", "Everyone, even with a DJ role"))),
        row("DJ role", "Limits music to this role, which can also edit server playlists.", role("dj_role", "None (everyone can use music)"))),
      panel("Welcome", null,
        row("Welcome channel", "Where welcome and goodbye messages go.", channel("welcome_channel")),
        row("Welcome message", "You can use {user}, {username}, {server} and {count}.", textarea("welcome_message", d.defaults.welcome_message)),
        row("Goodbye message", null, textarea("goodbye_message", d.defaults.goodbye_message)),
        row("Roles for new members", "Given when someone joins, or once they accept the rules if the server asks for that.", autoRoles()),
        row("Verified role", "Given by the button from /verify-panel.", role("verify_role", "Off", true))),
      panel("Moderation", null,
        row("Mod log channel", null, channel("mod_log_channel")),
        row("Join and leave log", "A message for everyone who joins or leaves.", channel("member_log_channel")),
        row("Automod", "Removes these messages and gives a warning, which counts towards the limits below for 30 days. Members who can manage messages are left alone.",
          h("div", { class: "stack" }, toggle("automod_spam", "Spam: floods, repeated messages and mass mentions"), toggle("automod_invites", "Invites to other servers"))),
        row("Timeout at", "Number of active warnings. Empty means never.", number("warn_timeout_at", 1000, "Never")),
        row("Timeout length", "In minutes.", number("warn_timeout_minutes", 40320, d.defaults.warn_timeout_minutes)),
        row("Ban at", "Number of active warnings. Empty means never.", number("warn_ban_at", 1000, "Never"))),
      panel("Levels", null,
        row("XP and levels", "Members earn XP by chatting.", wrapped(toggle("leveling_enabled", "On"))),
        row("Level-up channel", null, channel("level_up_channel", "Where they leveled up")),
        row("Reward roles", "Given when a member reaches the level.", rewards())),
      panel("Starboard", null,
        row("Starboard channel", "Popular messages are reposted here.", channel("starboard_channel")),
        row("Starboard emoji", null, h("input", { value: get("starboard_emoji", ""), placeholder: d.defaults.starboard_emoji, oninput: (e) => set("starboard_emoji", e.target.value, "") })),
        row("Reactions needed", null, number("starboard_threshold", 100, d.defaults.starboard_threshold))),
      panel("Tickets", null,
        row("Support role", "Added to every ticket.", role("ticket_support_role", "None")),
        row("Transcript channel", null, channel("ticket_log_channel"))),
      panel("Birthdays", null,
        row("Birthday channel", "Announcements go out at 09:00 server time.", channel("birthday_channel")),
        row("Birthday role", "Given for the day.", role("birthday_role", "None", true))));
  };
  draw();
  return page(head("Settings", `For ${ctx.guild.name}`), body, bar);
}
