// Run by TestDashboard on the page itself. Anything thrown fails the test.
(async () => {
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const until = async (what, fn) => {
    for (let i = 0; i < 100; i++) { const v = fn(); if (v) return v; await sleep(50); }
    throw new Error(`never happened: ${what}\n${document.body?.innerText.slice(0, 600)}`);
  };
  const same = (what, got, want) => { if (got !== want) throw new Error(`${what}: ${got}, want ${want}`); };
  const $ = (s) => document.querySelector(s), all = (s) => [...document.querySelectorAll(s)];
  const press = async (label) => (await until(`a button "${label}"`, () =>
    all("button").filter((b) => b.offsetParent && !b.disabled && (b.textContent.trim() === label || b.getAttribute("aria-label")?.startsWith(label))).at(-1))).click();
  const type = (el, value) => { el.value = value; el.dispatchEvent(new Event("input", { bubbles: true })); };
  const open = async (page, title) => { location.hash = `#/200000000000000001/${page}`; await until(`the page ${page}`, () => $("main h1")?.textContent === title); };
  const closed = () => until("the dialog to close", () => !$("dialog"));
  const error = () => until("an error in the dialog", () => $("dialog [role=alert]:not([hidden])")?.textContent);

  await until("the dashboard", () => $("nav a") && $("main h1"));
  for (const [page, title] of [["overview", "Night Shift"], ["queue", "Queue"], ["playlists", "Playlists"], ["leaderboard", "Leaderboard"], ["events", "Events"], ["moderation", "Moderation"], ["settings", "Settings"]]) {
    await open(page, title);
    same(`${page} shows a broken value`, all("main *").find((e) => !e.children.length && /undefined|NaN|\[object|Invalid Date/.test(e.textContent))?.textContent, undefined);
    same(`${page} scrolls sideways`, document.documentElement.scrollWidth > innerWidth || $("main").scrollWidth > $("main").clientWidth + 1, false);
    same(`${page} has a control without a name`, all("button, input, select, textarea, a").find((e) => e.offsetParent
      && !(e.getAttribute("aria-label") || e.textContent.trim() || e.labels?.[0]?.textContent || e.title))?.outerHTML, undefined);
  }

  // Changes wait here, so there is time to look while one is being saved. While down, they fail.
  const real = window.fetch;
  let down = false;
  window.fetch = async (url, o) => {
    if (o?.method && o.method !== "GET") { await sleep(300); if (down) throw new Error("down"); }
    return real(url, o);
  };

  // A dialog that can't be saved keeps what was typed.
  await open("playlists", "Playlists");
  await press("New playlist");
  $("dialog input").value = "Late drive"; // taken
  await press("Create");
  same("error", (await error()).includes("already exists"), true);
  same("typed name", $("dialog input").value, "Late drive");
  $("dialog input").value = "<b>Mine</b>";
  await press("Create");
  await until("the new playlist", () => $("main h1")?.textContent === "<b>Mine</b>");
  await open("moderation", "Moderation");
  down = true;
  await press("Edit the reason");
  $("dialog textarea").value = "A long story";
  await press("Save reason");
  same("error", (await error()).includes("reach the bot"), true);
  down = false;
  await press("Save reason");
  await closed();
  await until("the new reason", () => $("tbody")?.innerText.includes("A long story"));

  // Settings can't be changed while they are being saved.
  await open("settings", "Settings");
  type($("main textarea"), "Hello {user}");
  await press("Save changes");
  same("locked while saving", !!$("main textarea").closest("[inert]"), true);
  await until("the settings to be saved", () => $(".savebar").hidden);
  same("locked after saving", !!$("main textarea").closest("[inert]"), false);
  same("saved text", $("main textarea").value, "Hello {user}");

  // Skipping ahead asks first when it drops tracks.
  await open("queue", "Queue");
  const tracks = () => all(".tracks li").length;
  const skip = (i) => all(".tracks .acts button").filter((b) => b.getAttribute("aria-label").startsWith("Skip to"))[i].click();
  const queued = await until("the queue", tracks);
  skip(2);
  await until("a question", () => $("dialog")?.innerText.includes("2 tracks"));
  await press("Cancel");
  await closed();
  same("tracks after cancelling", tracks(), queued);
  skip(2);
  await press("Skip to it");
  await until("the tracks to go", () => tracks() === queued - 3);
  skip(0); // loses nothing
  await until("the next track", () => tracks() === queued - 4);

  // A refresh doesn't move the volume slider while it is held, though a touched slider has no focus in Safari.
  const volume = $(".compact input[type=range]"), before = volume.value;
  type(volume, "35");
  await sleep(2600);
  same("volume while dragging", volume.value, "35");
  volume.dispatchEvent(new Event("pointerup"));
  await until("the real volume", () => volume.value === before);
})();
