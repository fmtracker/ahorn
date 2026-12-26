package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	disgobot "github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"
	fmtracker "github.com/fmtracker/libgo"

	"github.com/elisiei/ahorn/internal/store"
)

// The /dev panel, for the Discord users in AHORN_DEV_IDS. It is one private message: the menu at
// its bottom switches pages, buttons act, and risky actions ask first. Every interaction is
// checked again, and every action is logged with who took it.
//
// Custom IDs: /dev/p/{page}/{arg} shows a page, /dev/ask/{action}/{arg} asks before
// /dev/do/{action}/{arg} acts. arg is "-" when there is none.

type devPage struct{ Key, Label, Emoji, About string }

var devPages = []devPage{
	{"home", "Overview", "🏠", "Everything at a glance"},
	{"users", "Users", "👤", "Linked accounts: find, inspect, fix"},
	{"indexer", "Indexer", "🗂️", "The Who Knows index: run, pause, queue"},
	{"cache", "Caches", "⚡", "Cached answers and covers"},
	{"db", "Database", "🐘", "PostgreSQL, pool, tables, cleanup"},
	{"discord", "Discord", "🎮", "Shards, installs, servers, commands"},
	{"femme", "FmTracker", "🎧", "The femme API"},
	{"presence", "Presence", "🟢", "The bot's status and activity"},
	{"runtime", "Runtime", "⚙️", "Memory, GC, log level, shutdown"},
	{"logins", "Sign-ins", "🔑", "Pending /login sign-ins"},
	{"maint", "Maintenance", "🚧", "Turn everyone else away for a while"},
}

func devPageOf(key string) devPage {
	if key == "user" {
		key = "users"
	}
	for _, p := range devPages {
		if p.Key == key {
			return p
		}
	}
	return devPages[0]
}

const (
	devUsersPerPage = 10
	devTimeout      = 2 * time.Minute // a dev action, a big library's rebuild included
)

func (b *Bot) registerDev(r *handler.Mux) {
	r.Group(func(r handler.Router) {
		r.Use(b.devGate)
		r.SlashCommand("/dev", b.onDev)
		r.ButtonComponent("/dev/p/{page}/{arg}", b.onDevPage)
		r.ButtonComponent("/dev/ask/{action}/{arg}", b.onDevAsk)
		r.ButtonComponent("/dev/do/{action}/{arg}", b.onDevDo)
		r.ButtonComponent("/dev/find", b.onDevFind)
		r.ButtonComponent("/dev/maint", b.onDevMaintenance)
		r.SelectMenuComponent("/dev/nav", b.onDevNav)
		r.SelectMenuComponent("/dev/user", b.onDevUser)
		r.SelectMenuComponent("/dev/pick", b.onDevPick)
		r.SelectMenuComponent("/dev/guild", b.onDevGuild)
		r.SelectMenuComponent("/dev/loglevel", b.onDevLogLevel)
		r.SelectMenuComponent("/dev/status", b.onDevStatus)
		r.ButtonComponent("/dev/activity", b.onDevActivity)
		r.Modal("/dev/m/activity", b.onDevActivitySubmit)
		r.Modal("/dev/m/find", b.onDevFindSubmit)
		r.Modal("/dev/m/maint", b.onDevMaintenanceSubmit)
	})
}

// devGate lets only AHORN_DEV_IDS through.
func (b *Bot) devGate(next handler.Handler) handler.Handler {
	return func(e *handler.InteractionEvent) error {
		if b.isDev(e.User().ID) {
			return next(e)
		}
		b.Log.Warn("dev panel refused", "user", e.User().ID)
		return e.CreateMessage(notice(colorMuted, "Not available", "This is for ahorn's developers.", "").create(true))
	}
}

// flash is the outcome of an action, shown at the top of the page that follows.
type flash struct {
	ok   bool
	text string
}

func devOK(format string, args ...any) *flash   { return &flash{true, fmt.Sprintf(format, args...)} }
func devFail(format string, args ...any) *flash { return &flash{false, fmt.Sprintf(format, args...)} }

func (f *flash) line() string {
	if f.ok {
		return "✅ " + f.text
	}
	return "⚠️ " + f.text
}

func (b *Bot) onDev(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	page, arg := "home", "-"
	if u, ok := d.OptUser("user"); ok {
		page, arg = "user", u.ID.String()
	}
	return edit(e, b.devView(e.Ctx, e.Client(), page, arg, nil))
}

func (b *Bot) onDevPage(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	return b.devShow(e, e.Vars["page"], e.Vars["arg"], nil)
}

// devShow replaces the panel with a page.
func (b *Bot) devShow(e *handler.ComponentEvent, page, arg string, f *flash) error {
	if err := e.DeferUpdateMessage(); err != nil {
		return err
	}
	return edit(e, b.devView(e.Ctx, e.Client(), page, arg, f))
}

func (b *Bot) onDevNav(data discord.SelectMenuInteractionData, e *handler.ComponentEvent) error {
	sel, ok := data.(discord.StringSelectMenuInteractionData)
	if !ok || len(sel.Values) == 0 {
		return fmt.Errorf("bad dev menu %q", e.Data.CustomID())
	}
	arg := "-"
	if sel.Values[0] == "users" {
		arg = "1"
	}
	return b.devShow(e, sel.Values[0], arg, nil)
}

func (b *Bot) onDevUser(data discord.SelectMenuInteractionData, e *handler.ComponentEvent) error {
	sel, ok := data.(discord.UserSelectMenuInteractionData)
	if !ok || len(sel.Values) == 0 {
		return fmt.Errorf("bad dev user menu %q", e.Data.CustomID())
	}
	return b.devShow(e, "user", sel.Values[0].String(), nil)
}

func (b *Bot) onDevPick(data discord.SelectMenuInteractionData, e *handler.ComponentEvent) error {
	sel, ok := data.(discord.StringSelectMenuInteractionData)
	if !ok || len(sel.Values) == 0 {
		return fmt.Errorf("bad dev pick menu %q", e.Data.CustomID())
	}
	return b.devShow(e, "user", sel.Values[0], nil)
}

func (b *Bot) onDevGuild(data discord.SelectMenuInteractionData, e *handler.ComponentEvent) error {
	sel, ok := data.(discord.StringSelectMenuInteractionData)
	if !ok || len(sel.Values) == 0 {
		return fmt.Errorf("bad dev server menu %q", e.Data.CustomID())
	}
	if err := e.DeferUpdateMessage(); err != nil {
		return err
	}
	return edit(e, b.devAsk(e.Ctx, e.Client(), "forgetguild", sel.Values[0]))
}

var logLevels = []slog.Level{slog.LevelDebug, slog.LevelInfo, slog.LevelWarn, slog.LevelError}

func (b *Bot) onDevLogLevel(data discord.SelectMenuInteractionData, e *handler.ComponentEvent) error {
	sel, ok := data.(discord.StringSelectMenuInteractionData)
	if !ok || len(sel.Values) == 0 {
		return fmt.Errorf("bad log level menu %q", e.Data.CustomID())
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(sel.Values[0])); err != nil {
		return err
	}
	if b.LogLevel == nil {
		return b.devShow(e, "runtime", "-", devFail("This process's log level is fixed."))
	}
	b.LogLevel.Set(level)
	b.Log.Warn("dev action", "dev", e.User().ID, "action", "log-level", "level", level)
	return b.devShow(e, "runtime", "-", devOK("Logging at **%s** and above.", level))
}

func (b *Bot) onDevFind(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	return e.Modal(discord.NewModalCreate("/dev/m/find", "Find a linked account",
		discord.NewLabel("FmTracker username", discord.NewShortTextInput("username").
			WithRequired(true).WithMaxLength(64).WithPlaceholder("elis")),
	))
}

func (b *Bot) onDevFindSubmit(e *handler.ModalEvent) error {
	name := strings.TrimSpace(e.Data.Text("username"))
	if err := e.DeferUpdateMessage(); err != nil {
		return err
	}
	links, err := b.Store.FindLinksByUsername(e.Ctx, name)
	switch {
	case err != nil:
		return edit(e, b.devView(e.Ctx, e.Client(), "users", "1", devFail("Search failed: %s", md(err.Error(), 200))))
	case len(links) == 0:
		return edit(e, b.devView(e.Ctx, e.Client(), "users", "1", devFail("Nobody linked **%s**.", md(name, 64))))
	}
	var f *flash
	if len(links) > 1 {
		ids := make([]string, len(links))
		for i, l := range links {
			ids[i] = "<@" + l.DiscordUserID + ">"
		}
		f = devOK("%d Discord accounts linked **%s**: %s. Showing the newest.", len(links), md(name, 64), strings.Join(ids, ", "))
	}
	return edit(e, b.devView(e.Ctx, e.Client(), "user", links[0].DiscordUserID, f))
}

func (b *Bot) onDevMaintenance(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	current, _ := b.ops.maintenanceMessage()
	input := discord.NewParagraphTextInput("message").WithRequired(true).WithMaxLength(500).
		WithPlaceholder("Moving to a new server, back in a few minutes.")
	if current != "" {
		input = input.WithValue(current)
	}
	return e.Modal(discord.NewModalCreate("/dev/m/maint", "Maintenance mode",
		discord.NewLabel("What everyone else sees", input)))
}

func (b *Bot) onDevMaintenanceSubmit(e *handler.ModalEvent) error {
	msg := strings.TrimSpace(e.Data.Text("message"))
	if err := e.DeferUpdateMessage(); err != nil {
		return err
	}
	if msg == "" {
		return edit(e, b.devView(e.Ctx, e.Client(), "maint", "-", devFail("A message is needed to turn maintenance on.")))
	}
	b.ops.setMaintenance(msg)
	b.Log.Warn("dev action", "dev", e.User().ID, "action", "maintenance-on", "message", msg)
	return edit(e, b.devView(e.Ctx, e.Client(), "maint", "-", devOK("Maintenance is on. Everyone but developers is turned away.")))
}

func (b *Bot) onDevAsk(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	if err := e.DeferUpdateMessage(); err != nil {
		return err
	}
	return edit(e, b.devAsk(e.Ctx, e.Client(), e.Vars["action"], e.Vars["arg"]))
}

func (b *Bot) onDevDo(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	if err := e.DeferUpdateMessage(); err != nil {
		return err
	}
	action, arg := e.Vars["action"], e.Vars["arg"]
	b.Log.Warn("dev action", "dev", e.User().ID, "action", action, "arg", arg)
	ctx, cancel := context.WithTimeout(e.Ctx, devTimeout)
	defer cancel()
	page, pageArg, f := b.devAct(ctx, e.Client(), action, arg)
	err := edit(e, b.devView(e.Ctx, e.Client(), page, pageArg, f))
	if action == "shutdown" && b.Shutdown != nil {
		// Confirmed, so it happens even when the message could not say so.
		b.Shutdown()
	}
	return err
}

// A confirmation: what an action does, before it does it.
type devQuestion struct {
	title string
	body  func(arg string) string
	back  string // the page Cancel goes to; "user" takes arg along
}

var devQuestions = map[string]devQuestion{
	"wipe": {"Wipe this index?", func(id string) string {
		return fmt.Sprintf("Deletes every count of <@%s> and indexes them again from nothing. Until that first index ends, their commands wait for it.", id)
	}, "user"},
	"unlink": {"Unlink this account?", func(id string) string {
		return fmt.Sprintf("Removes <@%s>'s link and index and revokes ahorn's token on FmTracker. They can `/login` again any time.", id)
	}, "user"},
	"forget": {"Forget their servers?", func(id string) string {
		return fmt.Sprintf("Drops every server <@%s> was seen in. They show in Who Knows there again once they use ahorn there.", id)
	}, "user"},
	"queueall": {"Rebuild every index?", func(string) string {
		return fmt.Sprintf("Every indexed link becomes due for a full rebuild; they stay usable meanwhile. The indexer rebuilds %d per pass, a pass every %s.", fullPerTick, indexTick)
	}, "indexer"},
	"prune-items": {"Prune unused names?", func(string) string {
		return "Deletes the artists, albums and tracks no index counts anymore. Autocomplete stops offering them; anything played again is named again."
	}, "db"},
	"prune-guilds": {"Prune unlinked sightings?", func(string) string {
		return "Deletes the server memberships of people with no link. They are recorded again when they next use ahorn in a server."
	}, "db"},
	"forgetguild": {"Forget this server?", func(id string) string {
		return fmt.Sprintf("Drops every member ahorn has seen in server `%s`. Who Knows there starts empty and fills again as members use ahorn.", id)
	}, "discord"},
	"cancel-logins": {"Cancel every sign-in?", func(string) string {
		return "Every pending `/login` in this process ends, and its message says a newer sign-in took over."
	}, "logins"},
	"shutdown": {"Shut ahorn down?", func(string) string {
		return "This process stops gracefully: sign-ins in progress are told and the indexer finishes its jobs. Under compose (`restart: unless-stopped`) or systemd it starts again on its own; otherwise it stays down."
	}, "runtime"},
}

func (b *Bot) devAsk(ctx context.Context, c *disgobot.Client, action, arg string) view {
	q, ok := devQuestions[action]
	if !ok || !validArg(action, arg) {
		return b.devView(ctx, c, "home", "-", devFail("Unknown action."))
	}
	backArg := "-"
	if q.back == "user" {
		backArg = arg
	}
	page := devPageOf(q.back)
	return card(colorWarn,
		discord.NewTextDisplay(fmt.Sprintf("-# 🧰 ahorn dev panel · %s %s\n## %s\n%s", page.Emoji, page.Label, q.title, q.body(arg))),
		discord.NewSmallSeparator(),
		actionRow(
			discord.NewDangerButton("Yes, do it", "/dev/do/"+action+"/"+arg).WithEmoji(discord.ComponentEmoji{Name: "⚠️"}),
			discord.NewSecondaryButton("Cancel", "/dev/p/"+q.back+"/"+backArg),
		),
	)
}

// validArg checks an action's argument: a Discord ID for the user and server actions.
func validArg(action, arg string) bool {
	switch action {
	case "rebuild", "update", "queue", "wipe", "unlink", "forget", "cancel-login", "forgetguild":
		id, err := snowflake.Parse(arg)
		return err == nil && id != 0
	}
	return arg == "-"
}

// devAct takes an action and says which page to show next, and how it went.
func (b *Bot) devAct(ctx context.Context, c *disgobot.Client, action, arg string) (page, pageArg string, f *flash) {
	if !validArg(action, arg) {
		return "home", "-", devFail("Unknown action.")
	}
	user := func(f *flash) (string, string, *flash) { return "user", arg, f }
	switch action {
	// Users.
	case "rebuild", "update":
		l, err := b.Store.GetLink(ctx, arg)
		if err != nil {
			return user(devFail("No link to index."))
		}
		start := time.Now()
		if action == "rebuild" {
			err = b.fullIndex(ctx, l)
		} else {
			err = b.updateIndex(ctx, l)
		}
		switch {
		case errors.Is(err, errBusy):
			return user(devFail("Already being indexed in this process. Refresh in a moment."))
		case err != nil:
			return user(devFail("Indexing failed: %s", md(err.Error(), 300)))
		}
		return user(devOK("%s in %s.", map[string]string{"rebuild": "Rebuilt", "update": "Updated"}[action], ms(time.Since(start))))
	case "queue":
		n, err := b.Store.QueueRebuild(ctx, arg)
		if err != nil || n == 0 {
			return user(devFail("Nothing to queue: not linked, or never indexed yet (that comes first anyway)."))
		}
		b.wake()
		return user(devOK("Queued for a full rebuild; the indexer picks it up within a pass."))
	case "wipe":
		err := b.Store.Tx(ctx, func(q *store.Queries) error {
			// The link row before plays, the order every index writer locks them in.
			if err := q.ResetLinkIndex(ctx, arg); err != nil {
				return err
			}
			return q.DeletePlays(ctx, arg)
		})
		if err != nil {
			return user(devFail("Wipe failed: %s", md(err.Error(), 300)))
		}
		b.wake()
		return user(devOK("Index wiped. A first index starts right away."))
	case "unlink":
		l, err := b.Store.GetLink(ctx, arg)
		if err != nil {
			return user(devFail("Not linked."))
		}
		id, _ := snowflake.Parse(arg)
		b.cancelLogin(id)
		n, err := b.Store.DeleteLinkWithToken(ctx, store.DeleteLinkWithTokenParams{DiscordUserID: l.DiscordUserID, AccessToken: l.AccessToken})
		switch {
		case err != nil:
			return user(devFail("Unlink failed: %s", md(err.Error(), 300)))
		case n == 0:
			return user(devFail("They unlinked or linked again meanwhile: nothing changed. Look again before unlinking."))
		}
		if err := b.OAuth.Revoke(ctx, l.AccessToken); err != nil {
			return user(devOK("Unlinked **%s**, but FmTracker could not revoke the token: %s", md(l.FmUsername, 64), md(err.Error(), 200)))
		}
		return user(devOK("Unlinked **%s** and revoked its token.", md(l.FmUsername, 64)))
	case "forget":
		n, err := b.Store.ForgetUserGuilds(ctx, arg)
		if err != nil {
			return user(devFail("Forget failed: %s", md(err.Error(), 300)))
		}
		b.forgetSightings(func(s sighting) bool { return s.user.String() == arg })
		return user(devOK("Forgot %s.", plural(n, "server")))
	case "cancel-login":
		id, _ := snowflake.Parse(arg)
		b.mu.Lock()
		pending := b.logins[id] != nil
		b.mu.Unlock()
		if !pending {
			return user(devFail("No sign-in was in progress."))
		}
		b.cancelLogin(id)
		return user(devOK("Sign-in cancelled."))

	// Indexer.
	case "kick":
		switch {
		case !b.IndexerOn:
			return "indexer", "-", devFail("The indexer is off in this process (AHORN_INDEXER=0); another process runs it.")
		case b.ops.indexPaused.Load():
			return "indexer", "-", devFail("The indexer is paused: resume it first.")
		}
		b.wake()
		return "indexer", "-", devOK("Indexer woken: a pass starts now.")
	case "pause":
		b.ops.indexPaused.Store(true)
		return "indexer", "-", devOK("Indexer paused in this process. Commands still bring their viewer's own counts up to date.")
	case "resume":
		b.ops.indexPaused.Store(false)
		b.wake()
		return "indexer", "-", devOK("Indexer resumed.")
	case "queueall":
		n, err := b.Store.QueueRebuildAll(ctx)
		if err != nil {
			return "indexer", "-", devFail("Queue failed: %s", md(err.Error(), 300))
		}
		b.wake()
		return "indexer", "-", devOK("Queued %s for a full rebuild.", plural(n, "link"))

	// Caches.
	case "clear-reads":
		return "cache", "-", devOK("Dropped %s.", plural(b.reads.Clear(), "cached answer"))
	case "clear-art":
		return "cache", "-", devOK("Dropped %s.", plural(b.art.Clear(), "cached cover"))
	case "clear-all":
		return "cache", "-", devOK("Dropped %s and %s.", plural(b.reads.Clear(), "cached answer"), plural(b.art.Clear(), "cached cover"))

	// Database.
	case "analyze":
		start := time.Now()
		if err := b.Store.Analyze(ctx); err != nil {
			return "db", "-", devFail("ANALYZE failed: %s", md(err.Error(), 300))
		}
		return "db", "-", devOK("Statistics refreshed in %s.", ms(time.Since(start)))
	case "prune-items":
		n, err := b.Store.PruneUnusedItems(ctx)
		if err != nil {
			return "db", "-", devFail("Prune failed: %s", md(err.Error(), 300))
		}
		return "db", "-", devOK("Deleted %s.", plural(n, "unused name"))
	case "prune-guilds":
		n, err := b.Store.PruneGuildUsers(ctx)
		if err != nil {
			return "db", "-", devFail("Prune failed: %s", md(err.Error(), 300))
		}
		// Whoever was pruned is recorded again at their next interaction, not seenEvery later.
		b.forgetSightings(func(sighting) bool { return true })
		return "db", "-", devOK("Deleted %s.", plural(n, "sighting"))

	// Discord.
	case "sync":
		if c == nil {
			return "discord", "-", devFail("No Discord client.")
		}
		if err := handler.SyncCommands(c, Commands(len(b.DevIDs) > 0), b.CommandGuilds); err != nil {
			return "discord", "-", devFail("Sync failed: %s", md(err.Error(), 300))
		}
		return "discord", "-", devOK("Commands synced %s.", commandScope(b.CommandGuilds))
	case "forgetguild":
		n, err := b.Store.ForgetGuild(ctx, arg)
		if err != nil {
			return "discord", "-", devFail("Forget failed: %s", md(err.Error(), 300))
		}
		gid, _ := snowflake.Parse(arg)
		b.forgetSightings(func(s sighting) bool { return s.guild == gid })
		return "discord", "-", devOK("Forgot %s of server `%s`.", plural(n, "member"), arg)

	// Runtime.
	case "gc":
		before := readRuntime().HeapAlloc
		start := time.Now()
		runtime.GC()
		return "runtime", "-", devOK("GC took %s: heap %s → %s.", ms(time.Since(start)), bytesize(before), bytesize(readRuntime().HeapAlloc))
	case "freeos":
		before := procKB("/proc/self/status", "VmRSS:")[0]
		debug.FreeOSMemory()
		return "runtime", "-", devOK("Memory returned to the OS: RSS %s → %s.", cmpSize(before), cmpSize(procKB("/proc/self/status", "VmRSS:")[0]))
	case "shutdown":
		if b.Shutdown == nil {
			return "runtime", "-", devFail("This process cannot be shut down from here.")
		}
		return "runtime", "-", devOK("Shutting down…")

	// Sign-ins.
	case "cancel-logins":
		b.mu.Lock()
		n := len(b.logins)
		for id, p := range b.logins {
			p.cancel()
			delete(b.logins, id)
		}
		b.mu.Unlock()
		return "logins", "-", devOK("Cancelled %s.", plural(n, "sign-in"))

	// Presence.
	case "clear-activity":
		return "presence", "-", b.changePresence(ctx, c, func(p *presence) { p.Activity, p.Text = "", "" })

	// Maintenance.
	case "maint-off":
		b.ops.setMaintenance("")
		return "maint", "-", devOK("Maintenance is off.")
	}
	return "home", "-", devFail("Unknown action.")
}

// forgetSightings drops remembered sightings, so the next interaction records them again.
func (b *Bot) forgetSightings(match func(sighting) bool) {
	b.seenMu.Lock()
	defer b.seenMu.Unlock()
	for s := range b.seen {
		if match(s) {
			delete(b.seen, s)
		}
	}
}

func commandScope(guilds []snowflake.ID) string {
	if len(guilds) == 0 {
		return "globally"
	}
	ids := make([]string, len(guilds))
	for i, g := range guilds {
		ids[i] = "`" + g.String() + "`"
	}
	return "to server " + strings.Join(ids, ", ")
}

// Pages.

func (b *Bot) devView(ctx context.Context, c *disgobot.Client, key, arg string, f *flash) view {
	switch key {
	case "users":
		return b.devUsers(ctx, arg, f)
	case "user":
		if _, err := snowflake.Parse(arg); err != nil {
			return b.devUsers(ctx, "1", devFail("That is not a Discord user ID."))
		}
		return b.devUser(ctx, c, arg, f)
	case "indexer":
		return b.devIndexer(ctx, f)
	case "cache":
		return b.devCache(f)
	case "db":
		return b.devDB(ctx, f)
	case "discord":
		return b.devDiscord(ctx, c, f)
	case "femme":
		return b.devFemme(ctx, f)
	case "presence":
		return b.devPresence(ctx, f)
	case "runtime":
		return b.devRuntime(f)
	case "logins":
		return b.devLogins(f)
	case "maint":
		return b.devMaint(f)
	}
	return b.devHome(ctx, c, f)
}

// devFrame is a page: heading, the outcome of the last action, the body, its controls, the menu.
func devFrame(key, title string, f *flash, accent int, body []string, controls ...discord.ContainerSubComponent) view {
	page := devPageOf(key)
	parts := []discord.ContainerSubComponent{
		discord.NewTextDisplay(fmt.Sprintf("-# 🧰 ahorn dev panel · %s %s\n## %s", page.Emoji, page.Label, title)),
	}
	if f != nil {
		parts = append(parts, discord.NewTextDisplay(f.line()))
	}
	for _, text := range body {
		if strings.TrimSpace(text) == "" {
			continue
		}
		parts = append(parts, discord.NewSmallSeparator(), discord.NewTextDisplay(text))
	}
	parts = append(parts, discord.NewSmallSeparator())
	parts = append(parts, controls...)
	parts = append(parts, devNav(page.Key))
	return card(accent, parts...)
}

func devNav(current string) discord.ActionRowComponent {
	options := make([]discord.StringSelectMenuOption, len(devPages))
	for i, p := range devPages {
		options[i] = discord.NewStringSelectMenuOption(p.Label, p.Key).WithDescription(p.About).
			WithEmoji(discord.ComponentEmoji{Name: p.Emoji}).WithDefault(p.Key == current)
	}
	return discord.NewActionRow(discord.NewStringSelectMenu("/dev/nav", "Go to…", options...))
}

func button(label, emoji, id string) discord.ButtonComponent {
	return discord.NewSecondaryButton(label, id).WithEmoji(discord.ComponentEmoji{Name: emoji})
}

func refresh(page, arg string) discord.ButtonComponent {
	return button("Refresh", "🔄", "/dev/p/"+page+"/"+arg)
}

func (b *Bot) devHome(ctx context.Context, c *disgobot.Client, f *flash) view {
	s := b.snapshot(ctx, c)
	head := fmt.Sprintf("-# up %s · build %s · %s · %s in AHORN_DEV_IDS", uptime(s.Uptime), s.Build.short(), s.Build.Go, plural(len(b.DevIDs), "developer"))
	if s.MaintOn {
		head += "\n🚧 **Maintenance is on:** " + multiline(s.Maint, 200)
	}
	parts := []discord.ContainerSubComponent{
		discord.NewTextDisplay("-# 🧰 ahorn dev panel · 🏠 Overview\n## Control panel\n" + head),
	}
	if f != nil {
		parts = append(parts, discord.NewTextDisplay(f.line()))
	}
	parts = append(parts, discord.NewSmallSeparator())
	parts = append(parts, statsParts(s, true, b.Store.Describe())...)
	maint := button("Maintenance", "🚧", "/dev/maint")
	if s.MaintOn {
		maint = button("End maintenance", "🚧", "/dev/do/maint-off/-")
	}
	parts = append(parts, discord.NewSmallSeparator(),
		actionRow(refresh("home", "-"), button("Run indexer", "🗂️", "/dev/do/kick/-"), button("Clear caches", "⚡", "/dev/do/clear-all/-"), maint),
		devNav("home"))
	return card(s.accent(), parts...)
}

func (b *Bot) devUsers(ctx context.Context, arg string, f *flash) view {
	page, err := strconv.Atoi(arg)
	if err != nil || page < 1 {
		page = 1
	}
	stats, err := b.Store.LinkStats(ctx, linkStatsAt(time.Now()))
	if err != nil {
		return devFrame("users", "Users", devFail("Database: %s", md(err.Error(), 300)), colorError, nil)
	}
	pages := max(1, int((stats.Links+devUsersPerPage-1)/devUsersPerPage))
	page = min(page, pages)
	links, err := b.Store.ListLinks(ctx, store.ListLinksParams{Lim: devUsersPerPage, Off: int32((page - 1) * devUsersPerPage)})
	if err != nil {
		return devFrame("users", "Users", devFail("Database: %s", md(err.Error(), 300)), colorError, nil)
	}

	summary := fmt.Sprintf("**%s** linked · %s private · %s never indexed · %s counted\n-# newest first · page %d of %d",
		num(stats.Links), num(stats.Private), num(stats.NeverIndexed), plural(stats.Plays, "play"), page, pages)
	var lines []string
	var options []discord.StringSelectMenuOption
	for i, l := range links {
		lines = append(lines, fmt.Sprintf("`%d` **%s** · <@%s> · %s · %s%s", (page-1)*devUsersPerPage+i+1,
			b.site.user(l.FmUsername, 40), l.DiscordUserID, plural(l.PlayTotal, "play"), indexState(l), privateMark(l)))
		options = append(options, discord.NewStringSelectMenuOption(clip(l.FmUsername, 100), l.DiscordUserID).
			WithDescription(clip(fmt.Sprintf("%s · %s plays", l.DiscordUserID, num(l.PlayTotal)), 100)))
	}
	if len(lines) == 0 {
		lines = append(lines, "Nobody has linked ahorn yet.")
	}

	controls := []discord.ContainerSubComponent{
		discord.NewActionRow(discord.NewUserSelectMenu("/dev/user", "Open any Discord user…")),
	}
	if len(options) > 0 {
		controls = append(controls, discord.NewActionRow(discord.NewStringSelectMenu("/dev/pick", "Open someone on this page…", options...)))
	}
	prev := button("Previous", "◀️", fmt.Sprintf("/dev/p/users/%d", max(1, page-1))).WithDisabled(page == 1)
	if page == 1 {
		prev = prev.WithCustomID("/dev/p/users/0") // unique while disabled
	}
	next := button("Next", "▶️", fmt.Sprintf("/dev/p/users/%d", page+1)).WithDisabled(page >= pages)
	controls = append(controls, actionRow(button("Find by FmTracker name", "🔎", "/dev/find"), prev, next, refresh("users", strconv.Itoa(page))))
	return devFrame("users", "Users", f, colorBrand, []string{summary, strings.Join(lines, "\n")}, controls...)
}

// indexState says when a link was last rebuilt: never, queued, or a time.
func indexState(l store.Link) string {
	switch l.IndexedAt {
	case 0:
		return "never indexed"
	case 1:
		return "rebuild queued"
	}
	return "rebuilt " + timestamp(l.IndexedAt, "R")
}

func privateMark(l store.Link) string {
	if l.IsPrivate {
		return " · 🔒"
	}
	return ""
}

// masked shows the start of a secret: enough to tell two apart, not to use one.
func masked(secret string) string {
	if len(secret) <= 8 {
		return "`••••`"
	}
	return "`" + secret[:4] + "…` (" + strconv.Itoa(len(secret)) + " chars)"
}

func (b *Bot) devUser(ctx context.Context, c *disgobot.Client, id string, f *flash) view {
	uid, _ := snowflake.Parse(id)
	guilds, _ := b.Store.UserGuilds(ctx, store.UserGuildsParams{DiscordUserID: id, Lim: 5})
	nGuilds, _ := b.Store.CountUserGuilds(ctx, id)
	var seen []string
	for _, g := range guilds {
		name := g.GuildID
		if gid, err := snowflake.Parse(g.GuildID); err == nil && c != nil {
			name = b.guildName(ctx, c.Rest, gid)
		}
		seen = append(seen, fmt.Sprintf("-# %s as **%s** · %s", md(name, 40), md(g.DisplayName, 32), timestamp(g.SeenAt, "R")))
	}
	servers := fmt.Sprintf("🏘️ **Servers** · seen in %s", plural(nGuilds, "server"))
	if len(seen) > 0 {
		servers += "\n" + strings.Join(seen, "\n")
	}
	back := button("All users", "👤", "/dev/p/users/1")
	forget := discord.NewDangerButton("Forget servers", "/dev/ask/forget/"+id).WithDisabled(nGuilds == 0)

	l, err := b.Store.GetLink(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return devFrame("user", "Not linked", f, colorMuted,
			[]string{fmt.Sprintf("<@%s> · `%s` has no FmTracker link.", id, id), servers},
			actionRow(back, forget, refresh("user", id)))
	}
	if err != nil {
		return devFrame("user", "User", devFail("Database: %s", md(err.Error(), 300)), colorError, nil, actionRow(back))
	}

	// What femme says, next to what the index counted.
	fctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	api := b.API.WithToken(l.AccessToken)
	femme := ""
	me, meErr := api.Me(fctx)
	switch {
	case errors.Is(meErr, fmtracker.ErrUnauthorized):
		femme = "🔴 **FmTracker** · token revoked or unknown: the link goes at its next index"
	case meErr != nil && !errors.Is(meErr, fmtracker.ErrForbidden):
		femme = "🟡 **FmTracker** · could not check: " + md(meErr.Error(), 160)
	default:
		name, private := l.FmUsername, l.IsPrivate
		if me != nil {
			name, private = me.Username, me.IsPrivate
		}
		femme = fmt.Sprintf("🟢 **FmTracker** · token works · **%s** · %s", md(name, 40), map[bool]string{true: "private", false: "public"}[private])
		if p, err := api.Profile(fctx, l.FmUsername); err == nil {
			diff := int64(p.Plays) - l.PlayTotal
			sync := "in sync"
			switch {
			case l.IndexedAt == 0:
				sync = "not indexed yet"
			case diff > 0:
				sync = num(diff) + " not counted yet"
			case diff < 0:
				sync = num(-diff) + " deleted on femme since"
			}
			femme += fmt.Sprintf("\n-# %s on femme · %s counted · %s", plural(p.Plays, "play"), num(l.PlayTotal), sync)
		}
	}

	counts, _ := b.Store.CountIndexed(ctx, id)
	n := map[kind]int64{}
	for _, c := range counts {
		n[kind(c.Kind)] = c.Items
	}
	busy := ""
	if b.indexingDone(id) != nil {
		busy = " · ⏳ indexing now"
	}
	cursor := "no plays counted yet"
	if l.CursorAt > 0 {
		cursor = fmt.Sprintf("newest counted play %s (#%d)", timestamp(l.CursorAt, "f"), l.CursorID)
	}
	index := fmt.Sprintf("🗂️ **Index** · %s · updated %s%s\n-# %s · %s · %s · %s",
		indexState(l), updatedState(l), busy, plural(n[kindArtist], "artist"), plural(n[kindAlbum], "album"), plural(n[kindTrack], "track"), cursor)
	if l.IndexFailures > 0 {
		index += fmt.Sprintf("\n-# ⚠️ %s in a row; the indexer tries again %s", plural(int64(l.IndexFailures), "failure"), timestamp(l.RetryAt, "R"))
	}

	b.mu.Lock()
	pending := b.logins[uid]
	b.mu.Unlock()
	link := fmt.Sprintf("🔗 **Link** · <@%s> · `%s` · linked %s · scope `%s` · token %s",
		id, id, timestamp(l.CreatedAt, "R"), md(cmpOr(l.Scope, "none"), 40), masked(l.AccessToken))
	if pending != nil {
		link += fmt.Sprintf("\n-# 🔑 a `/login` is in progress, expiring %s", timestamp(pending.expires.Unix(), "R"))
	}

	cancelLogin := button("Cancel sign-in", "🔑", "/dev/do/cancel-login/"+id).WithDisabled(pending == nil)
	return devFrame("user", b.site.user(l.FmUsername, 64), f, colorBrand, []string{link, femme, index, servers},
		actionRow(
			discord.NewPrimaryButton("Rebuild now", "/dev/do/rebuild/"+id).WithEmoji(discord.ComponentEmoji{Name: "🔁"}),
			button("Update now", "⏩", "/dev/do/update/"+id),
			button("Queue rebuild", "🗓️", "/dev/do/queue/"+id).WithDisabled(l.IndexedAt == 0),
			cancelLogin,
			refresh("user", id),
		),
		actionRow(
			discord.NewDangerButton("Wipe index", "/dev/ask/wipe/"+id),
			forget,
			discord.NewDangerButton("Unlink", "/dev/ask/unlink/"+id),
			back,
		),
	)
}

func updatedState(l store.Link) string {
	if l.UpdatedAt == 0 {
		return "never"
	}
	return timestamp(l.UpdatedAt, "R")
}

func cmpOr(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

func (b *Bot) devIndexer(ctx context.Context, f *flash) view {
	now := time.Now()
	stats, err := b.Store.LinkStats(ctx, linkStatsAt(now))
	if err != nil {
		return devFrame("indexer", "Indexer", devFail("Database: %s", md(err.Error(), 300)), colorError, nil)
	}
	s := snapshot{Index: indexInfo{Enabled: b.IndexerOn, Paused: b.ops.indexPaused.Load()}}
	if n := b.ops.passEnded.Load(); n > 0 {
		s.Index.PassEnded = time.Unix(0, n)
	}
	s.Index.PassTook = time.Duration(b.ops.passTook.Load())
	s.Index.Jobs, s.Index.Failed = b.ops.indexJobs.Load(), b.ops.indexFailed.Load()

	b.indexMu.Lock()
	running := make([]string, 0, len(b.indexing))
	for id := range b.indexing {
		running = append(running, "<@"+id+">")
	}
	b.indexMu.Unlock()
	slices.Sort(running)
	state := indexLine(s)
	if len(running) > 0 {
		state += "\n-# indexing now: " + strings.Join(running[:min(10, len(running))], " ")
	}
	oldest := "none yet"
	if stats.OldestIndex > 0 {
		oldest = timestamp(stats.OldestIndex, "R")
	}
	queue := fmt.Sprintf("📋 **Queue** · %s waiting for a first index · %s due for a rebuild · %s due for an update\n-# oldest rebuild %s · %s linked · %s backing off after failures",
		num(stats.NeverIndexed), num(stats.DueFull), num(stats.DueUpdate), oldest, num(stats.Links), num(stats.BackingOff))
	if due, err := b.Store.LinksDueFull(ctx, store.LinksDueFullParams{Before: now.Add(-fullEvery).Unix(), Now: now.Unix(), Lim: 5}); err == nil && len(due) > 0 {
		var next []string
		for _, l := range due {
			next = append(next, fmt.Sprintf("**%s** (%s)", md(l.FmUsername, 30), indexState(l)))
		}
		queue += "\n-# next rebuilds: " + strings.Join(next, " · ")
	}
	config := fmt.Sprintf("-# a pass every %s, woken by sign-ins · %d workers · up to %d rebuilds and %d updates per pass · rebuild every %s, update every %s · top lists read %d pages at a time",
		indexTick, indexWorkers, fullPerTick, updatePerTick, span(fullEvery), span(updateEvery), topPageFetch)

	pause := button("Pause", "⏸️", "/dev/do/pause/-")
	if s.Index.Paused {
		pause = button("Resume", "▶️", "/dev/do/resume/-")
	}
	accent := colorOK
	if s.Index.Paused || !s.Index.Enabled {
		accent = colorWarn
	}
	return devFrame("indexer", "Indexer", f, accent, []string{state, queue, config},
		actionRow(discord.NewPrimaryButton("Run a pass now", "/dev/do/kick/-").WithEmoji(discord.ComponentEmoji{Name: "🗂️"}),
			pause, discord.NewDangerButton("Rebuild everyone", "/dev/ask/queueall/-"), refresh("indexer", "-")))
}

func (b *Bot) devCache(f *flash) view {
	reads, art := cacheInfo{Entries: b.reads.Len()}, cacheInfo{Entries: b.art.Len()}
	reads.Hits, reads.Misses = b.reads.Stats()
	art.Hits, art.Misses = b.art.Stats()
	line := func(name string, c cacheInfo, size int, about string) string {
		return fmt.Sprintf("**%s** · %s of %s · %s · %s hits, %s misses\n-# %s", name, num(c.Entries), num(size), c.hitRate(), num(c.Hits), num(c.Misses), about)
	}
	return devFrame("cache", "Caches", f, colorBrand, []string{
		line("Answers", reads, readCacheSize, fmt.Sprintf("femme's answers, keyed by the play count: catalog totals %s, all-time figures %s, windows %s", span(catalogTTL), span(allTimeTTL), span(windowTTL))),
		line("Covers", art, artCacheSize, fmt.Sprintf("album and artist art: %s, missing art %s", span(artCacheTTL), span(missingArtTTL))),
		"-# Per process. Clearing only costs a few slower answers while they fill again.",
	}, actionRow(button("Clear answers", "🧹", "/dev/do/clear-reads/-"), button("Clear covers", "🖼️", "/dev/do/clear-art/-"),
		discord.NewDangerButton("Clear both", "/dev/do/clear-all/-"), refresh("cache", "-")))
}

func (b *Bot) devDB(ctx context.Context, f *flash) view {
	info, err := b.Store.Info(ctx)
	if err != nil {
		return devFrame("db", "Database", devFail("Unreachable: %s", md(err.Error(), 300)), colorError,
			[]string{"-# `" + strings.ReplaceAll(b.Store.Describe(), "`", "") + "`"}, actionRow(refresh("db", "-")))
	}
	server := fmt.Sprintf("🐘 **PostgreSQL %s** · %s round trip · schema %d · %s\n-# `%s`",
		md(info.Version, 40), ms(info.Ping), info.Migration, bytesize(info.Size), strings.ReplaceAll(b.Store.Describe(), "`", ""))
	p := info.Pool
	avg := time.Duration(0)
	if p.Acquires > 0 {
		avg = p.AcquireTime / time.Duration(p.Acquires)
	}
	pool := fmt.Sprintf("🔌 **Pool** · %d of %d open · %d in use · %d idle\n-# %s acquires · %s had to wait · %s cancelled · %s average",
		p.Total, p.Max, p.InUse, p.Idle, num(p.Acquires), num(p.WaitedAcquires), num(p.CanceledAcquires), ms(avg))
	var tables []string
	for _, t := range info.Tables {
		tables = append(tables, fmt.Sprintf("`%s` ≈%s rows · %s", t.Name, compact(t.Rows), bytesize(t.Bytes)))
	}
	return devFrame("db", "Database", f, colorOK, []string{server, pool, "📦 **Tables**\n" + strings.Join(tables, "\n") + "\n-# rows are PostgreSQL's estimates; Analyze refreshes them"},
		actionRow(button("Analyze", "📊", "/dev/do/analyze/-"), discord.NewDangerButton("Prune unused names", "/dev/ask/prune-items/-"),
			discord.NewDangerButton("Prune unlinked sightings", "/dev/ask/prune-guilds/-"), refresh("db", "-")))
}

func (b *Bot) devDiscord(ctx context.Context, c *disgobot.Client, f *flash) view {
	s := b.snapshot(ctx, c)
	var shards []string
	for i, sh := range s.Shards {
		if i == 16 {
			shards = append(shards, fmt.Sprintf("-# and %d more", len(s.Shards)-16))
			break
		}
		shards = append(shards, fmt.Sprintf("`%d` %s %s · %s", sh.ID, dot(sh.Ready), strings.ToLower(sh.Status), ms(sh.Latency)))
	}
	gateway := "🛰️ **Gateway** · no shards in this process"
	if len(shards) > 0 {
		gateway = fmt.Sprintf("🛰️ **Gateway** · %d/%d connected\n%s", countReady(s.Shards), len(s.Shards), strings.Join(shards, "\n"))
	}
	app := "🤖 **Application** · Discord did not answer"
	if a := s.App; a != nil {
		app = fmt.Sprintf("🤖 **%s** · `%s`", md(a.Name, 40), a.ID)
		var reach []string
		if a.ApproximateGuildCount != nil {
			reach = append(reach, "≈"+plural(*a.ApproximateGuildCount, "server"))
		}
		if a.ApproximateUserInstallCount != nil {
			reach = append(reach, "≈"+plural(*a.ApproximateUserInstallCount, "user install"))
		}
		if a.ApproximateUserAuthorizationCount != nil {
			reach = append(reach, "≈"+plural(*a.ApproximateUserAuthorizationCount, "authorization"))
		}
		if len(reach) > 0 {
			app += "\n-# " + strings.Join(reach, " · ")
		}
	}
	cmds := Commands(len(b.DevIDs) > 0)
	commands := fmt.Sprintf("⌨️ **Commands** · %s, registered %s at start", plural(len(cmds), "command"), commandScope(b.CommandGuilds))

	top, _ := b.Store.TopGuilds(ctx, 10)
	servers := fmt.Sprintf("🏘️ **Servers seen** · %s · %s", plural(s.Guilds.Guilds, "server"), plural(s.Guilds.Memberships, "membership"))
	var options []discord.StringSelectMenuOption
	for _, g := range top {
		name := g.GuildID
		if gid, err := snowflake.Parse(g.GuildID); err == nil && c != nil {
			name = b.guildName(ctx, c.Rest, gid)
		}
		servers += fmt.Sprintf("\n-# **%s** · %s · last %s", md(name, 40), plural(g.Members, "member"), timestamp(g.LastSeen, "R"))
		options = append(options, discord.NewStringSelectMenuOption(clip(name, 100), g.GuildID).
			WithDescription(clip(fmt.Sprintf("%s · %s members", g.GuildID, num(g.Members)), 100)))
	}
	controls := []discord.ContainerSubComponent{}
	if len(options) > 0 {
		controls = append(controls, discord.NewActionRow(discord.NewStringSelectMenu("/dev/guild", "Forget a server's members…", options...)))
	}
	controls = append(controls, actionRow(discord.NewPrimaryButton("Re-sync commands", "/dev/do/sync/-").WithEmoji(discord.ComponentEmoji{Name: "⌨️"}), refresh("discord", "-")))
	accent := colorOK
	if !s.shardsReady() {
		accent = colorWarn
	}
	return devFrame("discord", "Discord", f, accent, []string{gateway, app, commands, servers}, controls...)
}

func (b *Bot) devFemme(ctx context.Context, f *flash) view {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	start := time.Now()
	err := b.API.Health(ctx)
	took := time.Since(start)
	health := fmt.Sprintf("🟢 **Healthy** · %s", ms(took))
	accent := colorOK
	if err != nil {
		health, accent = fmt.Sprintf("🔴 **Unreachable** after %s: %s", ms(took), md(err.Error(), 300)), colorError
	}
	version := ""
	if spec, err := b.API.OpenAPISpec(ctx); err == nil {
		version = "-# API version " + md(specVersion(spec), 40)
	}
	where := fmt.Sprintf("🎧 `%s`\n-# app client ID %s · requests time out after 15 s", strings.ReplaceAll(b.APIURL, "`", ""), masked(b.clientID))
	return devFrame("femme", "FmTracker", f, accent, []string{where, health + "\n" + version},
		actionRow(button("Check again", "🔄", "/dev/p/femme/-")))
}

// specVersion is info.version of an OpenAPI document, read without a YAML parser.
func specVersion(spec []byte) string {
	inInfo := false
	for line := range strings.SplitSeq(string(spec), "\n") {
		switch {
		case strings.HasPrefix(line, "info:"):
			inInfo = true
		case inInfo && !strings.HasPrefix(line, " "):
			return "unknown"
		case inInfo && strings.HasPrefix(strings.TrimSpace(line), "version:"):
			return strings.Trim(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "version:")), `"'`)
		}
	}
	return "unknown"
}

func (b *Bot) devRuntime(f *flash) view {
	bi, r, h := readBuild(), readRuntime(), readHost()
	build := fmt.Sprintf("🏗️ **Build** · %s · %s", md(bi.short(), 80), bi.Go)
	if bi.Time != "" {
		if t, err := time.Parse(time.RFC3339, bi.Time); err == nil {
			build += " · committed " + timestamp(t.Unix(), "R")
		}
	}
	build += fmt.Sprintf("\n-# pid %d on `%s` · %s/%s · %d CPUs · GOMAXPROCS %d · up %s",
		h.PID, strings.ReplaceAll(h.Name, "`", ""), h.OS, h.Arch, h.CPUs, h.MaxProcs, uptime(time.Since(b.ops.started)))
	memory := fmt.Sprintf("🧠 **Memory** · heap %s of %s · stacks %s · %s from the OS · RSS %s\n-# %s live objects · %s",
		bytesize(r.HeapAlloc), bytesize(r.HeapSys), bytesize(r.Stack), bytesize(r.Sys), cmpSize(h.RSS), num(int64(r.Objects)), plural(r.Goroutines, "goroutine"))
	gc := fmt.Sprintf("♻️ **GC** · %s · %s paused in total", plural(int64(r.NumGC), "cycle"), ms(r.PauseTotal))
	if !r.LastGC.IsZero() {
		gc += " · last " + timestamp(r.LastGC.Unix(), "R")
	}
	level := "fixed"
	if b.LogLevel != nil {
		level = b.LogLevel.Level().String()
	}
	logging := "📝 **Logging** · " + level + " and above"

	var options []discord.StringSelectMenuOption
	for _, l := range logLevels {
		options = append(options, discord.NewStringSelectMenuOption("Log "+strings.ToLower(l.String())+" and above", l.String()).
			WithDefault(b.LogLevel != nil && b.LogLevel.Level() == l))
	}
	menu := discord.NewStringSelectMenu("/dev/loglevel", "Log level…", options...).WithDisabled(b.LogLevel == nil)
	return devFrame("runtime", "Runtime", f, colorBrand, []string{build, memory, gc, logging},
		discord.NewActionRow(menu),
		actionRow(button("Run GC", "♻️", "/dev/do/gc/-"), button("Return memory to OS", "📤", "/dev/do/freeos/-"),
			discord.NewDangerButton("Shut down", "/dev/ask/shutdown/-").WithDisabled(b.Shutdown == nil), refresh("runtime", "-")))
}

func (b *Bot) devLogins(f *flash) view {
	b.mu.Lock()
	type row struct {
		id snowflake.ID
		p  *pendingLogin
	}
	rows := make([]row, 0, len(b.logins))
	for id, p := range b.logins {
		rows = append(rows, row{id, p})
	}
	b.mu.Unlock()
	slices.SortFunc(rows, func(a, b row) int { return a.p.started.Compare(b.p.started) })
	lines := []string{fmt.Sprintf("🔑 **%s** in this process", plural(len(rows), "sign-in"))}
	for i, r := range rows {
		if i == 15 {
			lines = append(lines, fmt.Sprintf("-# and %d more", len(rows)-15))
			break
		}
		lines = append(lines, fmt.Sprintf("-# <@%s> · started %s · expires %s", r.id, timestamp(r.p.started.Unix(), "R"), timestamp(r.p.expires.Unix(), "R")))
	}
	return devFrame("logins", "Sign-ins", f, colorBrand, []string{strings.Join(lines, "\n")},
		actionRow(discord.NewDangerButton("Cancel all", "/dev/ask/cancel-logins/-").WithDisabled(len(rows) == 0), refresh("logins", "-")))
}

func (b *Bot) devMaint(f *flash) view {
	msg, on := b.ops.maintenanceMessage()
	state := "🟢 **Off** · everyone can use ahorn"
	accent := colorOK
	toggle := discord.NewPrimaryButton("Turn on…", "/dev/maint").WithEmoji(discord.ComponentEmoji{Name: "🚧"})
	if on {
		state = fmt.Sprintf("🚧 **On** since %s\n>>> %s", timestamp(b.ops.maintenanceSince.Load(), "R"), multiline(msg, 500))
		accent = colorWarn
		toggle = discord.NewSuccessButton("Turn off", "/dev/do/maint-off/-").WithEmoji(discord.ComponentEmoji{Name: "✅"})
	}
	controls := []discord.InteractiveComponent{toggle}
	if on {
		controls = append(controls, button("Edit message…", "✏️", "/dev/maint"))
	}
	controls = append(controls, refresh("maint", "-"))
	return devFrame("maint", "Maintenance", f, accent, []string{state,
		"-# Everyone but developers gets the message instead of an answer; autocomplete goes quiet. Only this process: with several, turn it on in each. A restart turns it off."},
		actionRow(controls...))
}
