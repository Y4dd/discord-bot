// Package events manages (recurring) Discord scheduled events with reminders and RSVPs.
//
// Discord's native scheduled events only cover one occurrence at a time here: the bot keeps the
// recurrence rule and, when an occurrence ends, creates the next one. This supports any RRULE
// (not just the subset Discord's native recurrence allows) and keeps timezone/DST handling local.
package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/scheduler"
)

const (
	jobStart  = "events.start"
	jobEnd    = "events.end"
	jobRemind = "events.remind"

	draftTTL    = 15 * time.Minute
	maxDuration = 7 * 24 * time.Hour

	// pingsPerMessage keeps reminders under Discord's limits of 2000 characters and 100 mentions.
	pingsPerMessage = 50
	// maxListed events fit in an embed even if all have the longest names and rules.
	maxListed = 10
)

var (
	errFormExpired = app.Errorf("This form expired. Please run `/event create` again.")
	errNoName      = app.Errorf("An event needs a name.")
)

type Module struct {
	app   *app.App
	store *Store
	mu    app.GuildLocks // held by everything that changes a series, so changes never overwrite each other

	draftsMu sync.Mutex
	drafts   map[string]draft
}

// draft holds /event create options while the user fills in the modal.
type draft struct {
	channelID  snowflake.ID
	location   string
	tz         string
	tzSource   string // shown in the form: why this timezone was picked
	customRule string // raw RRULE from custom_repeat; replaces the Repeat dropdown
	pingRole   snowflake.ID
	reminders  []int
	announce   snowflake.ID
	created    time.Time
	typed      typed
}

// typed is what the user filled in, kept so a mistake doesn't make them type it all again.
type typed struct{ title, start, duration, repeat, description string }

func New(a *app.App) *Module {
	return &Module{app: a, store: &Store{db: a.DB}, drafts: map[string]draft{}}
}

func (m *Module) Name() string { return "events" }

func seriesOpt(desc string) discord.ApplicationCommandOption {
	return discord.ApplicationCommandOptionInt{Name: "event", Description: desc, Required: true, Autocomplete: true}
}

func (m *Module) Commands() []discord.ApplicationCommandCreate {
	return []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{
			Name: "event", Description: "Plan one-off or repeating events with sign-ups and reminders",
			Contexts: app.GuildOnly, DefaultMemberPermissions: app.Perms(discord.PermissionManageEvents),
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionSubCommand{
					Name: "create", Description: "Create an event (opens a form)",
					Options: []discord.ApplicationCommandOption{
						discord.ApplicationCommandOptionChannel{Name: "channel", Description: "Voice or stage channel (omit for an external event)",
							ChannelTypes: []discord.ChannelType{discord.ChannelTypeGuildVoice, discord.ChannelTypeGuildStageVoice}},
						discord.ApplicationCommandOptionString{Name: "location", Description: "Location for external events (e.g. a URL or place)", MaxLength: app.Ptr(100)},
						discord.ApplicationCommandOptionString{Name: "timezone", Description: "Timezone you type the start in (default: yours from /timezone set, else the server's)", Autocomplete: true},
						discord.ApplicationCommandOptionRole{Name: "ping_role", Description: "Role to ping in reminders"},
						discord.ApplicationCommandOptionString{Name: "reminders", Description: "When to remind, e.g. '1d, 15m' (default) or 'none'"},
						discord.ApplicationCommandOptionString{Name: "custom_repeat", Description: "Advanced: RRULE like FREQ=WEEKLY;BYDAY=MO,WE (replaces the Repeat dropdown)", MaxLength: app.Ptr(200)},
					},
				},
				discord.ApplicationCommandOptionSubCommand{Name: "list", Description: "List upcoming events"},
				discord.ApplicationCommandOptionSubCommand{Name: "info", Description: "Show an event and its RSVPs",
					Options: []discord.ApplicationCommandOption{seriesOpt("Event")}},
				discord.ApplicationCommandOptionSubCommand{
					Name: "edit", Description: "Edit an event series",
					Options: []discord.ApplicationCommandOption{
						seriesOpt("Event to edit"),
						discord.ApplicationCommandOptionString{Name: "name", Description: "New name", MaxLength: app.Ptr(100)},
						discord.ApplicationCommandOptionString{Name: "description", Description: "New description", MaxLength: app.Ptr(1000)},
						discord.ApplicationCommandOptionString{Name: "start", Description: "New start in the event's timezone: 19:30, friday 9am or YYYY-MM-DD HH:MM"},
						discord.ApplicationCommandOptionString{Name: "duration", Description: "New duration, e.g. 1h30m"},
						discord.ApplicationCommandOptionString{Name: "repeat", Description: "New repeat, counted from the next occurrence", Choices: repeatChoices()},
						discord.ApplicationCommandOptionChannel{Name: "channel", Description: "New voice or stage channel",
							ChannelTypes: []discord.ChannelType{discord.ChannelTypeGuildVoice, discord.ChannelTypeGuildStageVoice}},
						discord.ApplicationCommandOptionString{Name: "location", Description: "New location (external events)", MaxLength: app.Ptr(100)},
						discord.ApplicationCommandOptionRole{Name: "ping_role", Description: "New reminder ping role"},
						discord.ApplicationCommandOptionBool{Name: "no_ping", Description: "Stop pinging a role in reminders"},
						discord.ApplicationCommandOptionChannel{Name: "reminder_channel", Description: "New channel for reminders (at first: where the event was created)",
							ChannelTypes: []discord.ChannelType{discord.ChannelTypeGuildText, discord.ChannelTypeGuildNews}},
						discord.ApplicationCommandOptionString{Name: "reminders", Description: "New reminders, e.g. '1d, 1h' or 'none'"},
					},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "cancel", Description: "Cancel the next occurrence or the whole series",
					Options: []discord.ApplicationCommandOption{
						seriesOpt("Event to cancel"),
						discord.ApplicationCommandOptionString{Name: "scope", Description: "What to cancel", Required: true, Choices: []discord.ApplicationCommandOptionChoiceString{
							{Name: "Only the next occurrence", Value: "next"}, {Name: "The entire series", Value: "series"},
						}},
					},
				},
			},
		},
	}
}

func (m *Module) Register(r handler.Router) {
	r.Route("/event", func(r handler.Router) {
		r.SlashCommand("/create", m.create)
		r.SlashCommand("/list", m.list)
		r.SlashCommand("/info", m.info)
		r.SlashCommand("/edit", m.edit)
		r.SlashCommand("/cancel", m.cancel)
		r.Autocomplete("/create", app.TimezoneAutocomplete("timezone"))
		for _, sub := range []string{"/info", "/edit", "/cancel"} {
			r.Autocomplete(sub, m.autocompleteSeries)
		}
	})
	r.Modal("/event-create/{nonce}", m.createSubmit)
	r.ButtonComponent("/event-fix/{nonce}", m.createFix)
	r.ButtonComponent("/event-rsvp/{series}/{occ}/{status}", m.rsvp)
}

func (m *Module) Jobs() map[string]scheduler.HandlerFunc {
	return map[string]scheduler.HandlerFunc{
		jobStart:  m.runStart,
		jobEnd:    m.runEnd,
		jobRemind: m.runRemind,
	}
}

// ---- create ----

func (m *Module) create(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	// Checked before the form opens, so nobody fills it in for nothing.
	if p := e.AppPermissions(); p != nil && !p.Has(discord.PermissionManageEvents) && !p.Has(discord.PermissionCreateEvents) {
		return app.Errorf("I need the **Manage Events** permission to create events.")
	}
	// Dates are typed in the creator's own timezone; Discord timestamps then show them
	// in every viewer's local time.
	tz, src, err := m.app.UserTimezone(e.Ctx, *e.GuildID(), e.User().ID)
	if err != nil {
		return err
	}
	dr := draft{tz: tz, reminders: []int{1440, 15}, announce: e.Channel().ID(),
		typed: typed{duration: "1h", repeat: "none"}}
	dr.tzSource = "your timezone"
	if src == app.TZServer {
		dr.tzSource = "server timezone. Set yours with /timezone set"
	}
	if ch, ok := d.OptChannel("channel"); ok {
		dr.channelID = ch.ID
	}
	dr.location = strings.TrimSpace(d.String("location"))
	if dr.channelID == 0 && dr.location == "" {
		return app.Errorf("Pick a voice/stage `channel`, or give a `location` for an external event.")
	}
	if tz, ok := d.OptString("timezone"); ok {
		if !app.ValidTimezone(tz) {
			return app.Errorf("Unknown timezone %q. Use an IANA name like `America/New_York`.", tz)
		}
		dr.tz = tz
		dr.tzSource = "from the timezone option"
	}
	if raw, ok := d.OptString("custom_repeat"); ok && strings.TrimSpace(raw) != "" {
		// Raw rules don't depend on the start date, so they can be validated before the form opens.
		rule, err := NormalizeRecurrence(raw, time.Now())
		if err != nil {
			return app.Errorf("%v", err)
		}
		if rule == "" {
			return app.Errorf("`custom_repeat` must be an RRULE such as `FREQ=WEEKLY;BYDAY=MO,WE`. For simple repeats use the dropdown in the form.")
		}
		dr.customRule = rule
	}
	dr.pingRole = d.Snowflake("ping_role")
	if err := checkPing(e, dr.pingRole); err != nil {
		return err
	}
	if r, ok := d.OptString("reminders"); ok {
		rem, err := ParseReminders(r, app.ParseDuration)
		if err != nil {
			return app.Errorf("Invalid reminders: %v", err)
		}
		dr.reminders = rem
	}

	nonce := e.ID().String()
	m.keepDraft(nonce, dr)
	return e.Modal(createForm(nonce, dr))
}

// checkPing makes sure reminders can ping the role, and that whoever asks for @everyone may use it.
func checkPing(e *handler.CommandEvent, roleID snowflake.ID) error {
	everyone := roleID == *e.GuildID()
	if everyone && !e.Member().Permissions.Has(discord.PermissionMentionEveryone) {
		return app.Errorf("You need the **Mention Everyone** permission to have me ping everyone.")
	}
	role, ok := e.Client().Caches.Role(*e.GuildID(), roleID)
	if p := e.AppPermissions(); ok && p != nil && !p.Has(discord.PermissionMentionEveryone) && (everyone || !role.Mentionable) {
		if everyone {
			return app.Errorf("I need the **Mention Everyone** permission to ping everyone.")
		}
		return app.Errorf("I can't ping %s. Allow anyone to mention that role (Server Settings → Roles), or give me **Mention Everyone**.", role.Mention())
	}
	return nil
}

// pingMention is how the series' role is written in a message.
func (s *Series) pingMention() string {
	if s.PingRole == s.GuildID { // @everyone is a role too, but is mentioned differently
		return "@everyone"
	}
	return discord.RoleMention(s.PingRole)
}

func (m *Module) keepDraft(nonce string, dr draft) {
	dr.created = time.Now()
	m.draftsMu.Lock()
	defer m.draftsMu.Unlock()
	for k, v := range m.drafts {
		if time.Since(v.created) > draftTTL {
			delete(m.drafts, k)
		}
	}
	m.drafts[nonce] = dr
}

func createForm(nonce string, dr draft) discord.ModalCreate {
	example := time.Now().In(mustLoc(dr.tz)).Add(48*time.Hour).Format("2006-01-02") + " 19:00"
	modal := discord.NewModalCreate("/event-create/"+nonce, "Create event").
		AddLabel("Title", discord.NewShortTextInput("title").WithValue(dr.typed.title).WithMaxLength(100).WithRequired(true)).
		AddComponents(discord.NewLabel("Start: a date and time, or friday 19:30", discord.NewShortTextInput("start").WithValue(dr.typed.start).WithPlaceholder(example).WithRequired(true)).
			WithDescription(app.Truncate("In "+dr.tz+" ("+dr.tzSource+")", 100))).
		AddLabel("Duration (e.g. 1h, 90m, 2h30m)", discord.NewShortTextInput("duration").WithValue(dr.typed.duration).WithRequired(true))
	if dr.customRule == "" {
		modal = modal.AddLabel("Repeat", repeatMenu(dr.typed.repeat))
	}
	return modal.AddLabel("Description", discord.NewParagraphTextInput("description").WithValue(dr.typed.description).WithMaxLength(1000).WithRequired(false))
}

// repeatOptions are the dropdown choices; values are NormalizeRecurrence presets.
var repeatOptions = []struct{ value, label, desc string }{
	{"none", "Does not repeat", "A one-off event"},
	{"daily", "Daily", "Every day at the start time"},
	{"weekdays", "Every weekday", "Monday to Friday"},
	{"weekly", "Weekly", "Every week on the start date's weekday"},
	{"biweekly", "Every 2 weeks", "Every other week on the start date's weekday"},
	{"monthly-nth", "Monthly (same weekday)", "e.g. every 2nd Tuesday, based on the start date"},
	{"monthly", "Monthly (same date)", "e.g. every 15th; skips months without that date"},
	{"yearly", "Yearly", "Every year on the start date"},
}

func repeatChoices() []discord.ApplicationCommandOptionChoiceString {
	choices := make([]discord.ApplicationCommandOptionChoiceString, len(repeatOptions))
	for i, o := range repeatOptions {
		choices[i] = discord.ApplicationCommandOptionChoiceString{Name: o.label, Value: o.value}
	}
	return choices
}

func repeatMenu(chosen string) discord.StringSelectMenuComponent {
	opts := make([]discord.StringSelectMenuOption, len(repeatOptions))
	for i, o := range repeatOptions {
		opts[i] = discord.NewStringSelectMenuOption(o.label, o.value).WithDescription(o.desc).WithDefault(o.value == chosen)
	}
	return discord.NewStringSelectMenu("repeat", "How often?", opts...).WithMinValues(1).WithMaxValues(1)
}

func (m *Module) createSubmit(e *handler.ModalEvent) error {
	nonce := e.Vars["nonce"]
	m.draftsMu.Lock()
	dr, ok := m.drafts[nonce]
	delete(m.drafts, nonce)
	m.draftsMu.Unlock()
	if !ok {
		return errFormExpired
	}
	dr.typed = typed{title: strings.TrimSpace(e.Data.Text("title")), start: e.Data.Text("start"), duration: e.Data.Text("duration"),
		repeat: "none", description: strings.TrimSpace(e.Data.Text("description"))}
	if v := e.Data.StringValues("repeat"); len(v) > 0 {
		dr.typed.repeat = v[0]
	}
	s, err := dr.series()
	if err != nil {
		return e.CreateMessage(m.createFailed(nonce, dr, err))
	}
	s.GuildID, s.CreatorID = *e.GuildID(), e.User().ID

	if err := e.DeferCreateMessage(false); err != nil {
		return err
	}
	ev, err := m.createDiscordEvent(s)
	if err != nil {
		if app.Explain(err).Internal {
			return err
		}
		_ = e.DeleteInteractionResponse() // the public "thinking…"
		_, err = e.CreateFollowupMessage(m.createFailed(nonce, dr, err))
		return err
	}
	s.DiscordEventID = ev.ID
	if err := m.store.Create(e.Ctx, s); err != nil {
		_ = m.app.Client.Rest.DeleteGuildScheduledEvent(s.GuildID, ev.ID)
		return err
	}
	if err := m.scheduleOccurrence(e.Ctx, s); err != nil { // it would never start, remind or repeat
		_ = m.app.Scheduler.CancelPrefix(e.Ctx, fmt.Sprintf("event:%d:", s.ID))
		_ = m.store.Delete(e.Ctx, s.ID)
		_ = m.app.Client.Rest.DeleteGuildScheduledEvent(s.GuildID, ev.ID)
		return err
	}
	_, err = e.UpdateInteractionResponse(discord.MessageUpdate{
		Content:    app.Ptr("📅 Event created! " + eventURL(s)),
		Embeds:     &[]discord.Embed{m.seriesEmbed(e.Ctx, s)},
		Components: &[]discord.LayoutComponent{rsvpRow(s)},
	})
	return err
}

// createFailed explains what went wrong and keeps what was typed. Discord doesn't let a form answer with a form, so a
// button opens it again.
func (m *Module) createFailed(nonce string, dr draft, err error) discord.MessageCreate {
	m.keepDraft(nonce, dr)
	ex := app.Explain(err)
	return discord.MessageCreate{
		Embeds:     []discord.Embed{{Title: "Couldn't create the event", Description: strings.TrimSpace(ex.Message + " " + ex.Hint), Color: app.ColorError}},
		Components: []discord.LayoutComponent{discord.NewActionRow(discord.NewPrimaryButton("Fix it", "/event-fix/"+nonce))},
		Flags:      discord.MessageFlagEphemeral,
	}
}

// createFix opens the form again with what was typed.
func (m *Module) createFix(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	m.draftsMu.Lock()
	dr, ok := m.drafts[e.Vars["nonce"]]
	m.draftsMu.Unlock()
	if !ok {
		return errFormExpired
	}
	return e.Modal(createForm(e.Vars["nonce"], dr))
}

// series checks what was typed and turns it into an event.
func (dr draft) series() (*Series, error) {
	if dr.typed.title == "" {
		return nil, errNoName
	}
	start, err := ParseStart(dr.typed.start, mustLoc(dr.tz))
	if err != nil {
		return nil, app.Errorf("%v", err)
	}
	if !start.After(time.Now().Add(time.Minute)) {
		return nil, app.Errorf("The start time must be in the future.")
	}
	dur, err := app.ParseDuration(dr.typed.duration)
	if err != nil {
		return nil, app.Errorf("Invalid duration: %v", err)
	}
	if dur > maxDuration {
		return nil, app.Errorf("Events can last at most 7 days.")
	}
	rule := dr.customRule
	if rule == "" {
		if rule, err = NormalizeRecurrence(dr.typed.repeat, start); err != nil {
			return nil, app.Errorf("%v", err)
		}
	}
	if err := checkStart(rule, start); err != nil {
		return nil, err
	}
	return &Series{
		Name: dr.typed.title, Description: dr.typed.description, ChannelID: dr.channelID, Location: dr.location,
		Duration: dur, RRule: rule, TZ: dr.tz, DTStart: start, NextStart: start,
		AnnounceChannel: dr.announce, PingRole: dr.pingRole, Reminders: dr.reminders,
	}, nil
}

// checkStart makes sure the start itself is an occurrence (e.g. BYDAY=MO with a Tuesday start would skip it).
func checkStart(rule string, start time.Time) error {
	if rule == "" {
		return nil
	}
	r, err := Rule(rule, start)
	if err != nil {
		return app.Errorf("Invalid recurrence: %v", err)
	}
	switch first := r.After(start, true); {
	case first.IsZero():
		return app.Errorf("The repeat rule has already ended by then.")
	case !first.Equal(start):
		return app.Errorf("The start time doesn't match the repeat rule. The first matching time would be %s.", app.Timestamp(first, "F"))
	}
	return nil
}

// createDiscordEvent creates the native scheduled event for s.NextStart.
func (m *Module) createDiscordEvent(s *Series) (*discord.GuildScheduledEvent, error) {
	end := s.NextEnd()
	create := discord.GuildScheduledEventCreate{
		Name:               s.Name,
		Description:        s.Description,
		PrivacyLevel:       discord.ScheduledEventPrivacyLevelGuildOnly,
		ScheduledStartTime: s.NextStart,
		ScheduledEndTime:   &end,
	}
	if s.ChannelID != 0 {
		create.ChannelID = s.ChannelID
		create.EntityType = m.entityType(s.ChannelID)
	} else {
		create.EntityType = discord.ScheduledEventEntityTypeExternal
		create.EntityMetaData = &discord.EntityMetaData{Location: s.Location}
	}
	ev, err := m.app.Client.Rest.CreateGuildScheduledEvent(s.GuildID, create)
	if err != nil {
		if app.IsForbidden(err) {
			return nil, app.Errorf("I need the **Manage Events** permission (and access to the channel) to create events.")
		}
		return nil, fmt.Errorf("create scheduled event: %w", err)
	}
	return ev, nil
}

func (m *Module) entityType(channelID snowflake.ID) discord.ScheduledEventEntityType {
	if ch, ok := m.app.Client.Caches.Channel(channelID); ok && ch.Type() == discord.ChannelTypeGuildStageVoice {
		return discord.ScheduledEventEntityTypeStageInstance
	}
	return discord.ScheduledEventEntityTypeVoice
}

func jobKey(seriesID int64, kind string) string { return fmt.Sprintf("event:%d:%s", seriesID, kind) }

type occurrencePayload struct {
	SeriesID   int64 `json:"series_id"`
	Occurrence int64 `json:"occurrence"`
	Minutes    int   `json:"minutes,omitempty"`
}

// scheduleOccurrence (re)schedules the start/end/reminder jobs for s.NextStart.
func (m *Module) scheduleOccurrence(ctx context.Context, s *Series) error {
	if err := m.app.Scheduler.CancelPrefix(ctx, fmt.Sprintf("event:%d:", s.ID)); err != nil {
		return err
	}
	opts := func(kind string) scheduler.ScheduleOpts {
		return scheduler.ScheduleOpts{GuildID: s.GuildID, Key: jobKey(s.ID, kind)}
	}
	p := occurrencePayload{SeriesID: s.ID, Occurrence: s.NextStart.Unix()}
	if _, err := m.app.Scheduler.Schedule(ctx, jobStart, s.NextStart, p, opts("start")); err != nil {
		return err
	}
	if _, err := m.app.Scheduler.Schedule(ctx, jobEnd, s.NextEnd(), p, opts("end")); err != nil {
		return err
	}
	now := time.Now()
	for _, mins := range s.Reminders {
		at := s.NextStart.Add(-time.Duration(mins) * time.Minute)
		if at.Before(now) {
			continue
		}
		rp := p
		rp.Minutes = mins
		if _, err := m.app.Scheduler.Schedule(ctx, jobRemind, at, rp, opts("remind:"+strconv.Itoa(mins))); err != nil {
			return err
		}
	}
	return nil
}

// current is loadForJob after following what Discord says now, in case a change was missed while the bot was offline.
// newEnd reports that the occurrence now ends at another time, for which new jobs were scheduled.
func (m *Module) current(ctx context.Context, job scheduler.Job) (s *Series, p occurrencePayload, newEnd, ok bool, err error) {
	before, _, ok, err := m.loadForJob(ctx, job)
	if !ok || err != nil {
		return nil, p, false, false, err
	}
	end := before.NextEnd()
	if err := m.follow(ctx, before); err != nil {
		return nil, p, false, false, err
	}
	s, p, ok, err = m.loadForJob(ctx, job)
	return s, p, ok && !s.NextEnd().Equal(end), ok, err
}

// loadForJob returns the series if it is still active and on the given occurrence.
func (m *Module) loadForJob(ctx context.Context, job scheduler.Job) (*Series, occurrencePayload, bool, error) {
	var p occurrencePayload
	if err := job.Decode(&p); err != nil {
		return nil, p, false, nil
	}
	s, err := m.store.Get(ctx, p.SeriesID)
	if err != nil {
		return nil, p, false, err
	}
	if s == nil || s.Status != StatusActive || s.NextStart.Unix() != p.Occurrence {
		return nil, p, false, nil // stale job
	}
	return s, p, true, nil
}

func (m *Module) runStart(ctx context.Context, job scheduler.Job) error {
	defer m.mu.Lock(job.GuildID)()
	s, _, _, ok, err := m.current(ctx, job)
	if !ok || err != nil {
		return err
	}
	// Voice/stage events must be started explicitly; external events too. Best effort.
	status := discord.ScheduledEventStatusActive
	if _, err := m.app.Client.Rest.UpdateGuildScheduledEvent(s.GuildID, s.DiscordEventID,
		discord.GuildScheduledEventUpdate{Status: &status}); err != nil {
		m.app.Logger.Warn("start scheduled event", slog.Any("err", err), slog.Int64("series", s.ID))
	}
	return nil
}

// Start gives events that got stuck another chance.
func (m *Module) Start() error {
	ctx := context.Background()
	stuck, err := m.store.Stuck(ctx)
	if err != nil {
		return err
	}
	for _, s := range stuck {
		if err := m.scheduleOccurrence(ctx, &s); err != nil {
			return err
		}
	}
	return nil
}

func (m *Module) runEnd(ctx context.Context, job scheduler.Job) error {
	err := m.end(ctx, job)
	var refused *app.UserError // the bot lacks a permission
	if job.Attempts > 0 || !errors.As(err, &refused) && !app.IsInvalid(err) && !app.IsNotFound(err) {
		return err
	}
	// Retrying won't help until someone does something, so tell them, once.
	if s, _, ok, _ := m.loadForJob(ctx, job); ok && s.AnnounceChannel != 0 {
		_, _ = m.app.Client.Rest.CreateMessage(s.AnnounceChannel, discord.MessageCreate{
			Content: fmt.Sprintf("⚠️ I couldn't create the next **%s**. %s\nI'll keep trying for a few hours. To stop it, use `/event cancel`.",
				s.Name, app.Explain(err).Message),
			AllowedMentions: &discord.AllowedMentions{},
		})
	}
	return err
}

func (m *Module) end(ctx context.Context, job scheduler.Job) error {
	defer m.mu.Lock(job.GuildID)()
	s, _, newEnd, ok, err := m.current(ctx, job)
	if !ok || newEnd || err != nil {
		return err
	}
	status := discord.ScheduledEventStatusCompleted
	if _, err := m.app.Client.Rest.UpdateGuildScheduledEvent(s.GuildID, s.DiscordEventID,
		discord.GuildScheduledEventUpdate{Status: &status}); err != nil && !app.IsNotFound(err) {
		// Discord only allows completing active events; if it never started, delete it instead.
		_ = m.app.Client.Rest.DeleteGuildScheduledEvent(s.GuildID, s.DiscordEventID)
	}
	return m.advance(ctx, s)
}

// advance moves the series to its next occurrence that is still to come, creating the Discord event for it.
func (m *Module) advance(ctx context.Context, s *Series) error {
	next, ok, err := NextOccurrence(s.RRule, s.DTStartLocal(), maxTime(time.Now(), s.Slot))
	if err != nil {
		m.app.Logger.Error("bad recurrence rule", slog.Any("err", err), slog.Int64("series", s.ID))
		ok = false
	}
	if !ok {
		s.Status = StatusEnded
		s.DiscordEventID = 0
		return m.store.Save(ctx, s)
	}
	before := *s
	s.NextStart, s.Slot = next, next
	ev, err := m.createDiscordEvent(s)
	if err != nil {
		return err // retried by the scheduler
	}
	s.DiscordEventID = ev.ID
	if err := m.store.Save(ctx, s); err != nil { // the next attempt creates another
		_ = m.app.Client.Rest.DeleteGuildScheduledEvent(s.GuildID, ev.ID)
		return err
	}
	if err := m.scheduleOccurrence(ctx, s); err != nil {
		// Go back, or trying again would do nothing (the timer) or skip another occurrence (/event cancel).
		*s = before
		_ = m.store.Save(ctx, s)
		_ = m.scheduleOccurrence(ctx, s)
		_ = m.app.Client.Rest.DeleteGuildScheduledEvent(s.GuildID, ev.ID)
		return err
	}
	return nil
}

func (m *Module) runRemind(ctx context.Context, job scheduler.Job) error {
	defer m.mu.Lock(job.GuildID)()
	s, p, _, ok, err := m.current(ctx, job)
	if !ok || err != nil || s.AnnounceChannel == 0 || time.Now().After(s.NextStart) { // too late to remind anyone
		return err
	}
	rsvps, err := m.store.RSVPs(ctx, s.ID, s.NextStart)
	if err != nil {
		return err
	}
	going := rsvps["going"]
	first := going[:min(pingsPerMessage, len(going))]
	content := fmt.Sprintf("⏰ **%s** starts %s! %s\n", s.Name, app.Timestamp(s.NextStart, "R"), eventURL(s))
	allowed := &discord.AllowedMentions{Users: first}
	if s.PingRole != 0 {
		content += s.pingMention() + " "
		if s.PingRole == s.GuildID {
			allowed.Parse = []discord.AllowedMentionType{discord.AllowedMentionTypeEveryone}
		} else {
			allowed.Roles = []snowflake.ID{s.PingRole}
		}
	}
	content += pings(first)
	_, err = m.app.Client.Rest.CreateMessage(s.AnnounceChannel, discord.MessageCreate{
		Content:         content,
		Embeds:          []discord.Embed{m.seriesEmbed(ctx, s)},
		Components:      []discord.LayoutComponent{rsvpRow(s)},
		AllowedMentions: allowed,
	})
	if app.IsForbidden(err) || app.IsNotFound(err) {
		m.app.Logger.Warn("can't post event reminder", slog.Int64("series", s.ID), slog.Int("minutes", p.Minutes))
		if dm, err := m.app.Client.Rest.CreateDMChannel(s.CreatorID); err == nil { // best effort: they may not accept DMs
			_, _ = m.app.Client.Rest.CreateMessage(dm.ID(), discord.MessageCreate{Content: fmt.Sprintf(
				"⚠️ I couldn't post the reminder for your event **%s** (#%d): its channel was deleted, or I can't post there any more. Pick another one with `/event edit reminder_channel`.",
				s.Name, s.ID)})
		}
		return nil
	}
	if err != nil {
		return err
	}
	for more := range slices.Chunk(going[len(first):], pingsPerMessage) {
		// Not returned: a retry would ping everyone in the first message again.
		if _, err := m.app.Client.Rest.CreateMessage(s.AnnounceChannel, discord.MessageCreate{
			Content: pings(more), AllowedMentions: &discord.AllowedMentions{Users: more},
		}); err != nil {
			m.app.Logger.Warn("event reminder pings", slog.Any("err", err), slog.Int64("series", s.ID))
		}
	}
	return nil
}

func pings(ids []snowflake.ID) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = discord.UserMention(id)
	}
	return strings.Join(parts, " ")
}

// ---- list / info ----

func (m *Module) list(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	series, err := m.store.Active(e.Ctx, *e.GuildID())
	if err != nil {
		return err
	}
	if len(series) == 0 {
		return e.CreateMessage(app.Ephemeral("No upcoming events. Create one with `/event create`."))
	}
	var b strings.Builder
	for i, s := range series {
		if i == maxListed {
			fmt.Fprintf(&b, "…and %d more. See the server's Events list.", len(series)-i)
			break
		}
		fmt.Fprintf(&b, "**%s** · `#%d`\n%s · %s · %s\n\n", s.Name, s.ID, app.Timestamp(s.NextStart, "F"),
			app.Timestamp(s.NextStart, "R"), DescribeRecurrence(s.RRule))
	}
	return e.CreateMessage(discord.MessageCreate{Embeds: []discord.Embed{{
		Title: "Upcoming events", Description: b.String(), Color: app.ColorInfo,
	}}, Flags: discord.MessageFlagEphemeral})
}

func (m *Module) info(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	s, err := m.seriesFromOption(e, d)
	if err != nil {
		return err
	}
	return e.CreateMessage(discord.MessageCreate{
		Content:    eventURL(s),
		Embeds:     []discord.Embed{m.seriesEmbed(e.Ctx, s)},
		Components: []discord.LayoutComponent{rsvpRow(s)},
		Flags:      discord.MessageFlagEphemeral,
	})
}

func (m *Module) seriesFromOption(e *handler.CommandEvent, d discord.SlashCommandInteractionData) (*Series, error) {
	s, err := m.store.GetInGuild(e.Ctx, *e.GuildID(), int64(d.Int("event")))
	if err != nil {
		return nil, err
	}
	if s == nil || s.Status != StatusActive {
		return nil, app.Errorf("Event not found (it may have ended or been cancelled).")
	}
	return s, nil
}

func (m *Module) seriesEmbed(ctx context.Context, s *Series) discord.Embed {
	where := s.Location
	if s.ChannelID != 0 {
		where = discord.ChannelMention(s.ChannelID)
	}
	reminders := "none"
	if len(s.Reminders) > 0 {
		parts := make([]string, len(s.Reminders))
		for i, mins := range s.Reminders {
			parts[i] = app.FormatDuration(time.Duration(mins) * time.Minute)
		}
		reminders = strings.Join(parts, ", ") + " before, in " + discord.ChannelMention(s.AnnounceChannel)
		if s.PingRole != 0 {
			reminders += ", pinging " + s.pingMention()
		}
	}
	fields := []discord.EmbedField{
		{Name: "When", Value: fmt.Sprintf("%s (%s)\nLocal: %s %s", app.Timestamp(s.NextStart, "F"), app.Timestamp(s.NextStart, "R"),
			s.NextStart.In(s.Loc()).Format("Mon Jan 2, 15:04"), s.TZ), Inline: app.Ptr(false)},
		{Name: "Duration", Value: app.FormatDuration(s.Duration), Inline: app.Ptr(true)},
		{Name: "Repeats", Value: DescribeRecurrence(s.RRule), Inline: app.Ptr(true)},
		{Name: "Where", Value: where, Inline: app.Ptr(true)},
		{Name: "Reminders", Value: reminders, Inline: app.Ptr(true)},
	}
	if rsvps, err := m.store.RSVPs(ctx, s.ID, s.NextStart); err == nil {
		fields = append(fields, discord.EmbedField{
			Name: "RSVPs", Value: fmt.Sprintf("✅ %s\n🤔 %s", mentionList(rsvps["going"]), mentionList(rsvps["maybe"])),
		})
	}
	return discord.Embed{
		Title: s.Name, Description: s.Description, Color: app.ColorInfo, Fields: fields,
		Footer: &discord.EmbedFooter{Text: fmt.Sprintf("Event #%d", s.ID)},
	}
}

func mentionList(ids []snowflake.ID) string {
	if len(ids) == 0 {
		return "*nobody yet*"
	}
	const limit = 20
	parts := make([]string, 0, min(len(ids), limit))
	for i, id := range ids {
		if i == limit {
			break
		}
		parts = append(parts, discord.UserMention(id))
	}
	s := strings.Join(parts, " ")
	if len(ids) > limit {
		s += fmt.Sprintf(" +%d more", len(ids)-limit)
	}
	return s
}

func eventURL(s *Series) string {
	if s.DiscordEventID == 0 {
		return ""
	}
	return fmt.Sprintf("https://discord.com/events/%d/%d", s.GuildID, s.DiscordEventID)
}

func rsvpRow(s *Series) discord.LayoutComponent {
	base := fmt.Sprintf("/event-rsvp/%d/%d/", s.ID, s.NextStart.Unix())
	return discord.NewActionRow(
		discord.NewSuccessButton("Going", base+"going"),
		discord.NewSecondaryButton("Maybe", base+"maybe"),
		discord.NewDangerButton("Can't make it", base+"no"),
	)
}

func (m *Module) rsvp(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	seriesID, _ := strconv.ParseInt(e.Vars["series"], 10, 64)
	occ, _ := strconv.ParseInt(e.Vars["occ"], 10, 64)
	status := e.Vars["status"]
	s, err := m.store.Get(e.Ctx, seriesID)
	if err != nil {
		return err
	}
	if s == nil || s.Status != StatusActive || s.NextStart.Unix() != occ {
		return app.Errorf("This occurrence has already happened or was cancelled.")
	}
	if err := m.store.SetRSVP(e.Ctx, s.ID, s.NextStart, e.User().ID, status); err != nil {
		return err
	}
	label := map[string]string{"going": "✅ You're going", "maybe": "🤔 Marked as maybe", "no": "❌ Marked as not going"}[status]
	if e.Message.Flags.Has(discord.MessageFlagEphemeral) { // from /event info: only an answer can change it
		return e.UpdateMessage(discord.MessageUpdate{
			Content: app.Ptr(label + ".\n" + eventURL(s)), Embeds: &[]discord.Embed{m.seriesEmbed(e.Ctx, s)},
		})
	}
	// Updating the RSVP list is the answer itself: Discord slows down other edits when many people answer at once.
	if err := e.UpdateMessage(discord.MessageUpdate{Embeds: &[]discord.Embed{m.seriesEmbed(e.Ctx, s)}}); err != nil {
		return err
	}
	_, err = e.CreateFollowupMessage(app.Ephemeral("%s to **%s** on %s.", label, s.Name, app.Timestamp(s.NextStart, "F")))
	return err
}

// ---- edit / cancel ----

func (m *Module) edit(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	// Both asking Discord and waiting for the lock can take longer than the 3 seconds there are to answer.
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	defer m.mu.Lock(*e.GuildID())()
	s, err := m.seriesFromOption(e, d)
	if err != nil {
		return err
	}
	// Start from what Discord says now. If someone deleted the event there, a repeating one is
	// now on its next occurrence, and a one-off has ended and isn't found below.
	if err := m.follow(e.Ctx, s); err != nil {
		return err
	}
	if s, err = m.seriesFromOption(e, d); err != nil {
		return err
	}
	old := s.NextStart
	anchored := false // the rule starts over from the next occurrence
	underway := !old.After(time.Now())
	update := discord.GuildScheduledEventUpdate{}
	reschedule := false
	if v, ok := d.OptString("name"); ok {
		if s.Name = strings.TrimSpace(v); s.Name == "" {
			return errNoName
		}
		update.Name = s.Name
	}
	if v, ok := d.OptString("description"); ok {
		s.Description = strings.TrimSpace(v)
		update.Description = &s.Description
	}
	if v, ok := d.OptString("location"); ok {
		if s.ChannelID != 0 {
			return app.Errorf("Location only applies to external events.")
		}
		if s.Location = strings.TrimSpace(v); s.Location == "" {
			return app.Errorf("The location can't be empty.")
		}
		update.EntityMetaData = &discord.EntityMetaData{Location: s.Location}
	}
	if ch, ok := d.OptChannel("channel"); ok {
		if s.ChannelID == 0 {
			return app.Errorf("This event is at a location, not in a channel. Create a new event to move it into one.")
		}
		if underway {
			return app.Errorf("This event is under way. Change its channel once it has ended.")
		}
		s.ChannelID = ch.ID
		update.ChannelID, update.EntityType = &s.ChannelID, app.Ptr(m.entityType(s.ChannelID))
	}
	if v, ok := d.OptString("start"); ok {
		// A time without a day keeps the event's own day.
		start, err := ParseStart(s.NextStart.In(s.Loc()).Format(time.DateOnly)+" "+strings.TrimSpace(v), s.Loc())
		if err != nil {
			start, err = ParseStart(v, s.Loc())
		}
		if err != nil {
			return app.Errorf("%v", err)
		}
		if underway {
			return app.Errorf("This event is under way. Change its start once it has ended.")
		}
		if !start.After(time.Now().Add(time.Minute)) {
			return app.Errorf("The start time must be in the future.")
		}
		s.DTStart, s.NextStart, s.Slot = start, start, start
		anchored = true
		end := s.NextEnd()
		update.ScheduledStartTime, update.ScheduledEndTime = &s.NextStart, &end
		reschedule = true
	}
	if v, ok := d.OptString("repeat"); ok {
		s.DTStart, s.Slot = s.NextStart, s.NextStart
		anchored = true
		if s.RRule, err = NormalizeRecurrence(v, s.DTStartLocal()); err != nil {
			return app.Errorf("%v", err)
		}
	}
	if anchored {
		if err := checkStart(s.RRule, s.DTStartLocal()); err != nil {
			return err
		}
	}
	if v, ok := d.OptString("duration"); ok {
		dur, err := app.ParseDuration(v)
		if err != nil {
			return app.Errorf("Invalid duration: %v", err)
		}
		if dur > maxDuration {
			return app.Errorf("Events can last at most 7 days.")
		}
		s.Duration = dur
		end := s.NextEnd()
		update.ScheduledEndTime = &end
		reschedule = true
	}
	if r, ok := d.OptRole("ping_role"); ok {
		if err := checkPing(e, r.ID); err != nil {
			return err
		}
		s.PingRole = r.ID
	}
	if d.Bool("no_ping") {
		s.PingRole = 0
	}
	if id, ok := d.OptSnowflake("reminder_channel"); ok {
		if err := app.CheckPostable(e.Client(), s.GuildID, id); err != nil {
			return err
		}
		const need = discord.PermissionViewChannel | discord.PermissionSendMessages
		if ch, ok := d.OptChannel("reminder_channel"); ok && !ch.Permissions.Has(need) { // the member's own, from Discord
			return app.Errorf("You can't post in %s yourself, so you can't have me do it.", discord.ChannelMention(id))
		}
		s.AnnounceChannel = id
	}
	if v, ok := d.OptString("reminders"); ok {
		rem, err := ParseReminders(v, app.ParseDuration)
		if err != nil {
			return app.Errorf("Invalid reminders: %v", err)
		}
		s.Reminders = rem
		reschedule = true
	}
	if _, err := m.app.Client.Rest.UpdateGuildScheduledEvent(s.GuildID, s.DiscordEventID, update); err != nil && !app.IsNotFound(err) {
		return fmt.Errorf("update scheduled event: %w", err)
	}
	moved := !s.NextStart.Equal(old)
	if err := m.save(e.Ctx, s, old, reschedule); err != nil {
		return err
	}
	if _, err := e.UpdateInteractionResponse(discord.MessageUpdate{
		Content: app.Ptr("✅ Event updated."), Embeds: &[]discord.Embed{m.seriesEmbed(e.Ctx, s)},
	}); err != nil || !moved {
		return err
	}
	_, err = e.CreateFollowupMessage(m.movedMessage(e.Ctx, s, old))
	return err
}

// movedMessage tells everyone about a new start time. The RSVP buttons on earlier messages belong to the old one.
func (m *Module) movedMessage(ctx context.Context, s *Series, old time.Time) discord.MessageCreate {
	return discord.MessageCreate{
		Content: fmt.Sprintf("📅 **%s** moved from %s to %s.", s.Name, app.Timestamp(old, "F"), app.Timestamp(s.NextStart, "F")),
		Embeds:  []discord.Embed{m.seriesEmbed(ctx, s)}, Components: []discord.LayoutComponent{rsvpRow(s)},
		AllowedMentions: &discord.AllowedMentions{},
	}
}

// save stores a changed series whose occurrence used to start at old.
func (m *Module) save(ctx context.Context, s *Series, old time.Time, reschedule bool) error {
	if !s.NextStart.Equal(old) {
		if err := m.store.MoveRSVPs(ctx, s.ID, old, s.NextStart); err != nil {
			return err
		}
	}
	if err := m.store.Save(ctx, s); err != nil || !reschedule {
		return err
	}
	return m.scheduleOccurrence(ctx, s)
}

func (m *Module) cancel(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	defer m.mu.Lock(*e.GuildID())()
	s, err := m.seriesFromOption(e, d)
	if err != nil {
		return err
	}
	eventID := s.DiscordEventID
	remove := func() error {
		if err := m.app.Client.Rest.DeleteGuildScheduledEvent(s.GuildID, eventID); err != nil && !app.IsNotFound(err) {
			return fmt.Errorf("delete scheduled event: %w", err)
		}
		return nil
	}
	var msg string
	if d.String("scope") == "series" || s.RRule == "" {
		if err := remove(); err != nil {
			return err
		}
		if err := m.app.Scheduler.CancelPrefix(e.Ctx, fmt.Sprintf("event:%d:", s.ID)); err != nil {
			return err
		}
		s.Status, s.DiscordEventID = StatusCancelled, 0
		if err := m.store.Save(e.Ctx, s); err != nil {
			return err
		}
		msg = fmt.Sprintf("🗑️ Cancelled **%s**.", s.Name)
	} else {
		skipped := s.NextStart
		// The next one first: if that fails, this one is still there.
		if err := m.advance(e.Ctx, s); err != nil {
			return err
		}
		removeErr := remove()
		if s.Status == StatusEnded {
			msg = fmt.Sprintf("🗑️ Cancelled the occurrence on %s. That was the last one, so the series has ended.", app.Timestamp(skipped, "F"))
		} else {
			msg = fmt.Sprintf("🗑️ Skipped %s. Next occurrence: %s.", app.Timestamp(skipped, "F"), app.Timestamp(s.NextStart, "F"))
		}
		if removeErr != nil {
			m.app.Logger.Warn("delete skipped event", slog.Any("err", removeErr), slog.Int64("series", s.ID))
			msg += "\n⚠️ I couldn't delete the skipped event from Discord. Please delete it there."
		}
	}
	_, err = e.UpdateInteractionResponse(discord.MessageUpdate{Content: &msg})
	return err
}

// ---- autocomplete ----

func (m *Module) autocompleteSeries(e *handler.AutocompleteEvent) error {
	series, err := m.store.Active(e.Ctx, *e.GuildID())
	if err != nil {
		return err
	}
	query := strings.ToLower(e.Data.String("event"))
	var choices []discord.AutocompleteChoice
	for _, s := range series {
		if query != "" && !strings.Contains(strings.ToLower(s.Name), query) && strconv.FormatInt(s.ID, 10) != query {
			continue
		}
		name := fmt.Sprintf("#%d %s · %s", s.ID, s.Name, s.NextStart.In(s.Loc()).Format("Jan 2 15:04"))
		choices = append(choices, discord.AutocompleteChoiceInt{Name: app.Truncate(name, 100), Value: int(s.ID)})
		if len(choices) == 25 {
			break
		}
	}
	return e.AutocompleteResult(choices)
}

// ---- utils ----

func mustLoc(tz string) *time.Location { return app.LoadLocation(tz) }

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
