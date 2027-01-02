// The live music session: polling, the player bar and the queue page.
import { api, ask, clock, count, fill, h, icon, iconButton, refill, run, sortable, span, thumb, toast, trackTitle } from "./util.js";

const POLL = 2000;

export class Session {
  constructor(guild) {
    this.base = `/api/guilds/${guild}`;
    this.state = null;
    this.queue = [];
    this.people = {};
    this.bar = new Bar(this);
    this.page = null;
    this.edits = 0; // bumped by every change, to ignore answers to polls sent before it
    this.failing = false;
    this.wake = () => { if (!document.hidden) this.poll(); };
    document.addEventListener("visibilitychange", this.wake);
    this.ticker = setInterval(() => this.bar.tick(), 500);
    this.poll();
  }

  close() {
    this.closed = true;
    clearTimeout(this.timer);
    clearInterval(this.ticker);
    document.removeEventListener("visibilitychange", this.wake);
  }

  async poll() {
    clearTimeout(this.timer);
    const edits = this.edits, turn = this.turn = (this.turn ?? 0) + 1; // a newer poll takes over from this one
    try {
      const s = await api("GET", `${this.base}/music?rev=${this.state?.queue_rev ?? ""}`);
      if (this.closed || turn !== this.turn) return;
      // Never redraw rows under the pointer.
      if (edits === this.edits && !document.querySelector(".dragging")) this.apply(s);
      this.failing = false;
    } catch (e) {
      if (this.closed || turn !== this.turn) return;
      if (e.status === 401) return location.reload();
      if (!this.failing) toast(e.message, true);
      this.failing = true;
    }
    if (!document.hidden) this.timer = setTimeout(() => this.poll(), POLL);
  }

  apply(s) {
    this.received = performance.now();
    const changed = !this.state || s.queue_rev !== this.state.queue_rev || s.active !== this.state.active;
    if (s.queue || changed) this.queue = s.queue ?? [];
    Object.assign(this.people, s.people);
    this.state = s;
    this.bar.render();
    this.page?.render(changed);
  }

  /** Seconds into the current track, estimated between polls. */
  get position() {
    const s = this.state;
    if (!s?.current) return 0;
    const pos = s.position + (s.paused || s.loading ? 0 : (performance.now() - this.received) / 1000);
    return s.current.duration ? Math.min(pos, s.current.duration) : pos;
  }

  async act(button, action, body) {
    this.edits++;
    const out = await run(button, () => api("POST", `${this.base}/music/${action}`, body));
    this.edits++;
    // On failure our rows may be out of step with the queue: download it again.
    if (!out && this.state) this.state.queue_rev = "";
    await this.poll();
    return out;
  }
}

/** The volume slider. Polls must leave it alone while it is held: not every browser focuses a slider that is touched. */
function volumeSlider(session, show) {
  const el = h("input", { type: "range", min: "0", max: "200", step: "5", "aria-label": "Volume",
    oninput: () => { el.held = true; show?.(el.value); },
    onchange: async () => { el.held = "sent"; await session.act(null, "volume", { volume: Number(el.value) }); el.held = false; } });
  release(el, () => { if (el.held === true) el.held = false; });
  return el;
}

/** Dragging a slider away and back to where it was sends no change event. */
function release(slider, fn) {
  for (const end of ["pointerup", "pointercancel"]) slider.addEventListener(end, () => setTimeout(fn, 100));
}

class Bar {
  constructor(session) {
    this.s = session;
    const act = (name, body) => (e) => session.act(e.currentTarget, name, body?.());
    this.now = h("div", { class: "now" });
    this.toggle = h("button", { type: "button", class: "icon play", onclick: (e) => session.act(e.currentTarget, session.state?.paused ? "resume" : "pause") });
    this.shuffle = iconButton("shuffle", "Shuffle the queue", act("shuffle"), "shuffle");
    this.skip = iconButton("skip", "Skip", act("skip"));
    this.stop = iconButton("stop", "Stop and leave the channel", act("stop"));
    this.loop = iconButton("loop", "Loop", act("loop", () => ({ mode: { off: "queue", queue: "track", track: "off" }[session.state.loop] })), "loop");
    this.like = iconButton("heart", "Add to Liked songs", act("like"));
    this.elapsed = h("span", { class: "num" });
    this.total = h("span", { class: "num" });
    this.seek = h("input", { type: "range", min: "0", step: "1", "aria-label": "Position in the track",
      oninput: () => { this.seeking = true; this.elapsed.textContent = clock(this.seek.value); },
      onchange: async () => { this.seeking = "sent"; await session.act(null, "seek", { position: Number(this.seek.value) }); this.seeking = false; } });
    release(this.seek, () => { if (this.seeking === true) this.seeking = false; });
    this.volume = volumeSlider(session, (v) => { this.level.textContent = `${v}%`; });
    this.level = h("output", { class: "num" });
    this.el = h("footer", { class: "bar", hidden: true, "aria-label": "Player" }, this.now,
      h("div", { class: "transport" },
        h("div", { class: "buttons" }, this.shuffle, this.stop, this.toggle, this.skip, this.loop),
        h("div", { class: "seek" }, this.elapsed, this.seek, this.total)),
      h("div", { class: "extra" }, this.like, icon("volume"), this.volume, this.level));
  }

  render() {
    const { state: s, people } = this.s;
    this.el.hidden = !s.current;
    if (!s.current) return;
    const t = s.current, who = people[t.requester]?.name;
    const key = `${t.id}|${s.channel}|${who}`;
    if (key !== this.key) {
      this.key = key;
      fill(this.now, thumb(t), h("div", { class: "grow" },
        h("div", { class: "clip name" }, trackTitle(t)),
        h("div", { class: "clip small muted" }, [s.channel, who && `added by ${who}`].filter(Boolean).join(", "))));
    }
    const label = s.paused ? "Play" : "Pause";
    if (this.toggle.getAttribute("aria-label") !== label) {
      this.toggle.setAttribute("aria-label", label);
      fill(this.toggle, icon(s.paused ? "play" : "pause"));
    }
    const loop = { off: "Loop is off", queue: "Looping the queue", track: "Looping this track" }[s.loop];
    this.loop.setAttribute("aria-label", loop);
    this.loop.classList.toggle("on", s.loop !== "off");
    for (const c of [this.toggle, this.shuffle, this.skip, this.stop, this.loop, this.volume]) {
      c.disabled = !!s.blocked;
      c.title = s.blocked || c.getAttribute("aria-label");
    }
    this.seek.disabled = !!s.blocked || !t.duration;
    if (!this.volume.held) { this.volume.value = s.volume; this.level.textContent = `${s.volume}%`; }
    this.tick();
  }

  tick() {
    const t = this.s.state?.current;
    if (!t || this.seeking) return;
    const pos = this.s.position;
    this.seek.max = Math.ceil(t.duration) || 1;
    this.seek.value = t.duration ? pos : 0;
    this.seek.setAttribute("aria-valuetext", clock(pos));
    this.elapsed.textContent = this.s.state.loading ? "…" : clock(pos);
    this.total.textContent = t.duration ? clock(t.duration) : "live";
  }
}

export function trackRow(t, i, { people, extra, grip = true, buttons = [] }) {
  return h("li", { class: grip ? "track" : "track fixed", "data-id": String(t.id) },
    grip
      ? h("button", { type: "button", class: "grip", "aria-label": `Move ${t.title}, position ${i + 1}. Use the up and down arrow keys.` }, h("span", null, i + 1), icon("grip"))
      : h("span", { class: "pos num" }, i + 1),
    thumb(t),
    h("div", null, h("div", { class: "name clip" }, trackTitle(t)),
      h("div", { class: "small muted clip" }, people[t.requester] ? `Added by ${people[t.requester].name}` : "")),
    h("div", { class: "when small num" }, h("div", null, t.duration ? clock(t.duration) : "live"), extra && h("div", { class: "muted" }, extra)),
    h("div", { class: "acts" }, buttons));
}

/** The form for adding a link or search result, used by the queue and by playlists. */
export function addForm(label, submit, withNext) {
  const query = h("input", { type: "text", name: "query", required: true, maxlength: "500", autocomplete: "off", placeholder: "Song name, or a YouTube, SoundCloud or Spotify link", "aria-label": label });
  const full = h("input", { type: "checkbox" });
  const button = h("button", { class: "btn primary" }, icon("plus"), "Add");
  const next = withNext && h("button", { class: "btn", value: "next" }, "Play next");
  return h("form", { class: "add", onsubmit: async (e) => {
    e.preventDefault();
    const used = e.submitter ?? button, label = [...used.childNodes];
    fill(used, "Looking it up…");
    const out = await submit(used, { query: query.value.trim(), full_playlist: full.checked, next: !!next && used === next });
    fill(used, label);
    if (out) { query.value = ""; full.checked = false; query.focus(); }
  } },
  h("fieldset", null,
    h("div", { class: "row" }, query, button, next),
    h("label", { class: "check small" }, full, "If a video link is part of a playlist or mix, add all of it")));
}

export class QueuePage {
  constructor(session, guild) {
    this.s = session;
    const save = async (e) => {
      const button = e.currentTarget;
      const lists = await run(button, () => api("GET", `${session.base}/playlists`));
      if (!lists) return;
      const editable = lists.playlists.filter((p) => p.editable);
      const pick = h("select", { name: "id" }, h("option", { value: "" }, "New playlist"), editable.map((p) => h("option", { value: String(p.id) }, p.name)));
      const name = h("input", { name: "name", maxlength: "50", required: true, value: "Saved queue", "aria-label": "Name of the new playlist" });
      pick.addEventListener("change", () => { name.hidden = name.disabled = !!pick.value; });
      const v = await ask({ title: "Save the queue", text: "Saves the current track and everything queued after it.", confirm: "Save",
        fields: [h("label", null, "Playlist", pick), name] });
      if (!v) return;
      await run(button, async () => {
        const id = v.id || (await api("POST", `${session.base}/playlists`, { name: v.name, scope: "user" })).id;
        return api("POST", `${session.base}/playlists/${id}/tracks`, { from: "queue" });
      });
    };
    this.summary = h("p", { class: "muted" });
    this.blocked = h("p", { class: "note", hidden: true });
    this.list = h("ol", { class: "tracks" });
    this.empty = h("div", { class: "empty" });
    this.dedupe = h("button", { type: "button", class: "btn", onclick: (e) => session.act(e.currentTarget, "dedupe") }, "Remove duplicates");
    this.clear = h("button", { type: "button", class: "btn danger", onclick: async (e) => {
      const button = e.currentTarget;
      if (await ask({ title: "Clear the queue?", text: `This removes ${count(session.queue.length, "track")}. The current track keeps playing.`, confirm: "Clear queue", danger: true })) session.act(button, "clear");
    } }, "Clear");
    this.save = h("button", { type: "button", class: "btn", onclick: save }, "Save as playlist");
    // On phones the player bar has no room for these.
    this.shuffle = iconButton("shuffle", "Shuffle the queue", (e) => session.act(e.currentTarget, "shuffle"));
    this.loop = h("select", { "aria-label": "Loop", onchange: () => session.act(this.loop, "loop", { mode: this.loop.value }) },
      h("option", { value: "off" }, "No loop"), h("option", { value: "queue" }, "Loop queue"), h("option", { value: "track" }, "Loop track"));
    this.volume = volumeSlider(session);
    this.compact = h("div", { class: "row compact" }, this.shuffle, this.loop, icon("volume"), this.volume);
    this.add = addForm("Add to the queue", (b, v) => session.act(b, "play", v), true);
    sortable(this.list, (id, to) => session.act(null, "move", { id: Number(id), to }));
    this.el = h("div", { class: "page" },
      h("div", { class: "head" }, h("div", null, h("h1", null, "Queue"), this.summary)),
      this.blocked, this.add,
      this.panel = h("section", { class: "panel flush", "aria-label": "Queued tracks" },
        this.tools = h("div", { class: "head" }, this.total = h("span", { class: "muted" }), h("div", { class: "row wrap" }, this.save, this.dedupe, this.clear)),
        this.compact, this.list, this.empty));
    this.guild = guild;
  }

  /** Skipping ahead drops the tracks in between, unless the queue loops. */
  async jump(button, t) {
    const { state: s, queue } = this.s, before = queue.findIndex((x) => x.id === t.id);
    if (before > 0 && s.loop !== "queue" && !await ask({ title: `Skip to ${t.title}?`, text: `This removes the ${before === 1 ? "track" : `${before} tracks`} before it from the queue.`, confirm: "Skip to it" })) return;
    this.s.act(button, "jump", { id: t.id });
  }

  render(changed) {
    const { state: s, queue, people } = this.s;
    if (!s) return;
    this.summary.textContent = !s.active ? "Nothing is playing." : s.current ? `Playing in ${s.channel}` : `Connected to ${s.channel}, nothing is playing`;
    this.blocked.hidden = !s.blocked;
    this.blocked.textContent = s.blocked;
    this.add.firstChild.disabled = !!s.blocked;
    const rerender = changed || this.wasBlocked !== s.blocked;
    this.wasBlocked = s.blocked;

    const total = queue.reduce((n, t) => n + t.duration, 0);
    this.tools.hidden = !queue.length;
    this.empty.hidden = !!queue.length;
    fill(this.empty, s.active ? "The queue is empty. Add a song above." : "Join a voice channel in Discord, then add a song above.");
    this.total.textContent = `${count(queue.length, "track")}, ${span(total)}`;
    this.dedupe.hidden = this.clear.hidden = !!s.blocked;
    this.compact.hidden = !s.current || !!s.blocked;
    if (document.activeElement !== this.loop) this.loop.value = s.loop;
    if (!this.volume.held) this.volume.value = s.volume;

    if (rerender) {
      refill(this.list, queue.map((t, i) => trackRow(t, i, { people, extra: " ", grip: !s.blocked, buttons: s.blocked ? [] : [
        iconButton("play", `Skip to ${t.title}`, (e) => this.jump(e.currentTarget, t)),
        iconButton("x", `Remove ${t.title}`, (e) => this.s.act(e.currentTarget, "remove", { id: t.id })),
      ] })));
    }
    this.times();
  }

  /** Shows when each track will start. Unknown once something ahead has no length, or while paused or looping one track. */
  times() {
    const { state: s, queue, position } = this.s;
    let at = s.current && s.current.duration && !s.paused && s.loop !== "track" ? Date.now() + (s.current.duration - position) * 1000 : NaN;
    [...this.list.children].forEach((row, i) => {
      const el = row.querySelector(".when .muted"), text = Number.isNaN(at) ? "" : new Date(at).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" });
      if (el && el.textContent !== text) { el.textContent = text; el.title = text && `Plays at about ${text}`; }
      at = queue[i]?.duration ? at + queue[i].duration * 1000 : NaN;
    });
  }
}
