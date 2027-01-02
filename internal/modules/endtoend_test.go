package modules

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/guildcfg"
	botevents "github.com/Y4dd/jester/internal/modules/events"
	"github.com/Y4dd/jester/internal/modules/moderation"
	"github.com/Y4dd/jester/internal/modules/music"
)

const basic = discord.PermissionViewChannel | discord.PermissionSendMessages | discord.PermissionReadMessageHistory

var (
	owner  = &person{id: 11, name: "olive", perms: discord.PermissionsAll}
	member = &person{id: 12, name: "max", perms: basic}
	other  = &person{id: 13, name: "kit", perms: basic}
	gone   = &person{id: 14, name: "gone"} // not in the server
)

// TestEndToEnd works through docs/TESTING.md: every command, button, menu, form and timer, as real interactions.
func TestEndToEnd(t *testing.T) {
	w := newWorld(t)
	for _, part := range []struct {
		name string
		run  func(*world)
	}{
		{"setup", testSetup}, {"config", testConfig}, {"moderation", testModeration}, {"automod", testAutomod}, {"onboarding", testOnboarding},
		{"roles", testRoles}, {"leveling", testLeveling}, {"events", testEvents}, {"event changes", testEventChanges}, {"music", testMusic}, {"playlists", testPlaylists},
		{"starboard", testStarboard}, {"giveaways", testGiveaways}, {"giveaway outage", testGiveawayOutage}, {"reminders", testReminders}, {"tickets", testTickets},
		{"birthdays", testBirthdays}, {"rest", testRest},
	} {
		t.Run(part.name, func(t *testing.T) {
			w.mu.Lock() // requests from the background use it too
			w.t = t
			w.mu.Unlock()
			part.run(w)
		})
	}
	w.t = t
	for path := range w.command {
		if !w.ran[path] {
			t.Errorf("%s was never tried", path)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, l := range w.logs {
		t.Errorf("unexpected log: %s", l)
	}
}

func (w *world) settings() guildcfg.Settings {
	w.t.Helper()
	s, err := w.app.Settings.Get(w.t.Context(), guildID)
	if err != nil {
		w.t.Fatal(err)
	}
	return s
}

func testSetup(w *world) {
	g, _ := w.client.Caches.Guild(guildID)
	w.client.EventManager.DispatchEvent(&events.GuildJoin{GenericGuild: &events.GenericGuild{GenericEvent: events.NewGenericEvent(w.client, 0, 0), GuildID: guildID}, Guild: g})
	w.posted(system, "/setup")

	if help := w.ok(member, "/help", nil); strings.Contains(help, "`/config`") || !strings.Contains(help, "`/play`") {
		w.t.Errorf("/help for a member: %s", help)
	}
	w.says(w.ok(owner, "/help", nil), "`/config`")

	w.ok(owner, "/timezone set", obj{"timezone": "Europe/London"})
	w.says(w.ok(owner, "/setup", nil), "#mod-log")
	w.refused(w.click(member, "recommended"), "Manage Server")
	// If the settings can't be saved, the channels it made don't stay behind.
	channels := len(w.channels)
	w.full(func() {
		if w.click(owner, "recommended") == nil {
			w.t.Error("setup finished without saving")
		}
	}, "INSERT ON guild_settings WHEN NEW.data LIKE '%mod_log_channel\":\"_%'")
	if n := len(w.channels); n != channels {
		w.t.Errorf("setup left %d channels behind", n-channels)
	}
	w.says(w.clickOK(owner, "recommended"), "Setup finished")
	s := w.settings()
	if s.Timezone != "Europe/London" || s.WelcomeChannel != system || s.BirthdayChannel != system || !s.LevelingEnabled || s.WarnTimeoutAt != 3 {
		w.t.Errorf("settings after setup: %+v", s)
	}
	for _, id := range []snowflake.ID{s.ModLogChannel, s.StarboardChannel} {
		ch := w.channels[id]
		if ch == nil {
			w.t.Fatalf("setup didn't create channel %d", id)
		}
		w.addChannel(ch) // Discord would announce it
	}
	w.says(w.ok(owner, "/setup", nil), "already set up")

	// Settings don't keep using a deleted channel or role.
	if _, err := w.app.Settings.Update(w.t.Context(), guildID, func(s *guildcfg.Settings) { s.DJRole = djRole }); err != nil {
		w.t.Fatal(err)
	}
	starboard, _ := w.client.Caches.Channel(s.StarboardChannel)
	w.client.Caches.RemoveChannel(s.StarboardChannel)
	w.client.EventManager.DispatchEvent(&events.GuildChannelDelete{GenericGuildChannel: &events.GenericGuildChannel{
		GenericEvent: events.NewGenericEvent(w.client, 0, 0), GuildID: guildID, ChannelID: s.StarboardChannel, Channel: starboard}})
	w.posted(s.ModLogChannel, "The starboard is off.")
	w.client.EventManager.DispatchEvent(&events.RoleDelete{GenericRole: &events.GenericRole{
		GenericEvent: events.NewGenericEvent(w.client, 0, 0), GuildID: guildID, RoleID: djRole, Role: discord.Role{ID: djRole, Name: "DJ"}}})
	w.posted(s.ModLogChannel, "Everyone can use music.")
	if got := w.settings(); got.StarboardChannel != 0 || got.DJRole != 0 || got.ModLogChannel != s.ModLogChannel {
		w.t.Errorf("settings after deleting the starboard and the DJ role: %+v", got)
	}

	// The same for what was deleted while the bot was offline, but not for a channel it just can't see.
	ready := func() {
		w.client.EventManager.DispatchEvent(&events.GuildReady{GenericGuild: &events.GenericGuild{GenericEvent: events.NewGenericEvent(w.client, 0, 0), GuildID: guildID}, Guild: g})
	}
	if _, err := w.app.Settings.Update(w.t.Context(), guildID, func(s *guildcfg.Settings) {
		s.TicketLogChannel, s.StarboardChannel, s.AutoRoles = staffRoom, 404, []snowflake.ID{405, red}
	}); err != nil {
		w.t.Fatal(err)
	}
	staff, _ := w.client.Caches.Channel(staffRoom)
	w.client.Caches.RemoveChannel(staffRoom)
	ready()
	w.posted(s.ModLogChannel, "deleted while I was offline")
	if got := w.settings(); got.StarboardChannel != 0 || !slices.Equal(got.AutoRoles, []snowflake.ID{red}) || got.TicketLogChannel != staffRoom || got.WelcomeChannel != system {
		w.t.Errorf("settings after coming back online: %+v", got)
	}
	w.client.Caches.AddChannel(staff)
	if _, err := w.app.Settings.Update(w.t.Context(), guildID, func(s *guildcfg.Settings) { s.TicketLogChannel, s.AutoRoles = 0, nil }); err != nil {
		w.t.Fatal(err)
	}
	w.client.Caches.RemoveChannel(s.ModLogChannel)
	w.mu.Lock()
	delete(w.channels, s.ModLogChannel)
	w.mu.Unlock()
	ready()
	w.eventually("the deleted mod log to be forgotten", func() bool { return w.settings().ModLogChannel == 0 })
	offer := w.ok(owner, "/setup", nil)
	w.says(offer, "#mod-log")
	w.says(offer, "#starboard")
}

func testConfig(w *world) {
	w.ok(owner, "/config modlog", obj{"channel": modLog})
	w.ok(owner, "/config starboard", obj{"channel": board, "threshold": 2})
	w.ok(owner, "/config timezone", obj{"timezone": "UTC"})
	w.refused(w.run(owner, general, "/config timezone", obj{"timezone": "Mars/Olympus"}), "nknown timezone")
	w.ok(owner, "/config welcome", obj{"channel": system, "message": strings.Repeat("x", 1400) + "{user}", "goodbye": "Bye {username}"})
	w.ok(owner, "/config welcome", obj{"channel": system})
	if s := w.settings(); s.GoodbyeMessage != "Bye {username}" {
		w.t.Errorf("changing the channel lost the goodbye message: %+v", s)
	}
	w.ok(owner, "/config welcome", obj{"message": "Hey {user}"})
	w.ok(owner, "/config leveling", obj{"enabled": true})
	w.ok(owner, "/config level-reward", obj{"level": 1, "role": reward})
	w.ok(owner, "/config tickets", obj{"support_role": supportRole, "log_channel": modLog})
	w.ok(owner, "/config birthdays", obj{"channel": system, "role": blue})
	w.ok(owner, "/config verify", obj{"role": verified})
	w.refused(w.run(owner, general, "/config verify", obj{"role": above}), "above my highest role")
	w.ok(owner, "/config autorole", obj{"role": red})
	w.refused(w.run(owner, general, "/config warn-escalation", obj{"timeout_at": 3, "timeout_minutes": 1, "ban_at": 2}), "")
	w.ok(owner, "/config warn-escalation", obj{"timeout_at": 2, "timeout_minutes": 1, "ban_at": 4})
	w.ok(owner, "/config dj", obj{"role": djRole})
	view := w.ok(owner, "/config view", nil)
	w.says(view, djRole.String())
	w.says(w.ok(member, "/timezone show", nil), "UTC")
	if len(w.complete(member, "/timezone set", "timezone", "new york")) == 0 {
		w.t.Error("no timezone suggestions")
	}
	w.ok(member, "/timezone set", obj{"timezone": "America/New_York"})
	w.ok(member, "/timezone show", nil)
	w.ok(member, "/timezone clear", nil)
}

func testModeration(w *world) {
	warn := func() string { return w.ok(owner, "/warn", obj{"user": member, "reason": "spam"}) }
	w.says(warn(), "1 active warning")
	w.posted(modLog, "spam")
	w.says(warn(), "Escalated: timed out")
	w.says(w.ok(owner, "/case history", obj{"user": member}), "2 active warnings")
	w.says(string(encode(w.sent())), "You have been timed out for") // the automatic punishment is announced to them
	warned := &person{id: member.id, name: member.name, perms: owner.perms}
	w.refused(w.run(warned, general, "/case revoke", obj{"case": 1}), "your own record")
	w.refused(w.run(warned, general, "/case clear", obj{"user": member}), "your own record")
	w.refused(w.run(warned, general, "/case reason", obj{"case": 1, "reason": "nothing"}), "your own record")
	w.ok(owner, "/case revoke", obj{"case": 1})
	w.posted(modLog, "revoked warning #1")
	w.refused(w.run(owner, general, "/case revoke", obj{"case": 1}), "already revoked")
	w.refused(w.run(owner, general, "/case revoke", obj{"case": 3}), "warning") // the automatic timeout
	w.ok(owner, "/case reason", obj{"case": 2, "reason": "updated"})
	w.posted(modLog, "Now: updated")
	w.says(w.ok(owner, "/case show", obj{"case": 2}), "updated")
	w.refused(w.run(owner, general, "/case show", obj{"case": 999}), "not found")
	w.says(w.ok(owner, "/case clear", obj{"user": member}), "Revoked 1 warning ")
	w.posted(modLog, "revoked 1 warning of")
	tomorrow := time.Now().Add(24 * time.Hour)
	member.quiet = &tomorrow // by a moderator, for longer than the automatic timeout
	warn()
	w.says(warn(), "Already timed out until")
	member.quiet = nil
	w.ok(owner, "/case clear", obj{"user": member})
	banAt := func(n int) (old int) {
		if _, err := w.app.Settings.Update(w.t.Context(), guildID, func(s *guildcfg.Settings) { old, s.WarnBanAt = s.WarnBanAt, n }); err != nil {
			w.t.Fatal(err)
		}
		return old
	}
	old := banAt(1)
	w.botLacks = discord.PermissionBanMembers
	w.says(warn(), "I need the **Ban Members** permission")
	w.botLacks = 0
	if strings.Contains(string(encode(w.sent())), "You have been banned") {
		w.t.Error("someone was told about an automatic ban that didn't happen")
	}
	w.says(warn(), "Escalated: banned")
	w.says(string(encode(w.sent())), "You have been banned: Automatic")
	banAt(old)
	w.ok(owner, "/unban", obj{"user_id": member.id.String()})
	w.ok(owner, "/case clear", obj{"user": member})

	w.refused(w.run(owner, general, "/warn", obj{"user": owner, "reason": "x"}), "yourself")
	w.refused(w.run(owner, general, "/kick", obj{"user": w.people[selfID]}), "myself")
	member.roles = []snowflake.ID{above}
	w.cacheMember(member)
	w.refused(w.run(owner, general, "/kick", obj{"user": member}), "role")
	member.roles = nil
	w.cacheMember(member)
	w.refused(w.run(other, general, "/kick", obj{"user": owner}), "owner")
	w.botLacks = discord.PermissionKickMembers | discord.PermissionBanMembers
	w.refused(w.run(owner, general, "/kick", obj{"user": member, "reason": "not yet"}), "Kick Members")
	w.refused(w.run(owner, general, "/ban", obj{"user": member, "reason": "not yet"}), "Ban Members")
	w.botLacks = 0
	for command, call := range map[string]string{"/kick": "DELETE guilds/1000/members/12", "/ban": "PUT guilds/1000/bans/12"} {
		w.mu.Lock()
		w.forbid = call
		w.mu.Unlock()
		if w.run(owner, general, command, obj{"user": member, "reason": "not yet"}) == nil {
			w.t.Errorf("%s worked although Discord refused it", command)
		}
		w.mu.Lock()
		w.forbid = ""
		w.mu.Unlock()
	}
	if strings.Contains(string(encode(w.sent())), "not yet") {
		w.t.Error("someone was told about a kick or ban that didn't happen")
	}
	w.ok(owner, "/kick", obj{"user": member, "reason": "out"})

	w.ok(owner, "/timeout", obj{"user": member, "duration": "2m"})
	w.refused(w.run(owner, general, "/timeout", obj{"user": member, "duration": "30d"}), "28 days")
	w.refused(w.run(owner, general, "/timeout", obj{"user": member, "duration": "abc"}), "nvalid duration")
	w.refused(w.run(owner, general, "/untimeout", obj{"user": member}), "isn't timed out")

	w.ok(owner, "/ban", obj{"user": member, "duration": "2m", "delete_messages": 3600})
	w.due("moderation.unban")
	if w.banned[member.id] {
		w.t.Error("the temporary ban never ended")
	}
	w.posted(modLog, "Temporary ban expired")

	// The bot can't lift a temporary ban until long after the scheduler gave up. It does so after a restart,
	// but not if they have been banned for good in the meantime.
	for _, permanent := range []bool{false, true} {
		w.ok(owner, "/ban", obj{"user": member, "duration": "2m"})
		w.mu.Lock()
		w.noUnban = true
		w.mu.Unlock()
		w.due("moderation.unban")
		w.posted(modLog, "Temporary ban not lifted")
		if permanent { // recorded without cancelling the job, as older versions could leave it
			if err := moderation.NewCaseStore(w.app.DB).Create(w.t.Context(), &moderation.Case{GuildID: guildID, Action: moderation.ActionBan,
				TargetID: member.id, ModeratorID: owner.id}); err != nil {
				w.t.Fatal(err)
			}
		}
		if _, err := w.app.DB.Exec(`UPDATE jobs SET status = 'failed', run_at = 0 WHERE type = 'moderation.unban'`); err != nil {
			w.t.Fatal(err)
		}
		w.mu.Lock()
		w.noUnban, w.logs = false, nil // the scheduler's warning is expected
		w.mu.Unlock()
		if err := w.app.Scheduler.Recover(w.t.Context()); err != nil {
			w.t.Error(err)
		}
		w.app.Scheduler.RunDue(w.t.Context())
		if w.banned[member.id] != permanent {
			w.t.Errorf("still banned after a restart: %v, want %v", w.banned[member.id], permanent)
		}
	}
	w.ok(owner, "/unban", obj{"user_id": member.id.String()})

	// Unbanned and banned again by hand in Discord: the old temporary ban's timer doesn't end the new ban.
	w.ok(owner, "/ban", obj{"user": member, "duration": "2m"})
	w.client.EventManager.DispatchEvent(&events.GuildUnban{User: discord.User{ID: member.id},
		GenericGuild: &events.GenericGuild{GenericEvent: events.NewGenericEvent(w.client, 0, 0), GuildID: guildID}})
	w.eventually("the unban timer to be cancelled", func() bool {
		var n int
		err := w.app.DB.QueryRow(`SELECT COUNT(*) FROM jobs WHERE type = 'moderation.unban'`).Scan(&n)
		return err == nil && n == 0
	})
	w.ok(owner, "/unban", obj{"user_id": member.id.String()})
	// The disk is full: what happened in Discord can't be saved, but the moderator hears that it did happen.
	w.full(func() {
		w.says(w.ok(owner, "/kick", obj{"user": member}), "Kicked <@12>.\\n⚠️ I couldn't save this as a case")
		banned := w.ok(owner, "/ban", obj{"user": gone, "duration": "2m"})
		w.says(banned, "Banned for 2m")
		w.says(banned, "I won't lift it")
		w.ok(owner, "/lock", nil)
		w.says(w.ok(owner, "/unlock", nil), "Channel unlocked")
	}, "INSERT ON mod_cases", "INSERT ON jobs", "DELETE ON channel_locks")
	w.ok(owner, "/ban", obj{"user": gone})
	w.ok(owner, "/unban", obj{"user_id": gone.id.String()})
	w.refused(w.run(owner, general, "/unban", obj{"user_id": gone.id.String()}), "isn't banned")
	w.refused(w.run(owner, general, "/unban", obj{"user_id": "hello"}), "valid user ID")

	for i := range 6 {
		w.store(general, obj{"content": fmt.Sprint("m", i)}, []snowflake.ID{member.id, other.id}[i%2])
	}
	for range 150 { // theirs are further back than one page of messages
		w.store(general, obj{"content": "chatter"}, other.id)
	}
	w.ok(owner, "/purge", obj{"amount": 50, "user": member})
	for _, m := range w.inChannel(general) {
		if a, _ := m["author"].(obj); a["id"] == member.id {
			w.t.Error("a purged message is still there")
		}
	}
	w.mu.Lock()
	w.store(general, obj{"content": "the rules", "pinned": true}, other.id)
	w.mu.Unlock()
	w.says(w.ok(owner, "/purge", obj{"amount": 10}), "Kept 1 pinned")
	w.posted(general, "the rules")
	w.ok(owner, "/purge", obj{"amount": 1})
	w.ok(owner, "/slowmode", obj{"interval": "10s"})
	w.ok(owner, "/slowmode", obj{"interval": "off"})

	everyone := func() (allow, deny discord.Permissions) {
		ch, _ := w.client.Caches.Channel(general)
		ow, _ := ch.PermissionOverwrites().Role(guildID)
		return ow.Allow, ow.Deny
	}
	w.refused(w.run(owner, general, "/unlock", nil), "isn't locked")
	// Unlocking puts back what was there: here nobody may write, but everybody may open threads.
	w.mu.Lock()
	w.channels[general]["permission_overwrites"] = []any{obj{"id": guildID, "type": 0,
		"allow": fmt.Sprint(int64(discord.PermissionCreatePublicThreads)), "deny": fmt.Sprint(int64(discord.PermissionSendMessages | discord.PermissionAddReactions))}}
	w.addChannel(w.channels[general])
	w.mu.Unlock()
	allow, deny := everyone()
	w.ok(owner, "/lock", obj{"reason": "raid"})
	if a, d := everyone(); a != 0 || !d.Has(discord.PermissionSendMessages, discord.PermissionCreatePublicThreads, discord.PermissionAddReactions) {
		w.t.Errorf("locked: allow %v, deny %v", a, d)
	}
	w.refused(w.run(owner, general, "/lock", nil), "already can't")
	w.ok(owner, "/unlock", nil)
	if a, d := everyone(); a != allow || d != deny {
		w.t.Errorf("unlocked: allow %v, deny %v, want %v and %v", a, d, allow, deny)
	}
}

func (w *world) joins(p *person) {
	g := events.GenericGuildMember{GenericEvent: events.NewGenericEvent(w.client, 0, 0), GuildID: guildID,
		Member: discord.Member{GuildID: guildID, User: discord.User{ID: p.id, Username: p.name}}}
	w.client.EventManager.DispatchEvent(&events.GuildMemberJoin{GenericGuildMember: &g})
}

func testOnboarding(w *world) {
	w.ok(owner, "/welcome-test", nil)
	w.posted(system, "Hey <@11>")
	w.joins(member)
	w.posted(system, "Hey <@12>")
	w.called(fmt.Sprintf("PUT guilds/%d/members/%d/roles/%d", guildID, member.id, red))

	// Someone who has yet to accept the rules is welcomed, but gets no roles until they have.
	g := events.GenericGuildMember{GenericEvent: events.NewGenericEvent(w.client, 0, 0), GuildID: guildID,
		Member: discord.Member{GuildID: guildID, Pending: true, User: discord.User{ID: other.id, Username: other.name}}}
	accepted := g
	accepted.Member.Pending = false
	put := fmt.Sprintf("PUT guilds/%d/members/%d/roles/%d", guildID, other.id, red)
	w.client.EventManager.DispatchEvent(&events.GuildMemberJoin{GenericGuildMember: &g})
	w.posted(system, "Hey <@13>")
	time.Sleep(50 * time.Millisecond)
	w.mu.Lock()
	early := slices.Contains(w.calls, put)
	w.mu.Unlock()
	if early {
		w.t.Error("an auto role was given before the rules were accepted")
	}
	w.client.EventManager.DispatchEvent(&events.GuildMemberUpdate{GenericGuildMember: &accepted, OldMember: g.Member})
	w.called(put)

	w.client.EventManager.DispatchEvent(&events.GuildMemberLeave{GenericEvent: events.NewGenericEvent(w.client, 0, 0), GuildID: guildID,
		User: discord.User{ID: 12, Username: "max"}})
	w.posted(system, "Bye max")
	testMemberLog(w)
	testMissedJoins(w)

	w.ok(owner, "/verify-panel", obj{"message": "Click"})
	w.says(w.clickOK(member, "Verify"), "verified")
	if !slices.Contains(member.roles, verified) {
		w.t.Error("no verified role")
	}
	w.says(w.clickOK(member, "Verify"), "already verified")
	w.ok(owner, "/config verify", nil)
	w.refused(w.click(member, "Verify"), "isn't configured")
}

// The join and leave log is off until a channel is set, and works without welcome messages.
func testMemberLog(w *world) {
	logged := func(what string) bool { return strings.Contains(string(encode(w.inChannel(modLog))), what) }
	if logged("Account created") || logged(`"Left"`) {
		w.t.Error("joins or leaves were logged without being asked to")
	}
	leave := func() {
		joined := time.Unix(1600000000, 0)
		w.client.EventManager.DispatchEvent(&events.GuildMemberLeave{GenericEvent: events.NewGenericEvent(w.client, 0, 0), GuildID: guildID,
			User: discord.User{ID: 12, Username: "max"}, Member: discord.Member{JoinedAt: &joined, RoleIDs: []snowflake.ID{blue}}})
	}
	w.ok(owner, "/config welcome", nil)
	w.says(w.ok(owner, "/config memberlog", obj{"channel": modLog}), "Join and leave log: <#")
	w.joins(member)
	w.posted(modLog, "Account created")
	leave()
	w.posted(modLog, "<t:1600000000:R>")
	w.posted(modLog, discord.RoleMention(blue))
	w.client.EventManager.DispatchEvent(&events.GuildMemberLeave{GenericEvent: events.NewGenericEvent(w.client, 0, 0), GuildID: guildID,
		User: discord.User{ID: 14, Username: "stranger"}}) // wasn't cached
	w.posted(modLog, "stranger")

	w.noPost = true // the channel can't be posted in any more
	leave()
	w.eventually("the failure to be logged", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return slices.ContainsFunc(w.logs, func(l string) bool { return strings.Contains(l, "member log failed") })
	})
	w.mu.Lock()
	w.noPost, w.logs = false, nil
	w.mu.Unlock()

	w.ok(owner, "/config memberlog", nil)
	leave()
	time.Sleep(50 * time.Millisecond)
	w.mu.Lock()
	if len(w.logs) > 0 { // Discord refuses a message to no channel
		w.t.Errorf("a leave was logged after turning that off: %v", w.logs)
	}
	w.mu.Unlock()
	w.ok(owner, "/config welcome", obj{"channel": system})
}

// Who joined while the bot was offline gets their roles when it is back, and nobody else does.
func testMissedJoins(w *world) {
	const last = 1005 // more than Discord lists at once
	until := time.Now().Add(-time.Hour)
	joined := func(id int, at time.Time, pending bool) {
		w.roster[id-1]["joined_at"], w.roster[id-1]["pending"] = at.Format(time.RFC3339Nano), pending
	}
	w.mu.Lock()
	for id := range last {
		w.roster = append(w.roster, obj{"user": obj{"id": fmt.Sprint(id + 1), "username": "x"}, "roles": []any{}})
		joined(id+1, until.Add(-time.Hour), false)
	}
	joined(1001, until.Add(time.Minute), false)
	joined(1002, until.Add(time.Minute), true)
	joined(1003, until, false) // handled last, before the bot went offline
	joined(last, until.Add(time.Minute), false)
	w.mu.Unlock()
	defer func() { w.mu.Lock(); w.roster = nil; w.mu.Unlock() }()

	guild := events.GenericGuild{GenericEvent: events.NewGenericEvent(w.client, 0, 0), GuildID: guildID}
	put := func(id int) string { return fmt.Sprintf("PUT guilds/%d/members/%d/roles/%d", guildID, id, red) }
	given := func() (n int) {
		w.mu.Lock()
		defer w.mu.Unlock()
		for id := range last {
			if slices.Contains(w.calls, put(id+1)) && id+1 != int(member.id) && id+1 != int(other.id) {
				n++
			}
		}
		return n
	}
	handled := func(want int64) {
		w.t.Helper()
		w.eventually("joins handled until then", func() bool {
			var got int64
			_ = w.app.DB.QueryRow(`SELECT until FROM joins_handled WHERE guild_id = ?`, guildID).Scan(&got)
			return got >= want
		})
	}
	forget := func() {
		if _, err := w.app.DB.Exec(`DELETE FROM joins_handled`); err != nil {
			w.t.Fatal(err)
		}
	}

	// The first time, there is nothing to compare with. The same goes for a server that adds the bot.
	for _, e := range []bot.Event{&events.GuildReady{GenericGuild: &guild}, &events.GuildJoin{GenericGuild: &guild}} {
		forget()
		start := time.Now().Unix()
		w.client.EventManager.DispatchEvent(e)
		handled(start)
	}
	if n := given(); n != 0 {
		w.t.Errorf("%d members who were already there got the role", n)
	}

	forget()
	g := events.GenericGuildMember{GenericEvent: guild.GenericEvent, GuildID: guildID,
		Member: discord.Member{GuildID: guildID, JoinedAt: &until, User: discord.User{ID: 1003, Username: "x", Bot: true}}}
	w.client.EventManager.DispatchEvent(&events.GuildMemberJoin{GenericGuildMember: &g})
	handled(until.Unix())
	start := time.Now().Unix()
	w.client.EventManager.DispatchEvent(&events.GuildReady{GenericGuild: &guild})
	w.called(put(1001))
	w.called(put(last))
	handled(start) // not looked at again
	time.Sleep(50 * time.Millisecond)
	if n := given(); n != 2 {
		w.t.Errorf("%d members got the role, want the 2 who joined while the bot was offline", n)
	}
	if m, ok := w.client.Caches.Member(guildID, 1002); !ok || !m.Pending {
		w.t.Error("accepting the rules later won't be noticed")
	}
}

func testRoles(w *world) {
	member.roles = nil
	w.says(w.ok(owner, "/rolepanel create", obj{"title": "Colors", "style": "buttons"}), "#1")
	w.ok(owner, "/rolepanel add", obj{"panel": 1, "role": red, "emoji": "🔴"})
	w.ok(owner, "/rolepanel add", obj{"panel": 1, "role": blue})
	w.refused(w.run(owner, general, "/rolepanel add", obj{"panel": 1, "role": above}), "above my highest role")
	w.refused(w.run(owner, general, "/rolepanel add", obj{"panel": 1, "role": blue, "emoji": "blue"}), "emoji")
	w.says(w.clickOK(member, "Red"), "Gave you")
	w.says(w.clickOK(member, "Red"), "Removed")
	plain, _ := w.client.Caches.Role(guildID, red)
	staff := plain
	staff.Permissions = discord.PermissionBanMembers // given to the role after it was added to the panel
	w.client.Caches.AddRole(staff)
	w.refused(w.click(member, "Red"), "can't be self-assignable")
	w.client.Caches.AddRole(plain)
	w.ok(owner, "/rolepanel remove", obj{"panel": 1, "role": blue})
	if _, c := w.control("Blue"); c != nil {
		w.t.Error("a removed role is still on the panel")
	}
	// Red's emoji is deleted from the server. The panel can still be changed, and keeps its other emoji.
	if _, err := w.app.DB.Exec(`UPDATE role_panel_options SET emoji = ? WHERE panel_id = 1`, unusable); err != nil {
		w.t.Fatal(err)
	}
	w.ok(owner, "/rolepanel add", obj{"panel": 1, "role": blue, "emoji": "<:kept:5050>"})
	w.ok(owner, "/rolepanel add", obj{"panel": 1, "role": verified})
	_, blueButton := w.control("Blue")
	if _, c := w.control("Red"); c == nil || c["emoji"] != nil || blueButton["emoji"] == nil {
		w.t.Errorf("after an emoji was deleted: %v, %v", c, blueButton)
	}
	w.refused(w.run(owner, general, "/rolepanel add", obj{"panel": 1, "role": blue, "emoji": unusable}), "Invalid Form Body")
	w.ok(owner, "/rolepanel remove", obj{"panel": 1, "role": blue})
	w.ok(owner, "/rolepanel remove", obj{"panel": 1, "role": verified})

	w.ok(owner, "/rolepanel create", obj{"title": "Team", "style": "dropdown", "exclusive": true})
	w.ok(owner, "/rolepanel add", obj{"panel": 2, "role": red})
	w.ok(owner, "/rolepanel add", obj{"panel": 2, "role": blue})
	w.says(w.clickOK(member, "/role-select/2", red.String()), "Added")
	w.clickOK(member, "/role-select/2", blue.String())
	if !slices.Equal(member.roles, []snowflake.ID{blue}) {
		w.t.Errorf("roles after switching = %v", member.roles)
	}
	if got := w.complete(owner, "/rolepanel delete", "panel", ""); len(got) != 2 {
		w.t.Errorf("panel suggestions = %v", got)
	}
	w.ok(owner, "/rolepanel create", obj{"title": "Any", "style": "dropdown"})
	// Discord fails to give the new role: they keep the one they have.
	w.ok(owner, "/rolepanel create", obj{"title": "One", "exclusive": true})
	w.ok(owner, "/rolepanel add", obj{"panel": 4, "role": blue})
	w.ok(owner, "/rolepanel add", obj{"panel": 4, "role": red})
	fails := func(on bool) {
		w.mu.Lock()
		w.noRoles = on
		w.mu.Unlock()
	}
	for _, c := range []struct {
		to, from snowflake.ID
		try      func(to snowflake.ID) error
	}{
		{red, blue, func(to snowflake.ID) error { return w.click(member, fmt.Sprintf("/role-toggle/4/%d", to)) }},
		{blue, red, func(to snowflake.ID) error { return w.click(member, "/role-select/2", to.String()) }},
	} {
		fails(true)
		if err := c.try(c.to); err == nil || !slices.Equal(member.roles, []snowflake.ID{c.from}) {
			w.t.Errorf("roles after a failed switch = %v, %v; want only %v", member.roles, err, c.from)
		}
		fails(false)
		if err := c.try(c.to); err != nil || !slices.Equal(member.roles, []snowflake.ID{c.to}) {
			w.t.Errorf("roles after switching = %v, %v; want only %v", member.roles, err, c.to)
		}
	}
	// The same when the role they pick became a staff role: blue is kept, red isn't given.
	w.client.Caches.AddRole(staff)
	w.refused(w.click(member, "/role-select/2", red.String()), "can't be self-assignable")
	if !slices.Equal(member.roles, []snowflake.ID{blue}) {
		w.t.Errorf("roles after picking a staff role = %v, want blue kept", member.roles)
	}
	w.client.Caches.AddRole(plain)
	// The new role works but the old one can't be taken away: they hear that they have both.
	forbid := fmt.Sprintf("DELETE guilds/%d/members/%d/roles/%d", guildID, member.id, blue)
	w.says(w.without(forbid, func() string { return w.clickOK(member, fmt.Sprintf("/role-toggle/4/%d", red)) }), "couldn't take away")
	w.says(w.clickOK(member, fmt.Sprintf("/role-toggle/4/%d", red)), "Removed")
	w.ok(owner, "/rolepanel delete", obj{"panel": 4})
	if _, err := w.app.DB.Exec(`UPDATE role_panels SET title = ? WHERE id = 1`, "Colors"+strings.Repeat("s", 94)); err != nil { // the longest title
		w.t.Fatal(err)
	}
	if got := w.complete(owner, "/rolepanel delete", "panel", "color"); len(got) != 1 || len([]rune(got[0].(obj)["name"].(string))) != 100 {
		w.t.Errorf("suggestions for a long title = %v", got)
	}
	w.ok(owner, "/rolepanel add", obj{"panel": 3, "role": red})
	w.ok(owner, "/rolepanel add", obj{"panel": 3, "role": blue})
	w.says(w.clickOK(member, "/role-choose/3"), `"default":true`) // blue, which the member has
	w.refused(w.run(owner, general, "/rolepanel add", obj{"panel": 3, "role": red, "emoji": unusable}), "Invalid Form Body")
	if _, err := w.app.DB.Exec(`UPDATE role_panel_options SET emoji = ? WHERE panel_id = 3 AND role_id = ?`, unusable, int64(red)); err != nil {
		w.t.Fatal(err) // the emoji was deleted later
	}
	w.says(w.clickOK(member, "/role-choose/3"), "Red")
	w.ok(owner, "/rolepanel add", obj{"panel": 3, "role": red, "emoji": "🔴"})
	w.clickOK(member, "/role-choose/3")
	w.client.Caches.AddRole(staff)
	w.says(w.clickOK(member, "/role-select/3", red.String(), blue.String()), "I can't give out "+discord.RoleMention(red))
	w.client.Caches.AddRole(plain)
	w.clickOK(member, "/role-choose/3")
	w.clickOK(member, "/role-select/3", red.String(), blue.String())
	panel := w.inChannel(general)[slices.IndexFunc(w.inChannel(general), func(m obj) bool { return strings.Contains(string(encode(m)), "panel #3") })]
	old := obj{"custom_id": "/role-select/3", "component_type": 3, "values": []any{red.String()}}
	if err := w.send(member, general, 3, old, panel); err != nil { // the menu panels had before
		w.t.Error(err)
	}
	if len(member.roles) != 2 {
		w.t.Errorf("roles after choosing both = %v", member.roles)
	}
	// Blue is deleted. Nobody can pick it for /rolepanel remove any more.
	deleted, _ := w.client.Caches.Role(guildID, blue)
	w.client.Caches.RemoveRole(guildID, blue)
	w.client.EventManager.DispatchEvent(&events.RoleDelete{GenericRole: &events.GenericRole{
		GenericEvent: events.NewGenericEvent(w.client, 0, 0), GuildID: guildID, RoleID: blue, Role: deleted}})
	w.eventually("the deleted role to leave the panels", func() bool {
		var left, others int
		if err := w.app.DB.QueryRow(`SELECT COUNT(*) FILTER (WHERE role_id = ?1), COUNT(*) FILTER (WHERE role_id != ?1) FROM role_panel_options`, int64(blue)).Scan(&left, &others); err != nil {
			w.t.Fatal(err)
		}
		_, menu := w.control("/role-select/2")
		return left == 0 && others == 3 && menu != nil && !strings.Contains(string(encode(menu)), "Blue") && strings.Contains(string(encode(menu)), "Red")
	})
	w.eventually("the deleted role to leave the settings", func() bool { return w.settings().BirthdayRole == 0 })
	w.client.Caches.AddRole(deleted)
	w.ok(owner, "/config birthdays", obj{"role": blue})
	w.ok(owner, "/rolepanel delete", obj{"panel": 3})
	w.ok(owner, "/rolepanel delete", obj{"panel": 1})
	w.ok(owner, "/rolepanel delete", obj{"panel": 2})
	member.roles = nil
	// A panel that can't be saved doesn't stay behind.
	before := len(w.inChannel(general))
	w.full(func() {
		if w.run(owner, general, "/rolepanel create", obj{"title": "Ghost"}) == nil {
			w.t.Error("created a panel that isn't saved")
		}
	}, "UPDATE ON role_panels")
	if n := len(w.inChannel(general)); n != before {
		w.t.Errorf("%d messages of a panel that isn't saved", n-before)
	}
}

func (w *world) chat(p *person, channel snowflake.ID, content string) obj {
	w.mu.Lock()
	m := w.store(channel, obj{"content": content}, p.id)
	w.mu.Unlock()
	id := m["id"].(snowflake.ID)
	w.client.EventManager.DispatchEvent(&events.GuildMessageCreate{GenericGuildMessage: &events.GenericGuildMessage{
		GenericEvent: events.NewGenericEvent(w.client, 0, 0), MessageID: id, ChannelID: channel, GuildID: guildID,
		Message: discord.Message{ID: id, ChannelID: channel, Content: content, Author: discord.User{ID: p.id, Username: p.name},
			Member: &discord.Member{RoleIDs: p.roles}}}})
	return m
}

func testAutomod(w *world) {
	stays := func(what string, msg obj) {
		w.t.Helper()
		time.Sleep(50 * time.Millisecond)
		if !slices.ContainsFunc(w.inChannel(msg["channel_id"].(snowflake.ID)), func(m obj) bool { return m["id"] == msg["id"] }) {
			w.t.Errorf("%s was removed", what)
		}
	}
	gone := func(what string, msg obj) {
		w.t.Helper()
		w.eventually(what+" to be removed", func() bool {
			return !slices.ContainsFunc(w.inChannel(msg["channel_id"].(snowflake.ID)), func(m obj) bool { return m["id"] == msg["id"] })
		})
	}
	warnings := func(p *person) (n int) {
		_ = w.app.DB.QueryRow(`SELECT COUNT(*) FROM mod_cases WHERE target_id = ? AND reason LIKE 'Automatic: %' AND action = 'warn'`, p.id).Scan(&n)
		return n
	}
	warned := func(p *person, want int) {
		w.t.Helper()
		w.eventually(fmt.Sprintf("%d warnings", want), func() bool { return warnings(p) == want })
	}
	const theirs = "come to https://discord.gg/theirs"

	stays("an invite with automod off", w.chat(member, general, theirs))
	for range 9 {
		stays("a message with automod off", w.chat(member, general, "same"))
	}

	// The bot says so when it can't do it.
	role, _ := w.client.Caches.Role(guildID, botRole)
	weak := role
	weak.Permissions = discord.PermissionSendMessages
	w.client.Caches.AddRole(weak)
	w.refused(w.run(owner, general, "/config automod", obj{"invites": true}), "Manage Messages")
	w.client.Caches.AddRole(role)

	w.says(w.ok(owner, "/config automod", obj{"invites": true}), "spam off, invites to other servers on")
	for range 9 {
		stays("a repeated message with only invites on", w.chat(other, general, "same"))
	}
	stays("an invite to this server", w.chat(member, general, "https://discord.gg/ours and discord.gg/ours2"))
	stays("an invite by the owner", w.chat(owner, general, theirs))
	stays("an invite that couldn't be looked up", w.chat(member, general, "discord.gg/broken"))
	w.mu.Lock()
	if len(w.logs) != 1 || !strings.Contains(w.logs[0], "look up invite") {
		w.t.Errorf("logs: %v", w.logs)
	}
	w.logs = nil
	w.mu.Unlock()
	// Moderators of a channel are left alone there, and in its threads.
	w.mu.Lock()
	w.channels[support]["permission_overwrites"] = []any{obj{"id": member.id, "type": 1, "allow": fmt.Sprint(int64(discord.PermissionManageMessages)), "deny": "0"}}
	w.addChannel(w.channels[support])
	thread := w.newID()
	w.addChannel(obj{"id": thread, "type": 11, "name": "help", "parent_id": support})
	w.mu.Unlock()
	stays("an invite by the channel's moderator", w.chat(member, support, theirs))
	stays("an invite by the channel's moderator in a thread", w.chat(member, thread, theirs))
	w.mu.Lock()
	w.noDelete = true
	w.mu.Unlock()
	stays("an invite the bot may not remove", w.chat(member, general, theirs))
	w.mu.Lock()
	if len(w.logs) != 1 || !strings.Contains(w.logs[0], "couldn't remove") {
		w.t.Errorf("logs: %v", w.logs)
	}
	w.noDelete, w.logs = false, nil
	w.mu.Unlock()
	if warnings(member) != 0 {
		w.t.Error("warned for nothing")
	}
	gone("an invite in a thread", w.chat(other, thread, theirs))
	warned(other, 1)
	w.mu.Lock()
	w.channels[support]["permission_overwrites"] = nil
	w.addChannel(w.channels[support])
	delete(w.channels, thread)
	w.client.Caches.RemoveChannel(thread)
	w.mu.Unlock()

	gone("an invite", w.chat(member, general, "https://discord.gg/ours "+theirs))
	w.posted(modLog, "posted an invite to another server (discord.gg/theirs) in #general")
	w.says(string(encode(w.sent())), "You have been warned: Automatic: posted an invite")
	gone("a list of invites", w.chat(member, general, "discord.gg/ours discord.gg/ours2 discord.gg/ours3 discord.gg/ours4"))
	gone("an expired invite", w.chat(member, general, "discord.com/invite/expired")) // right after, so no second warning
	warned(member, 1)

	// Edited in, or forwarded. Discord also sends an update when an old message is pinned.
	update := func(msg obj, content string, edited time.Time, forwarded ...discord.MessageSnapshot) {
		id := msg["id"].(snowflake.ID)
		w.client.EventManager.DispatchEvent(&events.GuildMessageUpdate{GenericGuildMessage: &events.GenericGuildMessage{
			GenericEvent: events.NewGenericEvent(w.client, 0, 0), MessageID: id, ChannelID: general, GuildID: guildID,
			Message: discord.Message{ID: id, ChannelID: general, Content: content, EditedTimestamp: &edited, MessageSnapshots: forwarded,
				Author: discord.User{ID: member.id, Username: member.name}, Member: &discord.Member{}}}})
	}
	msg := w.chat(member, general, "hi")
	update(msg, theirs, time.Now().Add(-time.Hour))
	stays("an old message", msg)
	update(msg, theirs, time.Now())
	gone("an invite that was edited in", msg)
	msg = w.chat(member, general, "")
	update(msg, "", time.Now(), discord.MessageSnapshot{Message: discord.PartialMessage{Content: theirs}})
	gone("a forwarded invite", msg)

	// A flood is removed as a whole, with one warning. That counts like any other.
	w.ok(owner, "/config automod", obj{"invites": false, "spam": true})
	stays("an invite with only spam on", w.chat(other, general, theirs))
	msg = w.chat(member, general, "typo")
	for range 5 {
		update(msg, "fixed", time.Now())
	}
	stays("a message that was edited often", msg)
	flooder := &person{id: 14, name: "flo"}
	w.people[flooder.id] = flooder
	w.ok(owner, "/config warn-escalation", obj{"timeout_at": 1, "timeout_minutes": 1, "ban_at": 4})
	var flood []obj
	for i := range 12 {
		flood = append(flood, w.chat(flooder, []snowflake.ID{general, support}[i%2], fmt.Sprint("m", i)))
	}
	for _, msg := range flood {
		gone("a flood", msg)
	}
	warned(flooder, 1)
	var days int
	_ = w.app.DB.QueryRow(`SELECT (expires_at - created_at + 60) / 86400 FROM mod_cases WHERE target_id = ? AND action = 'warn'`, flooder.id).Scan(&days)
	if days != 30 {
		w.t.Errorf("an automatic warning counts for %d days, want 30", days)
	}
	w.called(fmt.Sprintf("PATCH guilds/%d/members/%d", guildID, flooder.id))
	w.posted(modLog, "Automatic: reached 1 warnings")

	// The moderators hear of a punishment that fails.
	w.client.Caches.AddRole(weak)
	w.ok(owner, "/config warn-escalation", obj{"timeout_at": 0, "timeout_minutes": 1, "ban_at": 1})
	late := &person{id: 15, name: "late"}
	w.people[late.id] = late
	for range 4 {
		flood = append(flood, w.chat(late, general, "Buy now"))
	}
	gone("a repeated message", flood[len(flood)-1])
	w.posted(modLog, "Escalation ban failed: I need the **Ban Members** permission")
	w.client.Caches.AddRole(role)

	w.ok(owner, "/config warn-escalation", obj{"timeout_at": 2, "timeout_minutes": 1, "ban_at": 4})
	w.says(w.ok(owner, "/config automod", nil), "spam off, invites to other servers off")
	for _, p := range []*person{member, other} {
		w.ok(owner, "/case clear", obj{"user": p})
	}
	w.mu.Lock()
	delete(w.people, flooder.id)
	delete(w.people, late.id)
	w.mu.Unlock()
}

func testLeveling(w *world) {
	w.chat(member, general, "hello")
	w.eventually("XP for a message", func() bool {
		var xp int
		_ = w.app.DB.QueryRow(`SELECT xp FROM member_xp WHERE user_id = 12`).Scan(&xp)
		return xp > 0
	})
	w.ok(member, "/rank", nil)
	w.says(w.ok(owner, "/xp", obj{"user": member, "amount": 200}), "level 1")
	if !slices.Contains(member.roles, reward) {
		w.t.Error("no reward role")
	}
	w.mu.Lock()
	member.roles = nil // they leave and come back
	w.cacheMember(member)
	w.mu.Unlock()
	w.joins(member)
	w.eventually("the reward and automatic roles of a returning member", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return slices.Contains(member.roles, reward) && slices.Contains(member.roles, red)
	})
	w.refused(w.run(member, general, "/rank", obj{"user": w.people[selfID]}), "Bots don't earn XP")
	for i := range 25 {
		if _, err := w.app.DB.Exec(`INSERT INTO member_xp (guild_id, user_id, xp, messages) VALUES (?, ?, ?, 1)`, int64(guildID), 5000+i, i); err != nil {
			w.t.Fatal(err)
		}
	}
	first := w.ok(member, "/leaderboard", nil)
	if second := w.clickOK(member, "Next"); first == second {
		w.t.Error("the leaderboard's Next button did nothing")
	}
	w.clickOK(member, "Previous")
	old := w.settings().LevelRewards
	rewards := func(r map[int]snowflake.ID) {
		if _, err := w.app.Settings.Update(w.t.Context(), guildID, func(s *guildcfg.Settings) { s.LevelRewards = r }); err != nil {
			w.t.Fatal(err)
		}
	}
	rewards(map[int]snowflake.ID{1: blue, 2: blue, 3: blue, 4: blue, 5: blue})
	w.says(w.ok(owner, "/xp", obj{"user": member, "amount": 50000}), "now has") // many roles to hand out
	w.ok(owner, "/xp", obj{"user": member, "amount": -100000})
	rewards(old)
	w.ok(owner, "/xp", obj{"user": member, "amount": -100000})
	w.says(w.ok(member, "/rank", nil), "0")
	if slices.Contains(member.roles, reward) {
		w.t.Error("the reward role stayed below its level")
	}
}

func testEvents(w *world) {
	form := func(opts, values obj) error {
		w.t.Helper()
		if err := w.run(owner, general, "/event create", opts); err != nil {
			return err
		}
		return w.submit(owner, values)
	}
	tomorrow := time.Now().UTC().Add(24 * time.Hour).Format("2006-01-02 15:04")
	w.ok(owner, "/timezone set", obj{"timezone": "UTC"})
	w.refused(w.run(owner, general, "/event create", nil), "location")
	if err := form(obj{"channel": lounge, "reminders": "3m, 1m"}, obj{"title": "Daily test", "start": tomorrow, "duration": "2m", "repeat": "daily", "description": ""}); err != nil {
		w.t.Fatal(err)
	}
	w.says(w.answer(), "Event created")
	w.says(w.answer(), "Daily")
	// A mistake in the form is explained, and the form opens again with everything that was typed.
	for want, values := range map[string]obj{
		"future": {"title": "t", "start": "2020-01-01 10:00", "duration": "1h", "repeat": "none"},
		"7 days": {"title": "t", "start": tomorrow, "duration": "9d", "repeat": "none"},
		"name":   {"title": "  ", "start": tomorrow, "duration": "1h", "repeat": "none"},
		"YYYY":   {"title": "Long story", "start": "next friday", "duration": "3h", "repeat": "weekly", "description": "Once upon a time"},
	} {
		if err := form(obj{"location": "x"}, values); err != nil {
			w.t.Error(err)
		}
		w.says(w.answer(), want)
		if err := w.click(owner, "Fix it"); err != nil {
			w.t.Error(err)
		}
		for _, l := range list(w.modal, "components") {
			c := l.(obj)["component"].(obj)
			got, want := c["value"], values[text(c, "custom_id")]
			for _, o := range list(c, "options") {
				if o.(obj)["default"] == true {
					got = o.(obj)["value"]
				}
			}
			if got, want := fmt.Sprint(got), strings.TrimSpace(fmt.Sprint(want)); got != want && (got != "<nil>" || want != "") {
				w.t.Errorf("the form opened again with %v = %q, want %q", c["custom_id"], got, want)
			}
		}
	}
	w.refused(w.run(owner, general, "/event create", obj{"location": "x", "custom_repeat": "FREQ=HOURLY"}), "")
	// The same when Discord turns the event down.
	refuse := func(call string) {
		w.mu.Lock()
		w.forbid = call
		w.mu.Unlock()
	}
	refuse("POST guilds/1000/scheduled-events")
	if err := form(obj{"location": "x"}, obj{"title": "Long story", "start": tomorrow, "duration": "3h", "repeat": "none", "description": "Once upon a time"}); err != nil {
		w.t.Error(err)
	}
	refuse("")
	w.posted(general, "Manage Events")
	if err := w.click(owner, "Fix it"); err != nil || !strings.Contains(string(encode(w.modal)), "Once upon a time") {
		w.t.Errorf("the form opened again without what was typed: %v, %v", err, w.modal)
	}

	w.clickOK(member, "/going")
	w.clickOK(member, "/maybe")
	w.says(w.clickOK(member, "/going"), "")
	if len(w.complete(owner, "/event info", "event", "dai")) != 1 {
		w.t.Error("no event suggestion")
	}
	w.says(w.ok(member, "/event info", obj{"event": 1}), member.id.String())
	w.ok(owner, "/event edit", obj{"event": 1, "name": "Renamed", "duration": "5m"})
	w.says(w.ok(owner, "/event list", nil), "Renamed")

	w.due("event:1:remind:1")
	w.posted(general, "<@12>")
	w.due("events.start")
	native := func() (out []obj) {
		w.mu.Lock()
		defer w.mu.Unlock()
		for _, e := range w.native {
			out = append(out, e)
		}
		return out
	}
	if e := native(); len(e) != 1 || e[0]["status"] != float64(2) {
		w.t.Errorf("the Discord event didn't start: %v", e)
	}
	before, _ := w.control("/going")
	w.due("events.end")
	if e := native(); len(e) != 2 {
		w.t.Errorf("no new Discord event for the next day: %v", e)
	}
	if err := w.send(member, general, 3, obj{"custom_id": before["components"].([]any)[0].(obj)["components"].([]any)[0].(obj)["custom_id"], "component_type": 2}, before); err == nil {
		w.t.Error("RSVP to a past occurrence was accepted")
	}
	w.ok(owner, "/event cancel", obj{"event": 1, "scope": "next"})
	w.ok(owner, "/event cancel", obj{"event": 1, "scope": "series"})
	w.ok(owner, "/event list", nil)
	w.refused(w.run(owner, general, "/event info", obj{"event": 999}), "")
}

// testEventChanges moves and deletes events, with /event edit and in Discord itself.
func testEventChanges(w *world) {
	store := botevents.NewStore(w.app.DB)
	series := func() *botevents.Series {
		w.t.Helper()
		s, err := store.Get(w.t.Context(), 2)
		if err != nil || s == nil {
			w.t.Fatalf("series: %v, %v", s, err)
		}
		return s
	}
	going := func() int {
		r, err := store.RSVPs(w.t.Context(), 2, series().NextStart)
		if err != nil {
			w.t.Error(err)
		}
		return len(r["going"])
	}
	day := time.Now().UTC().AddDate(0, 0, 10).Truncate(24 * time.Hour).Add(19 * time.Hour)
	at := func(t time.Time) string { return t.Format("2006-01-02 15:04") }
	if err := w.run(owner, general, "/event create", obj{"channel": lounge}); err != nil {
		w.t.Fatal(err)
	}
	if err := w.submit(owner, obj{"title": "Game night", "start": at(day), "duration": "2h", "repeat": "weekly"}); err != nil {
		w.t.Fatal(err)
	}
	w.clickOK(member, "/going")

	w.refused(w.run(owner, general, "/event edit", obj{"event": 2, "start": "2020-01-01 10:00"}), "future")
	w.refused(w.run(owner, general, "/event edit", obj{"event": 2, "reminders": strings.Repeat("1m,", 10) + "1m"}), "at most 10")
	w.refused(w.run(owner, general, "/event edit", obj{"event": 2, "start": "soon"}), `"soon"`)
	w.refused(w.run(owner, general, "/event edit", obj{"event": 2, "location": "x"}), "external")
	w.refused(w.run(owner, general, "/event edit", obj{"event": 2, "name": " "}), "name")
	announced := w.ok(owner, "/event edit", obj{"event": 2, "start": "at " + day.Add(time.Hour).Format("15:04")}) // keeps its day
	w.says(announced, "moved from")
	if strings.Contains(announced, `"flags":64`) {
		w.t.Error("only the editor can see that the event moved")
	}
	if s := series(); !s.NextStart.Equal(day.Add(time.Hour)) || !s.DTStart.Equal(s.NextStart) || going() != 1 {
		w.t.Errorf("after a new start: %+v, %d going", s, going())
	}
	w.clickOK(other, "/going") // the buttons on the new message work
	w.ok(other, "/event info", obj{"event": 2})
	w.says(w.clickOK(other, "/maybe"), "🤔 "+discord.UserMention(other.id)) // the private reply shows the change
	w.clickOK(other, "/going")
	w.ok(owner, "/event edit", obj{"event": 2, "repeat": "daily", "channel": lounge})
	if s := series(); s.RRule != "FREQ=DAILY" || going() != 2 {
		w.t.Errorf("after a new repeat: %+v", s)
	}
	w.ok(owner, "/event edit", obj{"event": 2, "start": "friday 19:00"})
	if got := series().NextStart.In(series().Loc()); got.Weekday() != time.Friday || got.Hour() != 19 || time.Until(got) > 8*24*time.Hour {
		w.t.Errorf("friday 19:00 became %v", got)
	}
	w.ok(owner, "/event edit", obj{"event": 2, "repeat": "weekly", "start": at(day)})

	// Someone drags it to the day before in Discord, back, and there again. Its original day must not become an
	// extra occurrence, and the one a week later must not be lost.
	id := series().DiscordEventID.String()
	for _, start := range []time.Time{day.AddDate(0, 0, -1), day, day.AddDate(0, 0, -1)} {
		said := len(w.inChannel(general))
		w.mu.Lock()
		w.changeEvent(id, obj{"name": "Games!", "scheduled_start_time": start, "scheduled_end_time": start.Add(time.Hour)})
		w.mu.Unlock()
		w.eventually("the bot follows a change made in Discord", func() bool {
			s := series()
			return s.Name == "Games!" && s.NextStart.Equal(start) && s.Duration == time.Hour && len(w.inChannel(general)) == said+1
		})
	}
	if going() != 2 {
		w.t.Error("the RSVPs were lost")
	}
	w.clickOK(owner, "/going") // the buttons on the announcement work
	if going() != 3 {
		w.t.Errorf("%d going after the move was announced", going())
	}
	w.mu.Lock()
	w.removeEvent(id)
	w.mu.Unlock()
	w.eventually("the next occurrence, after one was deleted in Discord", func() bool {
		var jobs int
		_ = w.app.DB.QueryRow(`SELECT COUNT(*) FROM jobs WHERE key = 'event:2:remind:15' AND run_at = ?`, day.AddDate(0, 0, 7).Add(-15*time.Minute).Unix()).Scan(&jobs)
		return jobs == 1
	})

	// Moved, and then made longer, while the bot was offline: it starts and ends at the new times.
	week := day.AddDate(0, 0, 7)
	id = series().DiscordEventID.String()
	offline := func(body obj) {
		w.mu.Lock()
		defer w.mu.Unlock()
		maps.Copy(w.native[id], body)
	}
	offline(obj{"scheduled_start_time": week.Add(time.Hour), "scheduled_end_time": week.Add(2 * time.Hour)})
	w.due("event:2:start")
	w.mu.Lock()
	status := w.native[id]["status"]
	w.mu.Unlock()
	if s := series(); !s.NextStart.Equal(week.Add(time.Hour)) || status != 1 {
		w.t.Errorf("started at the old time: status %v, %+v", status, s)
	}
	offline(obj{"scheduled_end_time": week.Add(3 * time.Hour)})
	w.due("event:2:end")
	if s := series(); !s.NextStart.Equal(week.Add(time.Hour)) || s.Duration != 2*time.Hour {
		w.t.Errorf("ended at the old time: %+v", s)
	}

	// Deleted while the bot was offline: nobody is reminded of it.
	w.mu.Lock()
	delete(w.native, series().DiscordEventID.String())
	w.mu.Unlock()
	said := len(w.inChannel(general))
	w.due("event:2:remind:15")
	if s := series(); !s.NextStart.Equal(day.AddDate(0, 0, 14)) || len(w.inChannel(general)) != said {
		w.t.Errorf("a reminder for a deleted event: %+v", s)
	}
	skip := series().DiscordEventID.String()
	w.full(func() { // it stays as it was, and trying again doesn't skip two
		if w.run(owner, general, "/event cancel", obj{"event": 2, "scope": "next"}) == nil {
			w.t.Error("skipped an occurrence without scheduling the next")
		}
	}, "INSERT ON jobs")
	w.mu.Lock()
	if w.native[skip] == nil {
		w.t.Error("the event is gone, although skipping it failed")
	}
	w.mu.Unlock()
	w.says(w.without("DELETE guilds/1000/scheduled-events/"+skip, func() string {
		return w.ok(owner, "/event cancel", obj{"event": 2, "scope": "next"})
	}), "delete it there")
	time.Sleep(50 * time.Millisecond) // the bot hears about its own deletion, which must not skip another week
	if s := series(); !s.NextStart.Equal(day.AddDate(0, 0, 21)) {
		w.t.Errorf("cancelling one occurrence moved it to %v", s.NextStart)
	}
	w.mu.Lock()
	delete(w.native, series().DiscordEventID.String())
	w.mu.Unlock()
	w.ok(owner, "/event edit", obj{"event": 2, "name": "Chess"})
	s := series()
	w.mu.Lock()
	name := w.native[s.DiscordEventID.String()]["name"]
	w.mu.Unlock()
	if name != "Chess" || !s.NextStart.Equal(day.AddDate(0, 0, 28)) {
		w.t.Errorf("editing an event deleted in Discord: %v, %+v", name, s)
	}

	// The bot isn't allowed to create the next one until long after the scheduler gave up.
	w.mu.Lock()
	w.noEvents = true
	w.mu.Unlock()
	w.due("event:2:end")
	w.posted(general, "couldn't create the next **Chess**")
	w.refused(w.run(owner, general, "/event create", obj{"location": "x"}), "Manage Events")
	w.eventually("the bot tries as well when it hears that the event ended", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return slices.ContainsFunc(w.logs, func(l string) bool { return strings.Contains(l, "follow a change") })
	})
	if _, err := w.app.DB.Exec(`UPDATE jobs SET status = 'failed' WHERE key LIKE 'event:2:%'`); err != nil {
		w.t.Fatal(err)
	}
	w.mu.Lock()
	w.noEvents = false
	w.logs = nil // the scheduler's warning is expected
	w.mu.Unlock()
	for _, m := range w.mods {
		if em, ok := m.(*botevents.Module); ok {
			if err := em.Start(); err != nil {
				w.t.Error(err)
			}
		}
	}
	// Each attempt that can't be saved takes back the Discord event it made.
	w.full(func() {
		w.due("event:2:end")
		w.due("event:2:end")
	}, "UPDATE ON event_series")
	w.full(func() { w.due("event:2:end") }, "INSERT ON jobs WHEN NEW.key = 'event:2:end'")
	w.mu.Lock()
	if n := strings.Count(string(encode(w.native)), day.AddDate(0, 0, 35).Format("2006-01-02T15:04")); n != 0 {
		w.t.Errorf("%d Discord events of failed attempts", n)
	}
	w.mu.Unlock()
	w.due("event:2:end")
	if s := series(); !s.NextStart.Equal(day.AddDate(0, 0, 35)) {
		w.t.Errorf("a stuck event didn't continue: %+v", s)
	}

	// Who and where reminders ping can change.
	remind := func(channel snowflake.ID) obj {
		w.t.Helper()
		before := len(w.inChannel(channel))
		w.due("event:2:remind:15")
		said := w.inChannel(channel)
		if len(said) != before+1 {
			w.t.Fatalf("%d reminders in the channel", len(said)-before)
		}
		// The next one is scheduled again.
		w.ok(owner, "/event edit", obj{"event": 2, "reminders": "15m"})
		return said[len(said)-1]
	}
	manager := &person{id: member.id, name: member.name, perms: discord.PermissionManageEvents}
	w.refused(w.run(manager, general, "/event edit", obj{"event": 2, "ping_role": guildID}), "Mention Everyone")
	w.refused(w.run(manager, general, "/event create", obj{"location": "x", "ping_role": guildID}), "Mention Everyone")
	w.refused(w.run(owner, general, "/event edit", obj{"event": 2, "reminder_channel": support}), "yourself")
	w.botLacks = discord.PermissionMentionEveryone
	w.refused(w.run(owner, general, "/event edit", obj{"event": 2, "ping_role": red}), "can't ping")
	w.botLacks = 0
	w.says(w.ok(owner, "/event edit", obj{"event": 2, "ping_role": guildID, "reminder_channel": board}), "pinging @everyone")
	if m := string(encode(remind(board))); !strings.Contains(m, "@everyone") || !strings.Contains(m, `"parse":["everyone"]`) {
		w.t.Errorf("reminder for everyone: %s", m)
	}
	w.ok(owner, "/event edit", obj{"event": 2, "no_ping": true})
	if m := string(encode(remind(board))); strings.Contains(m, "@everyone") {
		w.t.Errorf("still pings everyone: %s", m)
	}
	w.mu.Lock()
	gone := w.channels[board]
	delete(w.channels, board)
	w.mu.Unlock()
	w.due("event:2:remind:15")
	w.says(string(encode(w.sent())), "couldn't post the reminder for your event **Chess**")
	w.mu.Lock()
	w.channels[board], w.logs = gone, nil // the warning is expected
	w.mu.Unlock()
	w.ok(owner, "/event cancel", obj{"event": 2, "scope": "series"})
	// One that can't be saved doesn't stay in Discord, because it would never start or remind anyone.
	w.full(func() {
		if err := w.run(owner, general, "/event create", obj{"location": "x"}); err != nil {
			w.t.Fatal(err)
		}
		if w.submit(owner, obj{"title": "Ghost", "start": at(day), "duration": "1h", "repeat": "none"}) == nil {
			w.t.Error("created an event without its reminders")
		}
	}, "INSERT ON jobs")
	w.mu.Lock()
	if strings.Contains(string(encode(w.native)), "Ghost") {
		w.t.Error("an event that isn't saved stayed in Discord")
	}
	w.mu.Unlock()
	if strings.Contains(w.ok(owner, "/event list", nil), "Ghost") {
		w.t.Error("an event that isn't saved is listed")
	}
}

// panels counts the now-playing messages in the channels music is used from.
func (w *world) panels() (n int) {
	for _, ch := range []snowflake.ID{general, system} {
		for _, m := range w.inChannel(ch) {
			if strings.Contains(string(encode(m["components"])), "/music/stop") {
				n++
			}
		}
	}
	return n
}

func testMusic(w *world) {
	w.playing = true // until the end of testPlaylists
	play := func(p *person, q string) error { return w.run(p, general, "/play", obj{"query": q}) }
	w.refused(play(member, "a song"), "role to use music") // the DJ role set in testConfig
	w.ok(owner, "/config dj", nil)
	w.refused(play(other, "a song"), "voice channel")
	w.refused(play(member, "http://127.0.0.1:8080/x"), "aren't supported")
	w.refused(w.run(member, general, "/skip", nil), "Nothing is playing")

	// From a channel they can't write in, the music's messages go to the voice channel's chat.
	reader := &person{id: member.id, name: member.name, perms: member.perms &^ discord.PermissionSendMessages}
	w.ok(reader, "/play", obj{"query": "quiet song"})
	w.posted(lounge, "quiet song")
	if strings.Contains(string(encode(w.inChannel(general))), "quiet song") {
		w.t.Error("music posted where the member can't write")
	}
	w.ok(member, "/stop", nil)

	w.ok(member, "/play", obj{"query": "first song"})
	w.posted(general, "first song")
	for i := range 24 {
		w.ok(member, "/play", obj{"query": fmt.Sprintf("song %02d", i)})
	}
	w.refused(w.run(other, general, "/skip", nil), "You need to be in")
	first := w.ok(member, "/queue show", nil)
	w.says(first, "song 00")
	if second := w.clickOK(member, "Next"); first == second || strings.Contains(second, "song 00") {
		w.t.Error("the queue's Next button did nothing")
	}
	w.ok(other, "/nowplaying", nil)
	if len(w.complete(member, "/queue move", "position", "song 03")) != 1 {
		w.t.Error("no queue suggestion")
	}
	w.ok(member, "/queue move", obj{"position": 4, "to": 1})
	w.ok(member, "/queue remove", obj{"position": 2, "to": 3})
	w.refused(w.run(member, general, "/queue remove", obj{"position": 400}), "")
	w.ok(member, "/queue dedupe", nil)
	w.ok(member, "/pause", nil)
	w.refused(w.run(member, general, "/pause", nil), "")
	w.eventually("the button offers to resume", func() bool { _, c := w.control("Resume"); return c != nil })
	w.clickOK(member, "Resume")
	w.ok(member, "/pause", nil)
	w.ok(member, "/resume", nil)
	w.ok(member, "/seek", obj{"position": "1:30"})
	w.refused(w.run(member, general, "/seek", obj{"position": "99:00"}), "past the end")
	w.ok(member, "/volume", obj{"percent": 50})
	w.ok(member, "/loop", obj{"mode": "queue"})
	w.ok(member, "/loop", obj{"mode": "off"})
	w.ok(member, "/shuffle", nil)
	w.ok(member, "/queue jump", obj{"position": 3})
	w.ok(member, "/skip", nil)
	for _, b := range []string{"/music/skip", "/music/loop", "/music/shuffle", "/music/pause", "/music/pause"} {
		w.clickOK(member, b)
	}
	w.says(w.clickOK(member, "/music-like"), "Liked songs")

	// Controls answer at once even when Discord holds back edits of the now-playing message, which catches up later.
	hold, clicked := make(chan struct{}), make(chan struct{})
	w.mu.Lock()
	w.holdEdits = hold
	w.mu.Unlock()
	go func() {
		defer close(clicked)
		for range 2 {
			w.ok(member, "/pause", nil)
			w.ok(member, "/resume", nil)
		}
		w.ok(member, "/volume", obj{"percent": 70})
	}()
	select {
	case <-clicked:
	case <-time.After(5 * time.Second):
		w.t.Error("music controls wait for the now-playing message")
	}
	w.mu.Lock()
	w.holdEdits = nil
	w.mu.Unlock()
	close(hold)
	<-clicked
	w.posted(general, "Volume 70%") // it catches up

	// However fast tracks change, and wherever /play was used last, one now-playing message is left.
	w.okIn(member, system, "/play", obj{"query": "from elsewhere"})
	for range 6 {
		w.ok(member, "/skip", nil)
	}
	time.Sleep(200 * time.Millisecond) // for the messages still being posted
	w.eventually("one now-playing message", func() bool { return w.panels() == 1 })
	w.ok(member, "/queue clear", nil)

	// Discord drops the connection, which ends the session. Its queue can be brought back, once.
	for _, q := range []string{"one more", "and another"} {
		w.ok(member, "/play", obj{"query": q})
	}
	w.client.EventManager.DispatchEvent(&events.Ready{GenericEvent: events.NewGenericEvent(w.client, 0, 0)})
	w.posted(general, "Bring back the queue (3)")
	w.refused(w.run(member, general, "/skip", nil), "Nothing is playing")
	w.refused(w.click(other, "Bring back"), "voice channel")
	msg, button := w.control("Bring back")
	w.says(w.clickOK(member, "Bring back"), "brought back the queue")
	if _, c := w.control("Bring back"); c != nil {
		w.t.Error("the button is still there after use")
	}
	queue := w.ok(member, "/queue show", nil)
	w.says(queue, "one more")
	w.says(queue, "and another")
	again := func() error {
		return w.send(member, general, 3, obj{"custom_id": button["custom_id"], "component_type": 2}, msg)
	}
	w.refused(again(), "already brought back")
	if _, err := w.app.DB.Exec(`INSERT INTO saved_queues VALUES (?, '[{"Title":"x","Playable":"http://127.0.0.1/x"}]')`, int64(guildID)); err != nil {
		w.t.Fatal(err)
	}
	for range 2 { // when it can't be brought back, it is kept for another try
		w.refused(again(), "no longer play")
	}
	w.ok(member, "/queue clear", nil)
}

func testPlaylists(w *world) {
	w.ok(member, "/playlist create", obj{"name": "Chill"})
	w.refused(w.run(member, general, "/playlist create", obj{"name": "chill"}), "already")
	w.refused(w.run(member, general, "/playlist add", obj{"playlist": "Chill", "query": "http://192.168.1.1/"}), "aren't supported")
	const empty = "https://www.youtube.com/playlist?list=empty"
	w.refused(w.run(member, general, "/playlist add", obj{"playlist": "Chill", "query": empty}), "othing playable")
	w.refused(w.run(member, general, "/play", obj{"query": empty}), "othing playable")
	for i := range 25 {
		w.ok(member, "/playlist add", obj{"playlist": "Chill", "query": fmt.Sprint("track ", i)})
	}
	w.ok(member, "/playlist add-current", obj{"playlist": "Chill"})
	first := w.ok(member, "/playlist show", obj{"playlist": "Chill"})
	if w.clickOK(member, "Next") == first {
		w.t.Error("the playlist's page button did nothing")
	}
	w.refused(w.click(other, "Previous"), "")
	w.ok(member, "/playlist remove", obj{"playlist": "Chill", "position": 2})
	w.refused(w.run(member, general, "/playlist remove", obj{"playlist": "Chill", "position": 999}), "")
	w.ok(member, "/playlist rename", obj{"playlist": "Chill", "name": "Focus"})
	w.says(w.ok(member, "/playlist play", obj{"playlist": "Focus", "next": true}), "Focus")
	w.ok(member, "/playlist save-queue", obj{"playlist": "Tonight"})
	w.ok(member, "/playlist create", obj{"name": "Long"})
	for range 2 {
		w.says(w.ok(member, "/playlist add", obj{"playlist": "Long", "query": "https://www.youtube.com/playlist?list=long"}), "200 tracks")
	}
	w.says(w.ok(member, "/playlist add", obj{"playlist": "Long", "query": "https://www.youtube.com/playlist?list=long"}), "**100** of 200")
	w.says(w.ok(member, "/playlist play", obj{"playlist": "Long"}), "didn't fit, the queue holds 500")
	w.refused(w.run(member, general, "/play", obj{"query": "one too many"}), "queue is full")
	w.ok(member, "/queue clear", nil)
	w.ok(member, "/playlist delete", obj{"playlist": "Long"})
	w.clickOK(member, "Delete playlist")
	w.refused(w.run(owner, general, "/playlist show", obj{"playlist": "Focus"}), "No playlist called")
	if got := w.complete(member, "/playlist play", "playlist", ""); len(got) != 3 { // with Liked songs
		w.t.Errorf("playlist suggestions = %v", got)
	}
	w.ok(owner, "/playlist create", obj{"name": "Party", "scope": "guild"})
	w.refused(w.run(member, general, "/playlist add", obj{"playlist": "Party", "query": "x"}), "server playlists")
	for i := range 20 {
		w.ok(member, "/playlist create", obj{"name": fmt.Sprintf("%02d %s", i, strings.Repeat("n", 40))})
	}
	w.says(w.ok(member, "/playlist list", nil), "Party")
	w.ok(owner, "/playlist delete", obj{"playlist": "Party"})
	w.clickOK(owner, "Delete playlist")
	w.refused(w.run(owner, general, "/playlist show", obj{"playlist": "Party"}), "No playlist called")
	w.ok(member, "/stop", nil)
	w.refused(w.run(member, general, "/skip", nil), "Nothing is playing")
	w.ok(member, "/play", obj{"query": "one more"})
	w.client.EventManager.DispatchEvent(&events.Ready{GenericEvent: events.NewGenericEvent(w.client, 0, 0)})
	w.posted(general, "lost my connection")
	w.refused(w.run(member, general, "/skip", nil), "Nothing is playing")
	w.ok(member, "/play", obj{"query": "last one"})
	for _, m := range w.mods {
		if mm, ok := m.(*music.Module); ok {
			mm.Shutdown(w.t.Context())
		}
	}
	w.posted(general, "I'm restarting")
	w.refused(w.run(member, general, "/skip", nil), "Nothing is playing")
	for _, m := range w.mods {
		if mm, ok := m.(*music.Module); ok { // like the dashboard, which has no text channel
			mem, _ := w.client.Caches.Member(guildID, member.id)
			if _, err := mm.PlayQuery(w.t.Context(), music.PlayRequest{GuildID: guildID, VoiceChannel: lounge, Member: &discord.ResolvedMember{Member: mem}}, "from the web", false); err != nil {
				w.t.Fatal(err)
			}
			w.posted(lounge, "/music/stop")
			mm.Shutdown(w.t.Context())
			w.posted(lounge, "Bring back the queue (1)")
		}
	}
	if w.panels() != 0 {
		w.t.Error("a now-playing message stayed behind")
	}
	w.playing = false
}

func testStarboard(w *world) {
	star := func(channel snowflake.ID, content string, n int) obj {
		m := w.chat(other, channel, content)
		w.mu.Lock()
		m["reactions"] = []any{obj{"count": n, "count_details": obj{}, "me": false, "emoji": obj{"id": nil, "name": "⭐"}, "burst_colors": []any{}}}
		id := m["id"].(snowflake.ID)
		w.mu.Unlock()
		name := "⭐"
		g := events.GenericGuildMessageReaction{GenericEvent: events.NewGenericEvent(w.client, 0, 0), UserID: 11, ChannelID: channel, MessageID: id, GuildID: guildID,
			Emoji: discord.PartialEmoji{Name: &name}}
		w.client.EventManager.DispatchEvent(&events.GuildMessageReactionAdd{GenericGuildMessageReaction: &g})
		return m
	}
	star(staffRoom, "secret plan", 9)
	star(general, "not enough", 1)
	star(general, "so funny", 2)
	w.posted(board, "so funny")
	time.Sleep(100 * time.Millisecond)
	for _, m := range w.inChannel(board) {
		if s := string(encode(m)); strings.Contains(s, "secret") || strings.Contains(s, "not enough") {
			w.t.Errorf("must not be on the starboard: %s", s)
		}
	}

	onBoard := func(content string) (found []snowflake.ID) {
		for _, m := range w.inChannel(board) {
			if strings.Contains(string(encode(m)), content) {
				found = append(found, m["id"].(snowflake.ID))
			}
		}
		return found
	}
	event := func(m obj) *events.GenericGuildMessage {
		return &events.GenericGuildMessage{GenericEvent: events.NewGenericEvent(w.client, 0, 0), GuildID: guildID, ChannelID: general, MessageID: m["id"].(snowflake.ID)}
	}
	edit := func(m obj, content string) {
		w.mu.Lock()
		m["content"] = content
		w.mu.Unlock()
		w.client.EventManager.DispatchEvent(&events.GuildMessageUpdate{GenericGuildMessage: event(m)})
	}
	// The copy follows an edit, and goes when the message does.
	m := star(general, "my adress", 2)
	w.posted(board, "my adress")
	edit(m, "my address")
	w.eventually("the copy to be edited", func() bool { return len(onBoard("my address")) == 1 && len(onBoard("my adress")) == 0 })
	w.client.EventManager.DispatchEvent(&events.GuildMessageDelete{GenericGuildMessage: event(m)})
	w.eventually("the copy to be deleted", func() bool { return len(onBoard("my address")) == 0 })
	// One that a moderator took off the starboard doesn't come back.
	m = star(general, "rude", 2)
	w.posted(board, "rude")
	if err := w.client.Rest.DeleteMessage(board, onBoard("rude")[0]); err != nil {
		w.t.Fatal(err)
	}
	name := "⭐"
	for range 2 { // the first would have forgotten the post, the second added it again
		w.client.EventManager.DispatchEvent(&events.GuildMessageReactionAdd{GenericGuildMessageReaction: &events.GenericGuildMessageReaction{
			GenericEvent: events.NewGenericEvent(w.client, 0, 0), UserID: 11, ChannelID: general, MessageID: m["id"].(snowflake.ID), GuildID: guildID, Emoji: discord.PartialEmoji{Name: &name}}})
		time.Sleep(50 * time.Millisecond)
	}
	if n := len(onBoard("rude")); n != 0 {
		w.t.Errorf("a post taken off the starboard came back %d times", n)
	}
	// One that can't be saved is taken back, or every new star would post it again.
	w.full(func() {
		star(general, "unsaved", 2)
		w.eventually("the failure to be logged", func() bool {
			w.mu.Lock()
			defer w.mu.Unlock()
			return strings.Contains(strings.Join(w.logs, ""), "save starboard post")
		})
		w.eventually("the post to be taken back", func() bool { return len(onBoard("unsaved")) == 0 })
	}, "INSERT ON starboard_posts")
}

func testGiveaways(w *world) {
	w.refused(w.run(owner, general, "/giveaway start", obj{"prize": "Nitro", "duration": "10s"}), "")
	w.ok(owner, "/giveaway start", obj{"prize": "Nitro", "duration": "2m", "winners": 1})
	w.says(w.clickOK(member, "Enter"), "You're entered")
	if m, _ := w.control("Enter"); !strings.Contains(string(encode(m)), "Entries: **1**") {
		w.t.Errorf("the giveaway doesn't count the entry: %s", encode(m))
	}
	w.says(w.clickOK(member, "Enter"), "You left")
	w.clickOK(member, "Enter")
	w.clickOK(other, "Enter")
	w.due("giveaways.end")
	w.posted(general, "ongratulations")
	w.says(w.ok(owner, "/giveaway reroll", obj{"giveaway": 1}), "Rerolled giveaway #1")
	w.posted(general, "eroll")
	w.ok(owner, "/giveaway start", obj{"prize": "Nothing", "duration": "1h"})
	if len(w.complete(owner, "/giveaway end", "giveaway", "")) != 1 {
		w.t.Error("no giveaway suggestion")
	}
	if len(w.complete(owner, "/giveaway end", "giveaway", "nitro")) != 0 || len(w.complete(owner, "/giveaway end", "giveaway", "noth")) != 1 {
		w.t.Error("giveaway suggestions ignore what was typed")
	}
	w.says(w.ok(owner, "/giveaway end", obj{"giveaway": 2}), "Ended giveaway #2")
	w.posted(general, "No one entered")

	// The timer runs out while someone ends it by hand: there is one draw. Who left the server can't win.
	w.ok(owner, "/giveaway start", obj{"prize": "Mug", "duration": "1h"})
	w.clickOK(member, "Enter")
	w.clickOK(other, "Enter")
	if _, err := w.app.DB.Exec(`DELETE FROM giveaway_entries WHERE giveaway_id = 3 AND user_id = ?`, int64(other.id)); err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.app.DB.Exec(`INSERT INTO giveaway_entries (giveaway_id, user_id) VALUES (3, ?)`, int64(gone.id)); err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.app.DB.Exec(`UPDATE jobs SET run_at = 0 WHERE type = 'giveaways.end'`); err != nil {
		w.t.Fatal(err)
	}
	timer := make(chan struct{})
	go func() { w.app.Scheduler.RunDue(context.Background()); close(timer) }() // finds nothing if the command won
	_ = w.run(owner, general, "/giveaway end", obj{"giveaway": 3})             // refused if the timer won
	<-timer
	won := 0
	for _, m := range w.inChannel(general) {
		if strings.Contains(text(m, "content"), "You won **Mug**") {
			won++
			w.says(text(m, "content"), member.id.String())
		}
	}
	if won != 1 {
		w.t.Errorf("winners were announced %d times", won)
	}

	w.ok(owner, "/giveaway start", obj{"prize": "Hat", "duration": "1h", "winners": 2})
	for _, p := range []*person{member, other, owner} {
		w.clickOK(p, "Enter")
	}
	msg, _ := w.control("/giveaway-enter/4")
	w.mu.Lock()
	w.messages = slices.DeleteFunc(w.messages, func(m obj) bool { return m["id"] == msg["id"] })
	w.mu.Unlock()
	w.due("giveaways.end") // the winners are announced even though the giveaway's message is gone
	w.posted(general, "You won **Hat**")
	var winners string
	if err := w.app.DB.QueryRow(`SELECT winner_ids FROM giveaways WHERE id = 4`).Scan(&winners); err != nil {
		w.t.Fatal(err)
	}
	for _, p := range []*person{member, other, owner} {
		if strings.Contains(winners, p.id.String()) {
			w.ok(owner, "/giveaway reroll", obj{"giveaway": 4, "replace": p})
			// All three have been drawn now, and who was replaced doesn't get another turn.
			w.refused(w.run(owner, general, "/giveaway reroll", obj{"giveaway": 4}), "Nobody is left")
			break
		}
	}

	// Nobody can enter or leave while the winners are being drawn. If the draw fails, they can again.
	w.ok(owner, "/giveaway start", obj{"prize": "Scarf", "duration": "1h"})
	w.clickOK(member, "/giveaway-enter/5")
	if _, err := w.app.DB.Exec(`UPDATE giveaway_entries SET user_id = ? WHERE giveaway_id = 5`, int64(gone.id)); err != nil { // has to be looked up
		w.t.Fatal(err)
	}
	during := 0
	enter := func() {
		during++
		w.refused(w.click(member, "/giveaway-enter/5"), "has ended")
	}
	w.mu.Lock()
	w.onLookup = enter
	w.mu.Unlock()
	w.without("/members/", func() string { w.due("giveaways.end"); return "" })
	w.says(w.clickOK(member, "/giveaway-enter/5"), "You're entered")
	w.says(w.clickOK(member, "/giveaway-enter/5"), "You left")
	w.mu.Lock()
	w.onLookup = enter
	w.mu.Unlock()
	w.due("giveaways.end")
	if during != 2 {
		w.t.Errorf("tried to enter during %d draws, want 2", during)
	}
	// One that can't be saved isn't posted, because it would never end.
	for _, write := range []string{"INSERT ON jobs", "UPDATE ON giveaways"} {
		before := len(w.inChannel(general))
		w.full(func() {
			if w.run(owner, general, "/giveaway start", obj{"prize": "Ghost", "duration": "1h"}) == nil {
				w.t.Errorf("%s failed, but the giveaway started", write)
			}
		}, write)
		if n := len(w.inChannel(general)); n != before || len(w.complete(owner, "/giveaway end", "giveaway", "ghost")) != 0 {
			w.t.Errorf("%s failed, but the giveaway stayed: %d new messages", write, n-before)
		}
	}
}

// Winners are told once Discord works again. After a reroll in the meantime, only the new ones are.
func testGiveawayOutage(w *world) {
	outage := func(on bool) {
		w.mu.Lock()
		w.down, w.logs = on, nil // the warnings are expected
		w.mu.Unlock()
	}
	draw := func(prize string) int {
		w.ok(owner, "/giveaway start", obj{"prize": prize, "duration": "1h"})
		w.clickOK(member, "Enter")
		w.clickOK(other, "Enter")
		outage(true)
		w.due("giveaways.end")
		outage(false)
		var id int
		if err := w.app.DB.QueryRow(`SELECT MAX(id) FROM giveaways WHERE status = 'ended'`).Scan(&id); err != nil {
			w.t.Fatal(err)
		}
		return id
	}
	draw("Lamp")
	w.due("giveaways.tell")
	w.posted(general, "You won **Lamp**")

	chair := draw("Chair")
	outage(true)
	w.ok(owner, "/giveaway reroll", obj{"giveaway": chair})
	outage(false)
	w.due("giveaways.tell")
	said := w.inChannel(general)
	if last := text(said[len(said)-1], "content"); !strings.Contains(last, "Reroll! 🎉 Congratulations") || !strings.Contains(last, "Chair") {
		w.t.Errorf("after the outage: %s", last)
	}

	w.ok(owner, "/giveaway reroll", obj{"giveaway": draw("Desk")})
	var waiting int
	if err := w.app.DB.QueryRow(`SELECT COUNT(*) FROM jobs WHERE type = 'giveaways.tell'`).Scan(&waiting); err != nil || waiting != 0 {
		w.t.Errorf("%d old results are still going to be announced, %v", waiting, err)
	}

	// Where the bot can't post anymore, whoever ends the giveaway hears who won.
	w.ok(owner, "/giveaway start", obj{"prize": "Sofa", "duration": "1h"})
	w.clickOK(member, "Enter")
	var sofa int
	if err := w.app.DB.QueryRow(`SELECT MAX(id) FROM giveaways`).Scan(&sofa); err != nil {
		w.t.Fatal(err)
	}
	noPost := func(on bool) {
		w.mu.Lock()
		w.noPost, w.logs = on, nil // the warnings are expected
		w.mu.Unlock()
	}
	noPost(true)
	w.refused(w.run(owner, general, "/giveaway end", obj{"giveaway": sofa}), "can't post the result in <#"+general.String()+">. Won by "+discord.UserMention(member.id))
	if _, err := w.app.DB.Exec(`INSERT INTO giveaway_entries (giveaway_id, user_id) VALUES (?, ?)`, sofa, int64(other.id)); err != nil {
		w.t.Fatal(err)
	}
	w.refused(w.run(owner, general, "/giveaway reroll", obj{"giveaway": sofa}), "Won by "+discord.UserMention(other.id))
	noPost(false)

	// If nobody is there to hear it, because the timer ended it, the host gets a DM.
	toHost := func(prize string) bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return slices.ContainsFunc(w.messages, func(m obj) bool {
			to := w.channels[m["channel_id"].(snowflake.ID)]["recipient"]
			return to == owner.id && strings.Contains(text(m, "content"), prize) && strings.Contains(text(m, "content"), "Won by "+discord.UserMention(member.id))
		})
	}
	for _, c := range []struct {
		prize  string
		outage bool // at first, so that the result is posted later
	}{{"Rug", false}, {"Vase", true}} {
		w.ok(owner, "/giveaway start", obj{"prize": c.prize, "duration": "1h"})
		w.clickOK(member, "Enter")
		if c.outage {
			outage(true)
			w.due("giveaways.end")
			outage(false)
			noPost(true)
			w.due("giveaways.tell")
		} else {
			noPost(true)
			w.due("giveaways.end")
		}
		w.eventually("a DM about the "+c.prize, func() bool { return toHost(c.prize) })
		noPost(false)
	}
}

func testReminders(w *world) {
	w.ok(member, "/remind me", obj{"when": "1m", "text": "stretch"})
	w.ok(member, "/remind me", obj{"when": "2m", "text": "private one", "dm": true})
	w.refused(w.run(member, general, "/remind me", obj{"when": "yesterday", "text": "x"}), "")
	w.says(w.ok(member, "/remind list", nil), "stretch")
	if s := w.ok(owner, "/remind list", nil); strings.Contains(s, "stretch") {
		w.t.Error("someone else's reminders are listed")
	}
	member.noDMs = true
	w.refused(w.run(member, general, "/remind me", obj{"when": "2m", "text": "x", "dm": true}), "can't DM you")
	w.due("reminders.fire")
	w.posted(general, "stretch")
	w.posted(general, "don't accept my DMs")
	if strings.Contains(string(encode(w.inChannel(general))), "private one") {
		w.t.Error("a private reminder was posted in the channel")
	}
	member.noDMs = false
	w.ok(member, "/remind me", obj{"when": "2m", "text": "private two", "dm": true})
	w.due("reminders.fire")
	w.mu.Lock()
	sent := string(encode(w.messages))
	w.mu.Unlock()
	if !strings.Contains(sent, "private two") || strings.Contains(string(encode(w.inChannel(general))), "private two") {
		w.t.Error("a private reminder didn't arrive in DMs only")
	}

	// Members can't have the bot write where they can't, and a reminder outlives its channel.
	muted := &person{id: member.id, name: member.name, perms: basic &^ discord.PermissionSendMessages}
	w.refused(w.run(muted, general, "/remind me", obj{"when": "2m", "text": "x"}), "dm:True")
	w.ok(muted, "/remind me", obj{"when": "2m", "text": "x", "dm": true})
	const thread, room = snowflake.ID(97), snowflake.ID(98)
	w.addChannel(obj{"id": thread, "type": 11, "name": "thread", "parent_id": general, "thread_metadata": obj{}})
	w.refused(w.run(member, thread, "/remind me", obj{"when": "2m", "text": "x"}), "can't send messages")
	talker := &person{id: member.id, name: member.name, perms: discord.PermissionSendMessagesInThreads}
	w.okIn(talker, thread, "/remind me", obj{"when": "2m", "text": "x"})
	w.addChannel(obj{"id": room, "type": 0, "name": "room"})
	w.okIn(member, room, "/remind me", obj{"when": "2m", "text": "outlives the channel"})
	w.mu.Lock()
	delete(w.channels, room)
	w.mu.Unlock()
	w.due("reminders.fire")
	w.mu.Lock()
	sent = string(encode(w.messages))
	w.mu.Unlock()
	w.says(sent, "outlives the channel")

	w.ok(member, "/remind me", obj{"when": "1h", "text": "later"})
	got := w.complete(member, "/remind cancel", "id", "")
	if len(got) != 1 {
		w.t.Fatalf("reminder suggestions = %v", got)
	}
	id := got[0].(obj)["value"]
	w.refused(w.run(owner, general, "/remind cancel", obj{"id": id}), "")
	w.ok(member, "/remind cancel", obj{"id": id})
}

func testTickets(w *world) {
	w.refused(w.run(member, support, "/ticket panel", nil), "Manage Server")
	w.botLacks = discord.PermissionManageThreads
	w.refused(w.run(owner, support, "/ticket panel", nil), "Manage Threads")
	w.botLacks = discord.PermissionMentionEveryone
	w.says(w.okIn(owner, support, "/ticket panel", nil), "can't ping")
	w.botLacks = 0
	if s := w.okIn(owner, support, "/ticket panel", nil); strings.Contains(s, "can't ping") {
		w.t.Error("warned about a ping that works")
	}
	w.says(w.clickOK(member, "Open a ticket"), "Your ticket is open")
	msg, _ := w.control("Close ticket")
	thread := msg["channel_id"].(snowflake.ID)
	// They left the server, which took them out of the thread, and came back after it was archived.
	w.mu.Lock()
	w.channels[thread]["thread_metadata"], w.calls = obj{"archived": true}, nil
	w.mu.Unlock()
	w.refused(w.click(member, "Open a ticket"), "already have an open ticket")
	w.called(fmt.Sprintf("PATCH channels/%d", thread))
	w.called(fmt.Sprintf("PUT channels/%d/thread-members/%d", thread, member.id))
	w.refused(w.run(owner, general, "/ticket close", nil), "inside an open ticket")
	w.okIn(member, thread, "/ticket add", obj{"user": owner})
	w.refused(w.run(other, thread, "/ticket add", obj{"user": other}), "opener or support staff")
	w.refused(w.click(other, "Close ticket"), "opener or support staff")
	w.botLacks = discord.PermissionManageThreads
	w.refused(w.click(member, "Close ticket"), "Manage Threads")
	w.botLacks = 0
	w.clickOK(member, "Close ticket")
	w.posted(modLog, "Ticket #1 closed")
	if w.channels[thread]["locked"] != true {
		w.t.Error("the thread isn't locked")
	}
	w.refused(w.run(member, support, "/ticket reopen", obj{"ticket": 1}), "Only support staff")
	w.refused(w.run(owner, support, "/ticket reopen", obj{"ticket": 99}), "not found")
	w.says(w.okIn(owner, support, "/ticket reopen", obj{"ticket": 1}), "Reopened ticket #1")
	w.posted(thread, "reopened this ticket")
	if ch := w.channels[thread]; ch["locked"] != false || ch["archived"] != false {
		w.t.Errorf("the reopened thread is still closed: %v", ch)
	}
	w.refused(w.run(owner, support, "/ticket reopen", obj{"ticket": 1}), "is open")
	w.clickOK(member, "/ticket-close/1") // its button works again

	w.says(w.without(fmt.Sprintf("/thread-members/%d", member.id), func() string { return w.clickOK(member, "Open a ticket") }), "If you can't see it")
	msg, _ = w.control("/ticket-close/2")
	thread = msg["channel_id"].(snowflake.ID)
	w.mu.Lock()
	delete(w.channels, thread) // someone deletes the thread
	w.mu.Unlock()
	w.refused(w.run(owner, support, "/ticket reopen", obj{"ticket": 2}), "is open")
	w.says(w.clickOK(member, "Open a ticket"), "Your ticket is open")
	w.refused(w.run(owner, support, "/ticket reopen", obj{"ticket": 2}), "another open ticket")
	msg, _ = w.control("/ticket-close/3")
	w.okIn(owner, msg["channel_id"].(snowflake.ID), "/ticket close", obj{"reason": "done"})
	w.refused(w.run(owner, support, "/ticket reopen", obj{"ticket": 2}), "was deleted")

	// Discord fails halfway: opening leaves nothing behind, and a ticket that couldn't be closed stays open.
	w.mu.Lock()
	before := len(w.channels)
	w.down = true
	w.mu.Unlock()
	if err := w.click(member, "Open a ticket"); err == nil {
		w.t.Error("opened a ticket without telling the support team")
	}
	var open int // would lock the member out if Discord didn't delete the thread either
	if err := w.app.DB.QueryRow(`SELECT COUNT(*) FROM tickets WHERE status = 'open'`).Scan(&open); err != nil || open != 0 {
		w.t.Errorf("%d tickets open after one failed to open, %v", open, err)
	}
	w.mu.Lock()
	w.down, w.noArchive = false, true
	if len(w.channels) != before {
		w.t.Error("a ticket that failed to open left its thread behind")
	}
	w.mu.Unlock()
	w.says(w.clickOK(member, "Open a ticket"), "Your ticket is open")
	msg, _ = w.control("Close ticket")
	thread = msg["channel_id"].(snowflake.ID)
	w.refused(w.click(member, "Close ticket"), "still open")
	w.mu.Lock()
	w.noArchive, w.noHistory = false, true
	w.mu.Unlock()
	w.clickOK(member, "Close ticket")
	w.posted(modLog, "no transcript")
	w.mu.Lock()
	w.noHistory, w.logs = false, nil // the warnings are expected
	if w.channels[thread]["locked"] != true {
		w.t.Error("the second try didn't close the thread")
	}
	w.mu.Unlock()
}

func testBirthdays(w *world) {
	// A server timezone where it is already past 09:00, so the announcement is due.
	zone := "Pacific/Kiritimati"
	if time.Now().UTC().Add(14*time.Hour).Hour() < 9 {
		zone = "UTC"
		if time.Now().UTC().Hour() < 9 {
			zone = "Pacific/Pago_Pago"
		}
	}
	w.ok(owner, "/config timezone", obj{"timezone": zone})
	cfg := w.settings()
	now := time.Now().In(cfg.Loc())
	w.refused(w.run(member, general, "/birthday set", obj{"month": 2, "day": 30}), "doesn't exist")
	w.ok(member, "/birthday set", obj{"month": int(now.Month()), "day": now.Day()})
	if _, err := w.app.DB.Exec(`INSERT INTO birthdays (guild_id, user_id, month, day) VALUES (?, 777, 1, 1)`, int64(guildID)); err != nil {
		w.t.Fatal(err)
	}
	if list := w.ok(member, "/birthday upcoming", nil); !strings.Contains(list, "today") || strings.Contains(list, "@777") {
		w.t.Errorf("upcoming birthdays, with someone who left: %s", list)
	}
	outage := func(on bool) {
		w.mu.Lock()
		w.noRoles, w.logs = on, nil // the warning is expected
		w.mu.Unlock()
	}
	before := len(w.inChannel(system))
	outage(true)
	for _, m := range w.mods {
		if s, ok := m.(interface{ Start() error }); ok {
			if err := s.Start(); err != nil {
				w.t.Fatal(err)
			}
		}
	}
	w.due("birthdays.tick")
	outage(false)
	if n := len(w.inChannel(system)); n != before {
		w.t.Error("congratulated without the birthday role, which would never follow")
	}
	// No role either, if it can't be saved when to take it away.
	w.full(func() { w.due("birthdays.tick") }, "INSERT ON jobs WHEN NEW.type = 'birthdays.unrole'")
	if slices.Contains(member.roles, blue) {
		w.t.Error("gave a birthday role that would stay forever")
	}
	w.due("birthdays.tick")
	w.posted(system, "irthday")
	if !slices.Contains(member.roles, blue) {
		w.t.Error("no birthday role")
	}
	said := len(w.inChannel(system))
	w.due("birthdays.tick")
	if n := len(w.inChannel(system)); n != said {
		w.t.Error("announced twice")
	}
	// Someone who adds theirs after the announcement is congratulated too, but only once.
	for range 2 {
		w.ok(other, "/birthday set", obj{"month": int(now.Month()), "day": now.Day()})
		w.app.Scheduler.RunDue(w.t.Context())
	}
	if said2 := w.inChannel(system)[said:]; len(said2) != 1 || !strings.Contains(text(said2[0], "content"), other.id.String()) || strings.Contains(text(said2[0], "content"), member.id.String()) {
		w.t.Errorf("after a late birthday: %v", said2)
	}
	w.ok(other, "/birthday remove", nil)
	w.due("birthdays.unrole")
	if slices.Contains(member.roles, blue) {
		w.t.Error("the birthday role stayed")
	}
	w.ok(member, "/birthday remove", nil)
	w.says(w.ok(member, "/birthday upcoming", nil), "No birthdays")
}

func testRest(w *world) {
	w.ok(owner, "/poll", obj{"question": "Lunch?", "options": "Pizza | Tacos | Sushi", "hours": 1})
	w.refused(w.run(owner, general, "/poll", obj{"question": "Lunch?", "options": "Only"}), "")
	for want, perms := range map[string]discord.Permissions{"can't send messages": discord.PermissionSendPolls, "Create Polls": discord.PermissionSendMessages} {
		w.refused(w.run(&person{id: member.id, name: member.name, perms: perms}, general, "/poll", obj{"question": "?", "options": "a | b"}), want)
	}
	w.says(w.ok(member, "/ask", obj{"question": "Capital of France?"}), "Paris")
	w.refused(w.run(member, general, "/ask", obj{"question": "Again?"}), "wait")
	w.chat(member, general, "some chat")
	w.says(w.ok(owner, "/summarize", nil), "Paris")

	w.channels[99] = obj{"id": snowflake.ID(99), "type": 1}
	if err := w.send(owner, 99, 4, w.options("/request", obj{"title": "matrix"}, "title"), nil); err != nil || len(w.choices) != 1 {
		w.t.Errorf("/request suggestions: %v, %v", w.choices, err)
	}
	w.okIn(owner, 99, "/request", obj{"title": "movie:603"})
	w.refused(w.run(member, 99, "/request", obj{"title": "movie:603"}), "aren't allowed")
}
