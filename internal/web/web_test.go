package web_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/modules/moderation"
	"github.com/Y4dd/jester/internal/web/demo"
)

const (
	guild = "/api/guilds/200000000000000001"
	other = "/api/guilds/200000000000000002"
)

type client struct {
	t      *testing.T
	env    *demo.Env
	h      http.Handler
	cookie *http.Cookie
}

func setup(t *testing.T) *client {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	env, err := demo.New(ctx, t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { env.Music.Stop(demo.Guild, "test"); cancel() })
	if err := env.Seed(ctx); err != nil {
		t.Fatal(err)
	}
	return &client{t: t, env: env, h: env.Server.Handler()}
}

func (c *client) as(user snowflake.ID) *client {
	c.t.Helper()
	cookie, err := c.env.Server.NewSession(context.Background(), user)
	if err != nil {
		c.t.Fatal(err)
	}
	cp := *c
	cp.cookie = cookie
	return &cp
}

func (c *client) do(method, path, body string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if c.cookie != nil {
		r.AddCookie(c.cookie)
	}
	for i := 0; i < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	return w
}

// want sends a request, checks the status and decodes the reply.
func (c *client) want(status int, method, path, body string) map[string]any {
	c.t.Helper()
	w := c.do(method, path, body)
	if w.Code != status {
		c.t.Fatalf("%s %s = %d %s, want %d", method, path, w.Code, w.Body, status)
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	return out
}

func TestAccess(t *testing.T) {
	c := setup(t)
	nobody, stranger, member, dj, owner := c, c.as(demo.Stranger), c.as(demo.Member), c.as(demo.DJ), c.as(demo.Owner)
	const move = `{"id":1,"to":1}`
	for _, tc := range []struct {
		name         string
		who          *client
		method, path string
		body         string
		status       int
	}{
		{"signed out", nobody, "GET", guild + "/overview", "", 401},
		{"not in the server", stranger, "GET", guild + "/overview", "", 404},
		{"in another server only", member, "GET", other + "/overview", "", 404},
		{"unknown server", owner, "GET", "/api/guilds/1/overview", "", 404},
		{"member reads", member, "GET", guild + "/overview", "", 200},
		{"member: moderation", member, "GET", guild + "/cases", "", 403},
		{"member: revoke", member, "POST", guild + "/cases/1/revoke", "", 403},
		{"member: settings", member, "GET", guild + "/settings", "", 403},
		{"member: change settings", member, "PATCH", guild + "/settings", `{"music_open":true}`, 403},
		{"member: control music", member, "POST", guild + "/music/clear", "", 400},
		{"member: start music", member, "POST", guild + "/music/play", `{"query":"x"}`, 400},
		{"member: server playlist", member, "DELETE", guild + "/playlists/2", "", 400},
		{"member: someone's playlist", member, "GET", guild + "/playlists/1", "", 400},
		{"dj: moderation", dj, "GET", guild + "/cases", "", 403},
		{"dj: control music", dj, "POST", guild + "/music/shuffle", "", 200},
		{"owner: moderation", owner, "GET", guild + "/cases", "", 200},
		{"owner: settings", owner, "GET", guild + "/settings", "", 200},
		{"unknown track", owner, "POST", guild + "/music/move", move, 400},
	} {
		if w := tc.who.do(tc.method, tc.path, tc.body); w.Code != tc.status {
			t.Errorf("%s: %d %s, want %d", tc.name, w.Code, w.Body, tc.status)
		}
	}

	if got := len(member.want(200, "GET", "/api/me", "")["guilds"].([]any)); got != 1 {
		t.Errorf("member sees %d servers, want 1", got)
	}
	if w := owner.do("POST", guild+"/music/clear", "", "Sec-Fetch-Site", "cross-site"); w.Code != 403 {
		t.Errorf("cross-site request = %d, want 403", w.Code)
	}
	owner.want(200, "POST", "/auth/logout", "")
	owner.want(401, "GET", "/api/me", "")
}

func TestSignIn(t *testing.T) {
	c := setup(t)
	w := c.do("GET", "/auth/login", "")
	loc, _ := url.Parse(w.Header().Get("Location"))
	state := loc.Query().Get("state")
	if loc.Host != "discord.com" || state == "" || loc.Query().Get("redirect_uri") != "http://localhost:8090/auth/callback" {
		t.Fatalf("login redirects to %s", loc)
	}
	c.cookie = w.Result().Cookies()[0]

	if got := c.do("GET", "/auth/callback?code="+demo.Owner.String()+"&state=forged", "").Header().Get("Location"); got != "/?login=expired" {
		t.Errorf("forged state → %q", got)
	}
	callback := "/auth/callback?code=" + demo.Owner.String() + "&state=" + state
	w = c.do("GET", callback, "")
	if got := w.Header().Get("Location"); got != "/" {
		t.Fatalf("callback → %q", got)
	}
	for _, k := range w.Result().Cookies() {
		if k.Name == "session" {
			if !k.HttpOnly || k.SameSite != http.SameSiteLaxMode {
				t.Errorf("weak session cookie: %v", k)
			}
			signedIn := *c
			signedIn.cookie = k
			if name := signedIn.want(200, "GET", "/api/me", "")["user"].(map[string]any)["name"]; name != "Robin" {
				t.Errorf("signed in as %v", name)
			}
		}
	}

	c.env.App.Config.WebAllowedUsers = []snowflake.ID{demo.DJ}
	if got := c.do("GET", callback, "").Header().Get("Location"); got != "/?login=denied" {
		t.Errorf("user outside WEB_ALLOWED_USERS → %q", got)
	}
	c.as(demo.Owner).want(401, "GET", "/api/me", "") // existing sessions end too
}

func TestMusic(t *testing.T) {
	c := setup(t).as(demo.Owner)
	queue := func() (ids []json.Number, rev string) {
		var s struct {
			Queue []struct{ ID json.Number }
			Rev   string `json:"queue_rev"`
		}
		if err := json.Unmarshal(c.do("GET", guild+"/music", "").Body.Bytes(), &s); err != nil {
			t.Fatal(err)
		}
		for _, q := range s.Queue {
			ids = append(ids, q.ID)
		}
		return ids, s.Rev
	}
	before, rev := queue()
	for deadline := time.Now().Add(5 * time.Second); len(before) != 7 && time.Now().Before(deadline); before, rev = queue() {
		time.Sleep(time.Millisecond) // the first song leaves the queue in the background
	}
	if len(before) != 7 {
		t.Fatalf("queue has %d tracks, want 7", len(before))
	}
	if s := c.want(200, "GET", guild+"/music?rev="+rev, ""); s["queue"] != nil {
		t.Error("unchanged queue was sent again")
	}

	c.want(200, "POST", guild+"/music/move", `{"id":`+before[3].String()+`,"to":1}`)
	after, rev2 := queue()
	if after[0] != before[3] || rev == rev2 {
		t.Errorf("move: %v → %v", before, after)
	}
	c.want(200, "POST", guild+"/music/remove", `{"id":`+before[3].String()+`}`)
	c.want(400, "POST", guild+"/music/remove", `{"id":`+before[3].String()+`}`)
	if m := c.want(200, "POST", guild+"/music/play", `{"query":"some song","next":true}`)["message"]; m != "Queued some song at #1" {
		t.Errorf("play: %v", m)
	}
	c.want(200, "POST", guild+"/music/jump", `{"id":`+before[6].String()+`}`)
	if left, _ := queue(); len(left) != 0 {
		t.Errorf("%d tracks left after jumping to the last", len(left))
	}
	c.want(400, "POST", guild+"/music/volume", `{"volume":900}`)
	c.want(200, "POST", guild+"/music/stop", "")
	if c.want(200, "GET", guild+"/music", "")["active"] != false {
		t.Error("still active after stop")
	}

	// Errors written for Discord are readable on the web.
	member := c.as(demo.Member)
	if b := member.want(200, "GET", guild+"/music", "")["blocked"]; b != "You need the @DJ role to use music." {
		t.Errorf("blocked = %v", b)
	}
}

func TestPlaylists(t *testing.T) {
	c := setup(t).as(demo.Member)
	pl := c.want(200, "POST", guild+"/playlists", `{"name":"Mine","scope":"user"}`)
	path := guild + "/playlists/" + json.Number(jsonString(pl["id"])).String()
	c.want(400, "POST", guild+"/playlists", `{"name":"Ours","scope":"guild"}`)
	c.want(200, "POST", path+"/tracks", `{"from":"query","query":"one"}`)
	c.want(200, "POST", path+"/tracks", `{"from":"queue"}`)
	tracks := c.want(200, "GET", path, "")["tracks"].([]any)
	if len(tracks) != 9 {
		t.Fatalf("%d tracks, want 9", len(tracks))
	}
	first := path + "/tracks/" + jsonString(tracks[0].(map[string]any)["id"])
	c.want(200, "PATCH", first, `{"to":9}`)
	tracks = c.want(200, "GET", path, "")["tracks"].([]any)
	if tracks[8].(map[string]any)["title"] != "one" {
		t.Errorf("move: last track is %v", tracks[8])
	}
	c.want(200, "DELETE", first, "")
	c.want(200, "PATCH", path, `{"name":"Renamed"}`)
	c.as(demo.DJ).want(400, "DELETE", path, "")
	c.want(200, "DELETE", path, "")
}

func jsonString(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestSettings(t *testing.T) {
	c := setup(t).as(demo.Owner)
	get := func() map[string]any { return c.want(200, "GET", guild+"/settings", "")["settings"].(map[string]any) }

	c.want(200, "PATCH", guild+"/settings", `{"welcome_channel":"400000000000000001","level_rewards":{"10":"500000000000000003"}}`)
	s := get()
	if s["welcome_channel"] != "400000000000000001" || s["timezone"] != "Europe/London" {
		t.Errorf("partial update: %v", s)
	}
	if r := s["level_rewards"].(map[string]any); len(r) != 1 || r["10"] == nil {
		t.Errorf("rewards should be replaced, not merged: %v", r)
	}
	c.want(200, "PATCH", guild+"/settings", `{"welcome_channel":"0"}`)
	if v := get()["welcome_channel"]; v != nil {
		t.Errorf("welcome_channel not cleared: %v", v)
	}

	c.want(200, "PATCH", guild+"/settings", `{"warn_timeout_minutes":0}`) // the field was emptied
	if v := get()["warn_timeout_minutes"]; v != 60.0 {
		t.Errorf("an empty timeout length became %v, want the 60 that is shown", v)
	}

	c.want(200, "PATCH", guild+"/settings", `{"automod_spam":true}`)
	if v := get()["automod_spam"]; v != true {
		t.Errorf("automod_spam is %v", v)
	}

	c.want(200, "PATCH", guild+"/settings", `{"auto_roles":["500000000000000003"]}`)

	before := jsonString(get())
	for _, bad := range []string{
		`{"timezone":"Mars/Olympus"}`, `{"nope":1}`, `{"warn_timeout_at":9}`, `{"starboard_threshold":101}`,
		`{"welcome_channel":"400000000000000010"}`, `{"welcome_channel":"123"}`, `{"member_log_channel":"123"}`, `{"music_open":"yes"}`,
		`{"music_open":true,"auto_roles":["500000000000000002"]}`, // above the bot's role
		`{"level_rewards":{"0":"500000000000000003"}}`, `[]`,
		`{"Auto_Roles":["500000000000000002"]}`, `{"Level_Rewards":{"10":"500000000000000002"}}`, // JSON keys match in any case
	} {
		c.want(400, "PATCH", guild+"/settings", bad)
	}
	if after := jsonString(get()); after != before {
		t.Errorf("a rejected change was saved:\n%s\n%s", before, after)
	}
}

// Members don't get to see what happens in channels hidden from them.
func TestHiddenChannels(t *testing.T) {
	c := setup(t)
	check := func(who snowflake.ID, events, giveaways int) {
		t.Helper()
		got := c.as(who).want(200, "GET", guild+"/events", "")
		overview := c.as(who).want(200, "GET", guild+"/overview", "")["events"].([]any)
		if e, g := len(got["events"].([]any)), len(got["giveaways"].([]any)); e != events || g != giveaways || len(overview) != events {
			t.Errorf("%d sees %d events (%d on the overview) and %d giveaways, want %d and %d", who, e, len(overview), g, events, giveaways)
		}
	}
	put := func(id snowflake.ID, typ int, extra string) {
		var ch discord.UnmarshalChannel
		if err := json.Unmarshal(fmt.Appendf(nil, `{"id":"%d","guild_id":"%d","name":"x","type":%d%s}`, id, demo.Guild, typ, extra), &ch); err != nil {
			t.Fatal(err)
		}
		c.env.App.Client.Caches.AddChannel(ch.Channel.(discord.GuildChannel))
	}
	hidden := fmt.Sprintf(`,"permission_overwrites":[{"id":"%d","type":0,"allow":"0","deny":"%d"}]`, demo.Guild, int64(discord.PermissionViewChannel))

	check(demo.Member, 2, 1)
	put(demo.Lounge, 2, hidden)
	put(demo.General, 0, hidden)
	check(demo.Member, 1, 0) // the other event isn't in a channel
	check(demo.Owner, 2, 1)

	// Music plays in the lounge.
	music := c.as(demo.Member).want(200, "GET", guild+"/music", "")
	refused := c.as(demo.Member).want(400, "POST", guild+"/music/skip", "")
	if music["channel"] != "a channel you can't see" || music["blocked"] != "You need to be in a channel you can't see to control playback." || refused["error"] != music["blocked"] {
		t.Errorf("a hidden voice channel is named: %v, %v, %v", music["channel"], music["blocked"], refused["error"])
	}
	if got := c.as(demo.Owner).want(200, "GET", guild+"/music", "")["channel"]; got != "x" {
		t.Errorf("the owner sees the channel as %v", got)
	}

	// The giveaway is in a thread.
	const thread = 400000000000000050
	if _, err := c.env.App.DB.Exec(`UPDATE giveaways SET channel_id = ?`, int64(thread)); err != nil {
		t.Fatal(err)
	}
	put(thread, 11, fmt.Sprintf(`,"parent_id":"%d","thread_metadata":{}`, demo.General))
	check(demo.Member, 1, 0)
	put(demo.General, 0, "")
	check(demo.Member, 1, 1)
	put(thread, 12, fmt.Sprintf(`,"parent_id":"%d","thread_metadata":{}`, demo.General))
	check(demo.Member, 1, 0)
	check(demo.Owner, 2, 1)
}

func TestCases(t *testing.T) {
	c := setup(t).as(demo.Owner)
	if got := c.want(200, "GET", guild+"/cases?action=warn", "")["total"]; got != 2.0 {
		t.Errorf("warnings = %v", got)
	}
	if got := c.want(200, "GET", guild+"/cases?user=300000000000000005", "")["total"]; got != 2.0 {
		t.Errorf("cases for one user = %v", got)
	}
	c.want(200, "POST", guild+"/cases/1/revoke", "")
	c.want(400, "POST", guild+"/cases/1/revoke", "")
	c.want(400, "POST", guild+"/cases/2/revoke", "") // a timeout
	c.want(200, "PATCH", guild+"/cases/2", `{"reason":"New reason"}`)
	c.want(400, "PATCH", guild+"/cases/99", `{"reason":"x"}`)
	first := c.want(200, "GET", guild+"/cases?user=300000000000000005", "")["cases"].([]any)[0].(map[string]any)
	if first["reason"] != "New reason" || first["target"].(map[string]any)["name"] != "Ash" {
		t.Errorf("case = %v", first)
	}
	if err := moderation.NewCaseStore(c.env.App.DB).Create(t.Context(), &moderation.Case{GuildID: demo.Guild, Action: moderation.ActionLock,
		TargetID: 400000000000000001, ModeratorID: demo.Owner}); err != nil {
		t.Fatal(err)
	}
	if err := moderation.NewCaseStore(c.env.App.DB).Create(t.Context(), &moderation.Case{GuildID: demo.Guild, Action: moderation.ActionWarn,
		TargetID: demo.Owner, ModeratorID: demo.Member, Reason: "theirs"}); err != nil {
		t.Fatal(err)
	}
	own := c.want(200, "GET", guild+"/cases?action=warn", "")["cases"].([]any)[0].(map[string]any)
	path := fmt.Sprintf("%s/cases/%v", guild, own["no"])
	c.want(400, "POST", path+"/revoke", "") // nobody changes their own record
	c.want(400, "PATCH", path, `{"reason":"nothing"}`)
	locked := c.want(200, "GET", guild+"/cases?action=lock", "")["cases"].([]any)[0].(map[string]any)
	if name := locked["target"].(map[string]any)["name"].(string); !strings.HasPrefix(name, "#") || name == "#unknown-channel" {
		t.Errorf("a locked channel is shown as %q", name)
	}
	c.want(200, "GET", guild+"/leaderboard", "")
	c.want(200, "GET", guild+"/events", "")
}
