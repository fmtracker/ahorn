package bot

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	disgobot "github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
)

// The /dev panel's Presence page: the bot's status and activity, for every process and shard.
// The status menu applies at once; the activity is set in a form, as it needs a text.

var (
	statusLabels   = map[string]string{"online": "Online", "idle": "Idle", "dnd": "Do not disturb", "invisible": "Invisible"}
	statusEmoji    = map[string]string{"online": "🟢", "idle": "🌙", "dnd": "⛔", "invisible": "⚫"}
	activityLabels = map[string]string{"playing": "Playing …", "listening": "Listening to …", "watching": "Watching …", "competing": "Competing in …", "custom": "Custom status"}
)

func (b *Bot) devPresence(ctx context.Context, f *flash) view {
	p, err := b.storedPresence(ctx)
	if err != nil {
		return devFrame("presence", "Presence", devFail("Database: %s", md(err.Error(), 300)), colorError, nil)
	}
	now := "🟢 **Never set** · Discord's default: online, no activity"
	if p != (presence{}) {
		now = "**Now** · " + md(p.String(), 200)
	}
	about := "-# Sent to every shard of this process at once, to each shard again whenever it connects; other processes follow within a minute."
	current := cmpOr(p.Status, "online")
	options := make([]discord.StringSelectMenuOption, len(statuses))
	for i, s := range statuses {
		options[i] = discord.NewStringSelectMenuOption(statusLabels[s], s).WithEmoji(discord.ComponentEmoji{Name: statusEmoji[s]}).WithDefault(s == current)
	}
	return devFrame("presence", "Presence", f, colorBrand, []string{now, about},
		discord.NewActionRow(discord.NewStringSelectMenu("/dev/status", "Status…", options...)),
		actionRow(
			discord.NewPrimaryButton("Set activity…", "/dev/activity").WithEmoji(discord.ComponentEmoji{Name: "🎧"}),
			button("Clear activity", "🧹", "/dev/do/clear-activity/-").WithDisabled(p.Activity == ""),
			refresh("presence", "-"),
		))
}

// onDevStatus sets the status from the menu, keeping the activity: /dev/status.
func (b *Bot) onDevStatus(data discord.SelectMenuInteractionData, e *handler.ComponentEvent) error {
	sel, ok := data.(discord.StringSelectMenuInteractionData)
	if !ok || len(sel.Values) == 0 || !slices.Contains(statuses, sel.Values[0]) {
		return fmt.Errorf("bad status menu %q", e.Data.CustomID())
	}
	if err := e.DeferUpdateMessage(); err != nil {
		return err
	}
	b.Log.Warn("dev action", "dev", e.User().ID, "action", "status", "status", sel.Values[0])
	f := b.changePresence(e.Ctx, e.Client(), func(p *presence) { p.Status = sel.Values[0] })
	return edit(e, b.devView(e.Ctx, e.Client(), "presence", "-", f))
}

// onDevActivity opens the activity form: /dev/activity.
func (b *Bot) onDevActivity(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	ctx, cancel := context.WithTimeout(e.Ctx, 5*time.Second)
	defer cancel()
	p, _ := b.storedPresence(ctx)
	kind := cmpOr(p.Activity, "listening")
	options := make([]discord.StringSelectMenuOption, len(activities))
	for i, a := range activities {
		options[i] = discord.NewStringSelectMenuOption(activityLabels[a], a).WithDefault(a == kind)
	}
	text := discord.NewShortTextInput("text").WithRequired(true).WithMaxLength(maxActivity).WithPlaceholder("your scrobbles")
	if p.Text != "" {
		text = text.WithValue(p.Text)
	}
	return e.Modal(discord.NewModalCreate("/dev/m/activity", "Bot activity",
		discord.NewLabel("What it does", discord.NewStringSelectMenu("activity", "Activity", options...)),
		discord.NewLabel("Text", text),
	))
}

// onDevActivitySubmit sets the activity from the form, keeping the status.
func (b *Bot) onDevActivitySubmit(e *handler.ModalEvent) error {
	kind := ""
	if v := e.Data.StringValues("activity"); len(v) > 0 {
		kind = v[0]
	}
	text := strings.TrimSpace(e.Data.Text("text"))
	if err := e.DeferUpdateMessage(); err != nil {
		return err
	}
	var f *flash
	switch {
	case !slices.Contains(activities, kind):
		f = devFail("Pick an activity.")
	case text == "":
		f = devFail("An activity needs a text.")
	default:
		b.Log.Warn("dev action", "dev", e.User().ID, "action", "activity", "activity", kind, "text", text)
		f = b.changePresence(e.Ctx, e.Client(), func(p *presence) { p.Activity, p.Text = kind, text })
	}
	return edit(e, b.devView(e.Ctx, e.Client(), "presence", "-", f))
}

// changePresence changes the stored presence with change and sends it out.
func (b *Bot) changePresence(ctx context.Context, c *disgobot.Client, change func(*presence)) *flash {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	p, err := b.storedPresence(ctx)
	if err != nil {
		return devFail("Database: %s", md(err.Error(), 300))
	}
	if p.Status == "" {
		p.Status = "online"
	}
	change(&p)
	if err := b.setPresence(ctx, c, p); err != nil {
		return devFail("Stored, but not every shard took it: %s. They get it when they next connect.", md(err.Error(), 200))
	}
	return devOK("Presence is now %s.", md(p.String(), 160))
}
