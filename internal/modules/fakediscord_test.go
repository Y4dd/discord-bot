package modules

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/config"
	"github.com/Y4dd/jester/internal/db"
	"github.com/Y4dd/jester/internal/guildcfg"
	"github.com/Y4dd/jester/internal/modules/music"
	"github.com/Y4dd/jester/internal/scheduler"
	"github.com/Y4dd/jester/internal/usercfg"
)

// obj is a JSON object as Discord sends or receives it.
type obj = map[string]any

const (
	guildID snowflake.ID = 1000
	selfID  snowflake.ID = 1001

	general snowflake.ID = 2000 + iota
	system
	lounge
	staffRoom
	modLog
	board
	support
)

const (
	botRole snowflake.ID = 3000 + iota
	djRole
	supportRole
	red
	blue
	verified
	reward
	above // higher than the bot's role
)

type person struct {
	id    snowflake.ID
	name  string
	perms discord.Permissions
	roles []snowflake.ID
	noDMs bool
	quiet *time.Time // timed out until then
}

// slowCalls is how many requests a handler may make before it answers. With more, a slow moment at Discord makes
// it miss the 3 seconds it has: it should defer its answer.
const slowCalls = 3

// world is the whole bot running against a fake Discord that refuses whatever the real one would.
type world struct {
	t       *testing.T
	app     *app.App
	client  *bot.Client
	mods    []app.Module
	command map[string][]discord.ApplicationCommandOption // "/case show" -> its options
	ran     map[string]bool
	done    chan error

	mu        sync.Mutex
	nextID    snowflake.ID
	people    map[snowflake.ID]*person
	channels  map[snowflake.ID]obj
	messages  []obj // every message and interaction response, oldest first
	banned    map[snowflake.ID]bool
	native    map[string]obj // scheduled events
	calls     []string
	original  obj // what the current interaction's answer is: a new message, or the one its button is on
	last      obj // the newest answer, or the one edited last
	modal     obj
	choices   []any
	replied   bool
	errors    int // error replies shown so far
	asked     int // calls made before the current interaction
	playing   bool
	noEvents  bool // the bot may not create events
	botLacks  discord.Permissions
	down      bool          // messages can't be posted because Discord has problems
	noPost    bool          // the bot may not post messages, except in DMs
	noDelete  bool          // the bot may not delete messages
	noUnban   bool          // the bot may not lift bans
	noArchive bool          // threads can't be archived because Discord has problems
	noRoles   bool          // roles can't be given because Discord has problems
	onLookup  func()        // called once, before the next lookup of a member is answered
	forbid    string        // requests containing this are refused
	noHistory bool          // old messages can't be read because Discord has problems
	holdEdits chan struct{} // while set, edits of messages wait for it to close, as when there are too many
	roster    []obj         // the server's member list
	logs      []string
}

func newWorld(t *testing.T) *world {
	ctx, cancel := context.WithCancel(context.Background())
	dir, err := os.MkdirTemp("", "j") // t.TempDir paths can exceed the socket path limit
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.Open(ctx, filepath.Join(dir, "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); conn.Close(); os.RemoveAll(dir) })

	w := &world{t: t, command: map[string][]discord.ApplicationCommandOption{}, ran: map[string]bool{}, done: make(chan error, 1),
		nextID: snowflake.New(time.Now()), people: map[snowflake.ID]*person{}, channels: map[snowflake.ID]obj{},
		banned: map[snowflake.ID]bool{}, native: map[string]obj{}}
	logger := slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelWarn}))

	ytdlp := filepath.Join(dir, "yt-dlp")
	if err := os.WriteFile(ytdlp, []byte(`#!/bin/sh
for last; do :; done
case "$last" in *list=long)
	printf '{"_type":"playlist","entries":['
	i=0; while [ $i -lt 200 ]; do printf '{"title":"Long %d","url":"https://youtu.be/%d"},' $i $i; i=$((i+1)); done
	printf '{"title":"Long 200","url":"https://youtu.be/200"}]}'; exit;;
esac
case "$last" in *list=empty) printf '{"_type":"playlist","title":"Empty","entries":[]}'; exit;; esac
title=$(printf '%s' "$last" | sed 's/^ytsearch1://' | tr -d '"\\')
printf '{"title":"%s","webpage_url":"https://www.youtube.com/watch?v=%s","duration":214}' "$title" "$(printf '%s' "$title" | tr -d ' ')"
`), 0o755); err != nil {
		t.Fatal(err)
	}
	w.app = &app.App{DB: conn, Scheduler: scheduler.New(conn, logger), Settings: guildcfg.NewStore(conn), Users: usercfg.NewStore(conn), Logger: logger,
		Config: config.Config{YtDlpPath: ytdlp, RequestUserIDs: []snowflake.ID{owner.id}, OllamaModel: "m",
			OllamaSocket: serveUnix(t, dir, "ai", func(rw http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(rw, `{"message":{"role":"assistant","content":"Paris"},"done":true}`)
			}),
			SeerrSocket: serveUnix(t, dir, "seerr", func(rw http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					rw.WriteHeader(http.StatusCreated)
					_, _ = io.WriteString(rw, `{"id":1,"status":1,"media":{"id":1}}`)
					return
				}
				_, _ = io.WriteString(rw, `{"results":[{"id":603,"mediaType":"movie","title":"The Matrix","releaseDate":"1999-03-31"}],
					"title":"The Matrix","releaseDate":"1999-03-31","seasons":[]}`)
			})}}

	w.mods = All(w.app)
	router := app.NewRouter(ctx, logger)
	router.Use(func(next handler.Handler) handler.Handler { // reports when a handler is done, and how it went
		return func(e *handler.InteractionEvent) error {
			err := next(e)
			w.done <- err
			return err
		}
	})
	for _, m := range w.mods {
		if mm, ok := m.(*music.Module); ok {
			mm.UseSilentAudio()
		}
		for _, c := range m.Commands() {
			if sc, ok := c.(discord.SlashCommandCreate); ok {
				w.define("/"+sc.Name, sc.Options)
			}
		}
		m.Register(router)
		if jm, ok := m.(app.JobModule); ok {
			for typ, h := range jm.Jobs() {
				w.app.Scheduler.Handle(typ, h)
			}
		}
	}
	w.client, err = disgo.New(base64.RawStdEncoding.EncodeToString([]byte(selfID.String()))+".x.x", bot.WithLogger(logger),
		bot.WithRestClientConfigOpts(rest.WithHTTPClient(&http.Client{Transport: w})),
		bot.WithCacheConfigOpts(cache.WithCaches(cache.FlagsAll)), bot.WithEventListeners(router))
	if err != nil {
		t.Fatal(err)
	}
	w.app.Client = w.client
	for _, m := range w.mods {
		if lm, ok := m.(app.ListenerModule); ok {
			w.client.AddEventListeners(lm.Listeners()...)
		}
	}
	w.seed()
	return w
}

func serveUnix(t *testing.T, dir, name string, h http.HandlerFunc) string {
	sock := filepath.Join(dir, name)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { srv.Close() })
	return sock
}

func (w *world) define(path string, opts []discord.ApplicationCommandOption) {
	hasSub := false
	for _, o := range opts {
		if s, ok := o.(discord.ApplicationCommandOptionSubCommand); ok {
			hasSub = true
			w.define(path+" "+s.Name, s.Options)
		}
	}
	if !hasSub {
		w.command[path] = opts
	}
}

func (w *world) seed() {
	c := w.client.Caches
	const everyone = discord.PermissionViewChannel | discord.PermissionSendMessages | discord.PermissionReadMessageHistory | discord.PermissionEmbedLinks
	sys := system
	c.AddGuild(discord.CacheGuild{Guild: discord.Guild{ID: guildID, Name: "Test", OwnerID: owner.id, SystemChannelID: &sys}})
	for id, r := range map[snowflake.ID]discord.Role{
		guildID: {Name: "@everyone", Permissions: everyone}, botRole: {Name: "Jester", Position: 10, Managed: true, Permissions: discord.PermissionsAll &^ discord.PermissionAdministrator},
		djRole: {Name: "DJ", Position: 3}, supportRole: {Name: "Support", Position: 4}, red: {Name: "Red", Position: 1}, blue: {Name: "Blue", Position: 1},
		verified: {Name: "Verified", Position: 1}, reward: {Name: "Regular", Position: 1}, above: {Name: "Above", Position: 12},
	} {
		r.ID, r.GuildID = id, guildID
		c.AddRole(r)
	}
	for id, name := range map[snowflake.ID]string{general: "general", system: "welcome", staffRoom: "staff", modLog: "mod-log", board: "starboard", support: "support"} {
		w.addChannel(obj{"id": id, "type": 0, "name": name})
	}
	owner.roles, member.roles, other.roles = nil, nil, nil
	w.addChannel(obj{"id": lounge, "type": 2, "name": "Lounge"})
	w.channels[staffRoom]["permission_overwrites"] = []any{obj{"id": guildID, "type": 0, "allow": "0", "deny": fmt.Sprint(int64(discord.PermissionViewChannel))}}
	w.addChannel(w.channels[staffRoom])
	for _, p := range []*person{{id: selfID, name: "Jester", roles: []snowflake.ID{botRole}}, owner, member, other} {
		w.people[p.id] = p
		w.cacheMember(p)
	}
	c.SetSelfUser(discord.OAuth2User{User: discord.User{ID: selfID, Username: "Jester", Bot: true}})
	for _, id := range []snowflake.ID{owner.id, member.id} {
		ch := lounge
		c.AddVoiceState(discord.VoiceState{GuildID: guildID, ChannelID: &ch, UserID: id})
	}
}

func (w *world) addChannel(ch obj) {
	ch["guild_id"] = guildID
	w.channels[ch["id"].(snowflake.ID)] = ch
	var parsed discord.UnmarshalChannel
	if err := json.Unmarshal(encode(ch), &parsed); err != nil {
		w.t.Fatal(err)
	}
	w.client.Caches.AddChannel(parsed.Channel.(discord.GuildChannel))
}

func (w *world) cacheMember(p *person) {
	w.client.Caches.AddMember(discord.Member{GuildID: guildID, User: discord.User{ID: p.id, Username: p.name, Bot: p.id == selfID}, RoleIDs: slices.Clone(p.roles)})
}

func encode(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false) // so mentions can be searched for
	if err := enc.Encode(v); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// plain turns a payload struct into what Discord would receive.
func plain(v any) obj {
	var out obj
	if err := json.Unmarshal(encode(v), &out); err != nil {
		panic(err)
	}
	return out
}

// Write collects the bot's warnings and errors.
func (w *world) Write(line []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.logs = append(w.logs, string(line))
	return len(line), nil
}

// ---- REST ----

func (w *world) RoundTrip(r *http.Request) (*http.Response, error) {
	body := obj{}
	var files int
	if r.Body != nil {
		typ, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		data, _ := io.ReadAll(r.Body)
		if strings.HasPrefix(typ, "multipart/") {
			mr := multipart.NewReader(bytes.NewReader(data), params["boundary"])
			for {
				p, err := mr.NextPart()
				if err != nil {
					break
				}
				content, _ := io.ReadAll(p)
				if p.FormName() == "payload_json" {
					data = content
				} else {
					files++
				}
			}
		}
		_ = json.Unmarshal(data, &body)
	}
	path := strings.Trim(strings.SplitN(r.URL.Path, "/", 4)[3], "/") // drop /api/vN
	w.mu.Lock()
	if hold := w.holdEdits; hold != nil && r.Method == "PATCH" && strings.HasPrefix(path, "channels/") && strings.Contains(path, "/messages/") {
		w.mu.Unlock()
		<-hold
		w.mu.Lock()
	}
	if f := w.onLookup; f != nil && r.Method == "GET" && strings.Contains(path, "/members/") {
		w.onLookup = nil
		w.mu.Unlock()
		f()
		w.mu.Lock()
	}
	defer w.mu.Unlock()
	w.calls = append(w.calls, r.Method+" "+path)
	status, reply := 400, any(obj{"code": 50035, "message": "Invalid Form Body"})
	if w.forbid != "" && strings.Contains(r.Method+" "+path, w.forbid) {
		status, reply = 403, obj{"code": 50013, "message": "Missing Permissions"}
	} else if !refusesEmoji(body) {
		status, reply = w.serve(r, strings.Split(path, "/"), body, files)
	}
	res := &http.Response{StatusCode: status, Status: http.StatusText(status), Request: r, Header: http.Header{"Content-Type": {"application/json"}}, Body: http.NoBody}
	if reply != nil {
		res.Body = io.NopCloser(bytes.NewReader(encode(reply)))
	}
	return res, nil
}

func (w *world) newID() snowflake.ID { w.nextID += 1 << 22; return w.nextID }

func (w *world) serve(r *http.Request, p []string, body obj, files int) (int, any) {
	id := func(i int) snowflake.ID { v, _ := snowflake.Parse(p[i]); return v }
	missing := func(code int) (int, any) { return 404, obj{"code": code, "message": "Unknown"} }
	route := r.Method + " " + p[0]
	if len(p) > 2 {
		route += " " + p[2]
	}
	route += " " + strconv.Itoa(len(p))
	switch route {
	case "POST channels messages 3":
		if w.channels[id(1)] == nil {
			return missing(10003)
		}
		if w.down {
			return 503, nil
		}
		if w.noPost && w.channels[id(1)]["recipient"] == nil {
			return 403, obj{"code": 50001, "message": "Missing Access"}
		}
		if to, ok := w.channels[id(1)]["recipient"].(snowflake.ID); ok && w.people[to] != nil && w.people[to].noDMs {
			return 403, obj{"code": 50007, "message": "Cannot send messages to this user"}
		}
		w.checkMessage(body, true, files)
		if ref, ok := body["message_reference"].(obj); ok && ref["fail_if_not_exists"] != false &&
			!slices.ContainsFunc(w.messages, func(m obj) bool { return fmt.Sprint(m["id"]) == ref["message_id"] }) {
			return 400, obj{"code": 50035, "message": "Unknown message"}
		}
		return 200, w.store(id(1), body, selfID)
	case "GET channels messages 3":
		if w.noHistory {
			return 503, nil
		}
		before, _ := snowflake.Parse(r.URL.Query().Get("before"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		out := []obj{}
		for _, m := range slices.Backward(w.messages) {
			if m["channel_id"] == id(1) && m["flags"] != float64(discord.MessageFlagEphemeral) && (before == 0 || m["id"].(snowflake.ID) < before) && len(out) < limit {
				out = append(out, m)
			}
		}
		return 200, out
	case "GET invites 2":
		switch p[1] {
		case "ours", "ours2", "ours3", "ours4":
			return 200, obj{"code": p[1], "guild": obj{"id": guildID, "name": "Test"}}
		case "theirs":
			return 200, obj{"code": p[1], "guild": obj{"id": guildID + 1, "name": "Elsewhere"}}
		case "broken":
			return 503, nil
		}
		return missing(10006)
	case "POST channels messages 4": // bulk-delete
		ids := body["messages"].([]any)
		if len(ids) < 2 || len(ids) > 100 {
			w.t.Errorf("bulk delete of %d messages", len(ids))
		}
		w.messages = slices.DeleteFunc(w.messages, func(m obj) bool { return slices.Contains(ids, any(fmt.Sprint(m["id"]))) })
		return 204, nil
	case "GET channels messages 4", "PATCH channels messages 4", "DELETE channels messages 4":
		if w.noDelete && r.Method == "DELETE" {
			return 403, obj{"code": 50013, "message": "Missing Permissions"}
		}
		i := slices.IndexFunc(w.messages, func(m obj) bool { return m["channel_id"] == id(1) && m["id"] == id(3) })
		if i < 0 {
			return missing(10008)
		}
		switch r.Method {
		case "PATCH":
			w.checkMessage(body, false, files)
			maps.Copy(w.messages[i], body)
		case "DELETE":
			w.messages = slices.Delete(w.messages, i, i+1)
			return 204, nil
		}
		return 200, w.messages[i]
	case "POST channels threads 3":
		ch := obj{"id": w.newID(), "type": body["type"], "name": body["name"], "parent_id": id(1), "guild_id": guildID, "thread_metadata": obj{}}
		w.channels[ch["id"].(snowflake.ID)] = ch
		return 201, ch
	case "GET channels 2", "PATCH channels 2":
		ch := w.channels[id(1)]
		if ch == nil {
			return missing(10003)
		}
		if w.noArchive && body["archived"] == true {
			return 503, nil
		}
		maps.Copy(ch, body)
		return 200, ch
	case "DELETE channels 2":
		ch := w.channels[id(1)]
		if ch == nil {
			return missing(10003)
		}
		delete(w.channels, id(1))
		return 200, ch
	case "PUT channels permissions 4":
		ch := w.channels[id(1)]
		ows := slices.DeleteFunc(slices.Clone(list(ch, "permission_overwrites")), func(o any) bool { return fmt.Sprint(o.(obj)["id"]) == p[3] })
		ch["permission_overwrites"] = append(ows, obj{"id": p[3], "type": body["type"], "allow": body["allow"], "deny": body["deny"]})
		w.addChannel(ch)
		return 204, nil
	case "PUT channels thread-members 4", "DELETE channels permissions 4":
		return 204, nil
	case "POST users channels 3":
		to, _ := snowflake.Parse(fmt.Sprint(body["recipient_id"]))
		dm := obj{"id": w.newID(), "type": 1, "recipient": to}
		w.channels[dm["id"].(snowflake.ID)] = dm
		return 200, dm
	case "PUT guilds bans 4":
		w.banned[id(3)] = true
		return 204, nil
	case "DELETE guilds bans 4":
		if w.noUnban {
			return 403, obj{"code": 50013, "message": "Missing Permissions"}
		}
		if !w.banned[id(3)] {
			return missing(10026)
		}
		delete(w.banned, id(3))
		return 204, nil
	case "GET guilds emojis 3":
		return 200, []obj{{"id": "5050", "name": "kept"}}
	case "GET guilds members 3":
		after, _ := snowflake.Parse(r.URL.Query().Get("after"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		page := w.roster[min(int(after), len(w.roster)):] // their IDs count up from 1
		return 200, page[:min(limit, len(page))]
	case "GET guilds members 4", "PATCH guilds members 4", "DELETE guilds members 4":
		who := w.people[id(3)]
		if who == nil {
			return missing(10007)
		}
		if r.Method == "DELETE" {
			return 204, nil
		}
		return 200, who.json()
	case "PUT guilds members 6", "DELETE guilds members 6":
		if w.noRoles && r.Method == "PUT" {
			return 503, nil
		}
		who := w.people[id(3)]
		if who == nil { // from the roster
			return 204, nil
		}
		who.roles = slices.DeleteFunc(who.roles, func(x snowflake.ID) bool { return x == id(5) })
		if r.Method == "PUT" {
			who.roles = append(who.roles, id(5))
		}
		w.cacheMember(who)
		return 204, nil
	case "POST guilds channels 3":
		ch := obj{"id": w.newID(), "guild_id": guildID}
		maps.Copy(ch, body)
		w.channels[ch["id"].(snowflake.ID)] = ch
		return 201, ch
	case "POST guilds scheduled-events 3":
		if w.noEvents {
			return 403, obj{"code": 50013, "message": "Missing Permissions"}
		}
		start, _ := time.Parse(time.RFC3339, body["scheduled_start_time"].(string))
		if !start.After(time.Now()) || body["name"] == "" || (body["entity_type"] == float64(3)) == (body["channel_id"] != nil) {
			w.t.Errorf("Discord refuses this event: %v", body)
		}
		ev := obj{"id": w.newID(), "guild_id": guildID, "status": 1}
		maps.Copy(ev, body)
		w.native[fmt.Sprint(ev["id"])] = ev
		return 200, ev
	case "GET guilds scheduled-events 4", "PATCH guilds scheduled-events 4", "DELETE guilds scheduled-events 4":
		ev := w.native[p[3]]
		if ev == nil {
			return missing(10070)
		}
		if r.Method == "DELETE" {
			w.removeEvent(p[3])
			return 204, nil
		}
		if r.Method == "PATCH" {
			if body["scheduled_start_time"] != nil && ev["status"] != 1 {
				w.t.Error("Discord refuses to move an event that has started")
			}
			w.changeEvent(p[3], body)
		}
		return 200, ev
	case "PATCH webhooks token 5", "GET webhooks token 5", "DELETE webhooks token 5": // an interaction's response
		i := slices.IndexFunc(w.messages, func(m obj) bool { return w.original != nil && m["id"] == w.original["id"] })
		if i < 0 {
			return missing(10008)
		}
		switch r.Method {
		case "PATCH":
			w.checkMessage(body, false, files)
			maps.Copy(w.messages[i], body)
			w.last = w.messages[i]
		case "DELETE":
			w.messages = slices.Delete(w.messages, i, i+1)
			return 204, nil
		}
		return 200, w.messages[i]
	case "POST webhooks token 3":
		w.checkMessage(body, true, files)
		if strings.Contains(string(encode(body)), `"title":"Couldn't `) { // a failure after a deferred answer
			w.errors++
			return 200, w.store(general, body, selfID)
		}
		m := w.store(general, body, selfID)
		m["response"], w.last = true, m
		return 200, m
	}
	w.t.Errorf("the fake Discord doesn't know %s %s", r.Method, strings.Join(p, "/"))
	return 500, obj{"message": "unknown route"}
}

// changeEvent and removeEvent change a Discord event and tell the bot, whoever did it.
func (w *world) changeEvent(id string, body obj) {
	maps.Copy(w.native[id], body)
	ev := w.event(id)
	go w.client.EventManager.DispatchEvent(&events.GuildScheduledEventUpdate{GenericGuildScheduledEvent: ev})
}

func (w *world) removeEvent(id string) {
	ev := w.event(id)
	delete(w.native, id)
	go w.client.EventManager.DispatchEvent(&events.GuildScheduledEventDelete{GenericGuildScheduledEvent: ev})
}

func (w *world) event(id string) *events.GenericGuildScheduledEvent {
	ev := &events.GenericGuildScheduledEvent{GenericEvent: events.NewGenericEvent(w.client, 0, 0)}
	if err := json.Unmarshal(encode(w.native[id]), &ev.GuildScheduled); err != nil {
		w.t.Error(err)
	}
	return ev
}

func (p *person) json() obj {
	roles := make([]string, len(p.roles))
	for i, r := range p.roles {
		roles[i] = r.String()
	}
	return obj{"user": obj{"id": p.id, "username": p.name, "discriminator": "0", "bot": p.id == selfID}, "roles": roles, "joined_at": "2026-01-01T00:00:00Z",
		"permissions": fmt.Sprint(int64(p.perms)), "deaf": false, "mute": false, "flags": 0, "communication_disabled_until": p.quiet}
}

func (w *world) store(channel snowflake.ID, body obj, author snowflake.ID) obj {
	m := obj{"id": w.newID(), "channel_id": channel, "type": 0, "timestamp": time.Now().Format(time.RFC3339), "content": "",
		"author": w.people[author].json()["user"]}
	maps.Copy(m, body)
	w.messages = append(w.messages, m)
	return m
}

// ---- Discord's limits ----

func (w *world) limit(what, s string, most int) {
	w.t.Helper()
	if n := len([]rune(s)); n > most {
		w.t.Errorf("%s has %d characters, Discord allows %d: %.60q", what, n, most, s)
	}
}

func text(o obj, key string) string { s, _ := o[key].(string); return s }
func list(o obj, key string) []any  { l, _ := o[key].([]any); return l }

// unusable is an emoji the bot can't use, such as a deleted one.
const unusable = "<:gone:4040>"

func refusesEmoji(body obj) bool {
	return strings.Contains(string(encode(body["components"])), `"id":"4040"`)
}

func (w *world) checkMessage(m obj, create bool, files int) {
	w.t.Helper()
	w.limit("message", text(m, "content"), 2000)
	if create && text(m, "content") == "" && len(list(m, "embeds")) == 0 && m["poll"] == nil && files == 0 && len(list(m, "components")) == 0 {
		w.t.Errorf("empty message: %v", m)
	}
	total := 0
	for _, e := range list(m, "embeds") {
		e := e.(obj)
		footer, _ := e["footer"].(obj)
		author, _ := e["author"].(obj)
		for _, part := range []struct {
			what, s string
			most    int
		}{{"embed title", text(e, "title"), 256}, {"embed description", text(e, "description"), 4096}, {"footer", text(footer, "text"), 2048}, {"embed author", text(author, "name"), 256}} {
			w.limit(part.what, part.s, part.most)
			total += len([]rune(part.s))
		}
		if len(list(e, "fields")) > 25 {
			w.t.Errorf("%d embed fields", len(list(e, "fields")))
		}
		for _, f := range list(e, "fields") {
			f := f.(obj)
			if text(f, "name") == "" || text(f, "value") == "" {
				w.t.Errorf("embed field without a name or value: %v", f)
			}
			w.limit("field name", text(f, "name"), 256)
			w.limit("field "+text(f, "name"), text(f, "value"), 1024)
			total += len([]rune(text(f, "name") + text(f, "value")))
		}
	}
	if total > 6000 || len(list(m, "embeds")) > 10 {
		w.t.Errorf("embeds are too big: %d characters", total)
	}
	if poll, ok := m["poll"].(obj); ok {
		w.limit("poll question", text(poll["question"].(obj), "text"), 300)
		for _, a := range list(poll, "answers") {
			w.limit("poll answer", text(a.(obj)["poll_media"].(obj), "text"), 55)
		}
	}
	if len(list(m, "components")) > 5 {
		w.t.Errorf("%d rows of components", len(list(m, "components")))
	}
	seen := map[string]bool{}
	for _, row := range list(m, "components") {
		if n := len(list(row.(obj), "components")); n < 1 || n > 5 {
			w.t.Errorf("a row with %d components", n)
		}
		for _, c := range list(row.(obj), "components") {
			w.checkControl(c.(obj), seen)
		}
	}
}

func (w *world) checkControl(c obj, seen map[string]bool) {
	w.t.Helper()
	cid := text(c, "custom_id")
	w.limit("custom ID", cid, 100)
	if c["url"] == nil && (cid == "" || seen[cid]) {
		w.t.Errorf("custom ID %q is empty or used twice", cid)
	}
	seen[cid] = true
	w.limit("button label", text(c, "label"), 80)
	w.limit("placeholder", text(c, "placeholder"), 150)
	if c["type"] == float64(3) {
		if n := len(list(c, "options")); n < 1 || n > 25 {
			w.t.Errorf("a menu with %d options", n)
		}
		for _, o := range list(c, "options") {
			w.limit("menu option", text(o.(obj), "label"), 100)
			w.limit("menu option description", text(o.(obj), "description"), 100)
		}
	}
}

// ---- interactions ----

// send hands the bot an interaction and returns how its handler ended.
func (w *world) send(who *person, channel snowflake.ID, typ int, data obj, message obj) error {
	w.t.Helper()
	w.mu.Lock()
	ch := w.channels[channel]
	in := obj{"id": w.newID(), "application_id": selfID, "type": typ, "token": "token", "version": 1, "data": data, "channel_id": channel,
		"channel": obj{"id": channel, "type": ch["type"], "name": ch["name"], "permissions": "0", "parent_id": ch["parent_id"]},
		"locale":  "en-US", "entitlements": []any{}, "authorizing_integration_owners": obj{}, "attachment_size_limit": 1000}
	if ch["type"] == 1 {
		in["user"], in["context"] = who.json()["user"], 1
	} else {
		in["guild_id"], in["guild"], in["guild_locale"], in["member"], in["context"] = guildID, obj{"id": guildID, "locale": "en-US", "features": []any{}}, "en-US", who.json(), 0
	}
	if message != nil {
		in["message"] = message
	}
	lacks := w.botLacks
	if w.noEvents {
		lacks |= discord.PermissionManageEvents | discord.PermissionCreateEvents
	}
	in["app_permissions"] = fmt.Sprint(int64(discord.PermissionsAll &^ lacks))
	raw := encode(in)
	w.replied, w.modal, w.choices, w.errors, w.asked = false, nil, nil, 0, len(w.calls)
	w.mu.Unlock()

	parsed, err := discord.UnmarshalInteraction(raw)
	if err != nil {
		w.t.Fatalf("interaction: %v\n%s", err, raw)
	}
	w.client.EventManager.DispatchEvent(&events.InteractionCreate{GenericEvent: events.NewGenericEvent(w.client, 0, 0), Interaction: parsed,
		Respond: func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.replied {
				return &rest.Error{Message: "already acknowledged"}
			}
			var body obj
			if data != nil {
				body = plain(data)
			}
			if refusesEmoji(body) {
				return &rest.Error{Response: &http.Response{StatusCode: 400}, Code: 50035, Message: "Invalid Form Body"}
			}
			w.replied = true
			// Lookups don't count, nor does anything while music plays: those can be from the background.
			made := slices.DeleteFunc(slices.Clone(w.calls[w.asked:]), func(c string) bool { return strings.HasPrefix(c, "GET ") })
			if len(made) > slowCalls && !w.playing {
				w.t.Errorf("%d calls before answering %v, Discord gives up after 3 seconds: %v", len(made), in["data"], made)
			}
			if message != nil && !w.playing && slices.ContainsFunc(made, func(c string) bool {
				return strings.HasPrefix(c, "PATCH channels/") && strings.Contains(c, "/messages/")
			}) {
				w.t.Errorf("a button edits a message before answering. Discord delays those edits when many people click: %v", made)
			}
			w.respond(kind, body, channel, message)
			if kind == discord.InteractionResponseTypeAutocompleteResult || strings.Contains(string(encode(body)), `"title":"Couldn't `) {
				w.errors++
			}
			return nil
		}})
	select {
	case err = <-w.done:
	case <-time.After(20 * time.Second):
		w.t.Fatalf("no answer to %v", data)
	}
	if err != nil {
		w.eventually(fmt.Sprintf("the user is told about %q", err), func() bool {
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.errors > 0
		})
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err == nil && !w.replied {
		w.t.Errorf("the bot never answered %v, Discord shows \"The application did not respond\"", data)
	}
	return err
}

func (w *world) respond(kind discord.InteractionResponseType, body obj, channel snowflake.ID, message obj) {
	switch kind {
	case discord.InteractionResponseTypeCreateMessage:
		w.checkMessage(body, true, 0)
		w.original = w.store(channel, body, selfID)
		w.original["response"] = true
		w.last = w.original
	case discord.InteractionResponseTypeDeferredCreateMessage:
		if body == nil {
			body = obj{}
		}
		w.original = w.store(channel, body, selfID)
		w.original["response"] = true
		w.last = w.original
	case discord.InteractionResponseTypeUpdateMessage:
		w.checkMessage(body, false, 0)
		maps.Copy(message, body)
	case discord.InteractionResponseTypeDeferredUpdateMessage:
		w.original = message
	case discord.InteractionResponseTypeAutocompleteResult:
		w.choices = list(body, "choices")
		if len(w.choices) > 25 {
			w.t.Errorf("%d autocomplete choices", len(w.choices))
		}
		for _, c := range w.choices {
			w.limit("choice", text(c.(obj), "name"), 100)
		}
	case discord.InteractionResponseTypeModal:
		w.modal = body
		w.limit("form title", text(body, "title"), 45)
		if n := len(list(body, "components")); n < 1 || n > 5 {
			w.t.Errorf("a form with %d fields", n)
		}
		for _, l := range list(body, "components") {
			w.limit("form label", text(l.(obj), "label"), 45)
			w.limit("form description", text(l.(obj), "description"), 100)
			w.limit("form placeholder", text(l.(obj)["component"].(obj), "placeholder"), 100)
		}
	default:
		w.t.Errorf("unexpected response type %v", kind)
	}
}

// options builds the data of a command, checking the values against its definition as Discord does.
func (w *world) options(path string, values obj, focused string) obj {
	w.t.Helper()
	defs, ok := w.command[path]
	if !ok {
		w.t.Fatalf("no command %s", path)
	}
	resolved := obj{"users": obj{}, "members": obj{}, "roles": obj{}, "channels": obj{}}
	var opts []any
	left := maps.Clone(values)
	for _, d := range defs {
		name := d.OptionName()
		v, given := left[name]
		delete(left, name)
		def := plain(d)
		if !given {
			if def["required"] == true && focused == "" {
				w.t.Fatalf("%s needs %s", path, name)
			}
			continue
		}
		switch d.Type() {
		case discord.ApplicationCommandOptionTypeUser:
			p := v.(*person)
			v = p.id.String()
			resolved["users"].(obj)[v.(string)] = p.json()["user"]
			if w.people[p.id] != nil {
				resolved["members"].(obj)[v.(string)] = p.json()
			}
		case discord.ApplicationCommandOptionTypeRole:
			role, ok := w.client.Caches.Role(guildID, v.(snowflake.ID))
			if !ok {
				w.t.Fatalf("no role %v", v)
			}
			v = role.ID.String()
			resolved["roles"].(obj)[v.(string)] = role
		case discord.ApplicationCommandOptionTypeChannel:
			ch, perms := w.channels[v.(snowflake.ID)], discord.PermissionsAll
			if v == support { // the bot can post there, whoever asks can't
				perms = 0
			}
			v = v.(snowflake.ID).String()
			resolved["channels"].(obj)[v.(string)] = obj{"id": v, "type": ch["type"], "name": ch["name"], "permissions": fmt.Sprint(int64(perms))}
		}
		opts = append(opts, obj{"name": name, "type": d.Type(), "value": v, "focused": name == focused})
	}
	if len(left) > 0 {
		w.t.Fatalf("%s has no options %v", path, left)
	}
	words := strings.Fields(strings.TrimPrefix(path, "/"))
	if len(words) > 1 {
		opts = []any{obj{"name": words[1], "type": 1, "options": opts}}
	}
	return obj{"id": "1", "name": words[0], "type": 1, "options": opts, "resolved": resolved}
}

func (w *world) run(who *person, channel snowflake.ID, path string, values obj) error {
	w.t.Helper()
	w.ran[path] = true
	return w.send(who, channel, 2, w.options(path, values, ""), nil)
}

// ok runs a command that must work, and returns the answer as text.
func (w *world) ok(who *person, path string, values obj) string {
	w.t.Helper()
	return w.okIn(who, general, path, values)
}

func (w *world) okIn(who *person, channel snowflake.ID, path string, values obj) string {
	w.t.Helper()
	if err := w.run(who, channel, path, values); err != nil {
		w.t.Errorf("%s %v: %v", path, values, err)
	}
	return w.answer()
}

// refused runs something that must be turned down with an explanation containing want.
func (w *world) refused(err error, want string) {
	w.t.Helper()
	if err == nil {
		w.t.Errorf("allowed, want an error about %q", want)
		return
	}
	if ex := app.Explain(err); ex.Internal || !strings.Contains(ex.Message, want) {
		w.t.Errorf("error %q (internal: %v), want %q", ex.Message, ex.Internal, want)
	}
}

// answer is the latest interaction response.
func (w *world) answer() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(encode(w.last))
}

func (w *world) complete(who *person, path, option string, typed any) []any {
	w.t.Helper()
	if err := w.send(who, general, 4, w.options(path, obj{option: typed}, option), nil); err != nil {
		w.t.Errorf("autocomplete %s: %v", path, err)
	}
	return w.choices
}

// control finds the latest message with a button or menu whose label or custom ID contains want.
func (w *world) control(want string) (message, control obj) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, m := range slices.Backward(w.messages) {
		for _, row := range list(m, "components") {
			for _, c := range list(row.(obj), "components") {
				if c := c.(obj); strings.Contains(text(c, "label"), want) || strings.Contains(text(c, "custom_id"), want) {
					return m, c
				}
			}
		}
	}
	return nil, nil
}

func (w *world) click(who *person, label string, values ...string) error {
	w.t.Helper()
	m, c := w.control(label)
	if c == nil {
		w.t.Fatalf("no button %q", label)
	}
	if c["disabled"] == true {
		w.t.Fatalf("button %q is disabled", label)
	}
	data := obj{"custom_id": c["custom_id"], "component_type": c["type"]}
	if c["type"] == float64(3) {
		data["values"] = values
	}
	w.mu.Lock()
	channel := m["channel_id"].(snowflake.ID)
	w.mu.Unlock()
	return w.send(who, channel, 3, data, m)
}

func (w *world) clickOK(who *person, label string, values ...string) string {
	w.t.Helper()
	if err := w.click(who, label, values...); err != nil {
		w.t.Errorf("button %q: %v", label, err)
	}
	return w.answer()
}

// without runs do while Discord refuses requests containing call, which the bot has to log.
func (w *world) without(call string, do func() string) string {
	w.t.Helper()
	set := func(call string, logs []string) (before []string) {
		w.mu.Lock()
		defer w.mu.Unlock()
		before, w.forbid, w.logs = w.logs, call, logs
		return before
	}
	earlier := set(call, nil)
	answer := do()
	if len(set("", earlier)) == 0 {
		w.t.Errorf("nothing logged when %q failed", call)
	}
	return answer
}

// full runs do while the database refuses these writes ("INSERT ON jobs"), as it does on a full disk.
func (w *world) full(do func(), writes ...string) {
	w.t.Helper()
	exec := func(query string) {
		if _, err := w.app.DB.Exec(query); err != nil {
			w.t.Fatal(err)
		}
	}
	for i, write := range writes {
		exec(fmt.Sprintf(`CREATE TRIGGER full_%d BEFORE %s BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`, i, write))
	}
	w.mu.Lock()
	earlier := w.logs
	w.mu.Unlock()
	do()
	w.mu.Lock()
	w.logs = earlier // the failures are expected
	w.mu.Unlock()
	for i := range writes {
		exec(fmt.Sprintf(`DROP TRIGGER full_%d`, i))
	}
}

// submit fills in the form that is open.
func (w *world) submit(who *person, values obj) error {
	w.t.Helper()
	if w.modal == nil {
		w.t.Fatal("no form is open")
	}
	var fields []any
	for _, l := range list(w.modal, "components") {
		c := l.(obj)["component"].(obj)
		f := obj{"type": c["type"], "custom_id": c["custom_id"], "id": 1}
		if v := values[text(c, "custom_id")]; c["type"] == float64(3) {
			f["values"] = []any{v}
		} else {
			f["value"] = v
		}
		fields = append(fields, obj{"type": 18, "id": 1, "component": f})
	}
	return w.send(who, general, 5, obj{"custom_id": w.modal["custom_id"], "components": fields}, nil)
}

// ---- time and looking around ----

// due makes the scheduled jobs whose type or key matches run now.
func (w *world) due(match string) {
	w.t.Helper()
	res, err := w.app.DB.Exec(`UPDATE jobs SET run_at = 0 WHERE type LIKE ?1 OR key LIKE ?1`, match)
	if err != nil {
		w.t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		w.t.Errorf("nothing scheduled for %q", match)
	}
	w.app.Scheduler.RunDue(context.Background())
}

// sent returns every message so far.
func (w *world) sent() []obj {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.messages)
}

func (w *world) inChannel(channel snowflake.ID) []obj {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []obj
	for _, m := range w.messages {
		if m["channel_id"] == channel && m["response"] != true {
			out = append(out, maps.Clone(m))
		}
	}
	return out
}

func (w *world) eventually(what string, ok func() bool) {
	w.t.Helper()
	for range 400 {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	w.t.Errorf("never happened: %s", what)
}

func (w *world) posted(channel snowflake.ID, want string) {
	w.t.Helper()
	w.eventually(fmt.Sprintf("a message with %q", want), func() bool {
		return slices.ContainsFunc(w.inChannel(channel), func(m obj) bool { return strings.Contains(string(encode(m)), want) })
	})
}

func (w *world) called(want string) {
	w.t.Helper()
	w.eventually("a call to "+want, func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return slices.Contains(w.calls, want)
	})
}

func (w *world) says(got, want string) {
	w.t.Helper()
	if !strings.Contains(got, want) {
		w.t.Errorf("answer %.600s\nwant it to contain %q", got, want)
	}
}
