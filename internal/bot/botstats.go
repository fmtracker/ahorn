package bot

import (
	"fmt"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"

	"github.com/elisiei/ahorn/internal/store"
)

// /bot-stats is ahorn's health for anyone, privately. Developers also see where it runs: host,
// database and femme addresses, and error details.

func (b *Bot) onBotStats(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	return edit(e, renderBotStats(b.sharedSnapshot(e.Ctx, e.Client()), b.isDev(e.User().ID), b.Store.Describe()))
}

func (b *Bot) onBotStatsRefresh(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	if err := e.DeferUpdateMessage(); err != nil {
		return err
	}
	return edit(e, renderBotStats(b.sharedSnapshot(e.Ctx, e.Client()), b.isDev(e.User().ID), b.Store.Describe()))
}

func renderBotStats(s snapshot, dev bool, dbAddr string) view {
	parts := []discord.ContainerSubComponent{
		discord.NewTextDisplay(fmt.Sprintf("-# 🩺 ahorn diagnostics\n## Bot stats\n-# up %s · build %s · %s · as of %s",
			uptime(s.Uptime), s.Build.short(), s.Build.Go, timestamp(s.At.Unix(), "T"))),
	}
	if s.MaintOn {
		parts = append(parts, discord.NewTextDisplay("🚧 **Maintenance mode:** "+multiline(s.Maint, 200)))
	}
	parts = append(parts, discord.NewSmallSeparator())
	parts = append(parts, statsParts(s, dev, dbAddr)...)
	buttons := []discord.InteractiveComponent{
		discord.NewSecondaryButton("Refresh", "/botstats").WithEmoji(discord.ComponentEmoji{Name: "🔄"}),
	}
	if dev {
		buttons = append(buttons, discord.NewPrimaryButton("Dev panel", "/dev/p/home/-").WithEmoji(discord.ComponentEmoji{Name: "🧰"}))
	}
	parts = append(parts, discord.NewSmallSeparator(), actionRow(buttons...))
	return card(s.accent(), parts...)
}

// accent is red when the database is down, amber when anything else is degraded, else green.
func (s snapshot) accent() int {
	switch {
	case s.DBErr != nil:
		return colorError
	case s.Femme.Err != nil || !s.shardsReady() || s.MaintOn || s.Index.Paused:
		return colorWarn
	}
	return colorOK
}

func (s snapshot) shardsReady() bool {
	for _, sh := range s.Shards {
		if !sh.Ready {
			return false
		}
	}
	return true
}

func dot(ok bool) string {
	if ok {
		return "🟢"
	}
	return "🔴"
}

// statsParts is the body shared by /bot-stats and the /dev overview.
func statsParts(s snapshot, dev bool, dbAddr string) []discord.ContainerSubComponent {
	var services, data, process []string

	// Discord.
	switch ready := countReady(s.Shards); {
	case len(s.Shards) == 0:
		services = append(services, "⚪ **Discord** · no gateway shards in this process")
	default:
		services = append(services, fmt.Sprintf("%s **Discord** · %d/%d shards connected · %s heartbeat",
			dot(ready == len(s.Shards)), ready, len(s.Shards), ms(avgLatency(s.Shards))))
	}
	if a := s.App; a != nil {
		var reach []string
		if a.ApproximateGuildCount != nil {
			reach = append(reach, "≈"+plural(*a.ApproximateGuildCount, "server"))
		}
		if a.ApproximateUserInstallCount != nil {
			reach = append(reach, "≈"+plural(*a.ApproximateUserInstallCount, "user install"))
		}
		if len(reach) > 0 {
			services = append(services, "-# "+strings.Join(reach, " · "))
		}
	}

	// femme.
	if s.Femme.Err != nil {
		line := "🔴 **FmTracker** · unreachable"
		if dev {
			line += ": " + md(s.Femme.Err.Error(), 160)
		}
		services = append(services, line)
	} else {
		services = append(services, fmt.Sprintf("🟢 **FmTracker** · healthy · %s", ms(s.Femme.Latency)))
	}

	// PostgreSQL.
	if s.DBErr != nil {
		line := "🔴 **Database** · unreachable"
		if dev {
			line += ": " + md(s.DBErr.Error(), 160)
		}
		services = append(services, line)
	} else {
		d := s.DB
		services = append(services,
			fmt.Sprintf("🟢 **Database** · PostgreSQL %s · %s · schema %d · %s", md(firstWord(d.Version), 20), ms(d.Ping), d.Migration, bytesize(d.Size)),
			fmt.Sprintf("-# connections: %d in use · %d idle · %d max", d.Pool.InUse, d.Pool.Idle, d.Pool.Max))
	}

	// What ahorn knows.
	if s.LinksErr == nil {
		l := s.Links
		data = append(data, fmt.Sprintf("👤 **%s** linked (%s private) · %s counted · seen in %s",
			num(l.Links), num(l.Private), plural(l.Plays, "play"), plural(s.Guilds.Guilds, "server")))
	}
	if rows := tableRows(s.DB.Tables); rows != "" {
		data = append(data, "-# "+rows)
	}
	data = append(data, indexLine(s))
	if s.LinksErr == nil {
		data = append(data, fmt.Sprintf("-# %s waiting for a first index · %s due for a rebuild · %s due for an update · %s indexing now",
			num(s.Links.NeverIndexed), num(s.Links.DueFull), num(s.Links.DueUpdate), num(s.Index.Running)))
	}
	data = append(data, fmt.Sprintf("⚡ **Caches** · answers: %s, %s · covers: %s, %s",
		plural(s.Reads.Entries, "entry"), s.Reads.hitRate(), num(s.Art.Entries), s.Art.hitRate()))
	usage := fmt.Sprintf("📈 **Since start** · %s · %s · %s · %s",
		plural(s.Commands, "command"), plural(s.Clicks, "click"), plural(s.Searches, "search"), plural(s.Failures, "failure"))
	if len(s.Uses) > 0 {
		var top []string
		for _, u := range s.Uses {
			if u.Name == "/dev" && !dev || len(top) == 5 {
				continue
			}
			top = append(top, fmt.Sprintf("`%s` %s", u.Name, num(u.Uses)))
		}
		if len(top) > 0 {
			usage += "\n-# most used: " + strings.Join(top, " · ")
		}
	}
	data = append(data, usage)

	// The process and its host.
	r, h := s.Runtime, s.Host
	process = append(process, fmt.Sprintf("⚙️ **Process** · heap %s · RSS %s · %s · %s",
		bytesize(r.HeapAlloc), cmpSize(h.RSS), plural(r.Goroutines, "goroutine"), plural(int64(r.NumGC), "GC")))
	hostLine := fmt.Sprintf("🖥️ **Host** · %s/%s · %s", h.OS, h.Arch, plural(h.CPUs, "CPU"))
	if len(h.Load) == 3 {
		hostLine += fmt.Sprintf(" · load %.2f / %.2f / %.2f", h.Load[0], h.Load[1], h.Load[2])
	}
	if h.MemTotal > 0 {
		hostLine += fmt.Sprintf(" · memory %s of %s used", bytesize(h.MemTotal-h.MemAvailable), bytesize(h.MemTotal))
	}
	process = append(process, hostLine)
	if dev {
		process = append(process, fmt.Sprintf("-# host `%s` · pid %d · db `%s` · femme `%s`",
			strings.ReplaceAll(h.Name, "`", ""), h.PID, strings.ReplaceAll(dbAddr, "`", ""), strings.ReplaceAll(s.Femme.URL, "`", "")))
	}

	return []discord.ContainerSubComponent{
		discord.NewTextDisplay(strings.Join(services, "\n")),
		discord.NewSmallSeparator(),
		discord.NewTextDisplay(strings.Join(data, "\n")),
		discord.NewSmallSeparator(),
		discord.NewTextDisplay(strings.Join(process, "\n")),
	}
}

func indexLine(s snapshot) string {
	i := s.Index
	var state string
	switch {
	case !i.Enabled:
		state = "⚪ **Indexer** · off in this process (AHORN_INDEXER=0)"
	case i.Paused:
		state = "⏸️ **Indexer** · paused"
	case i.PassEnded.IsZero():
		state = "🟡 **Indexer** · first pass running"
	default:
		state = fmt.Sprintf("🟢 **Indexer** · last pass %s, took %s", timestamp(i.PassEnded.Unix(), "R"), ms(i.PassTook))
	}
	if i.Jobs > 0 || i.Failed > 0 {
		state += fmt.Sprintf(" · %s, %s failed", plural(i.Jobs, "job"), num(i.Failed))
	}
	return state
}

func countReady(shards []shardInfo) int {
	n := 0
	for _, s := range shards {
		if s.Ready {
			n++
		}
	}
	return n
}

func avgLatency(shards []shardInfo) time.Duration {
	var sum time.Duration
	n := 0
	for _, s := range shards {
		if s.Latency > 0 {
			sum += s.Latency
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / time.Duration(n)
}

// tableRows is the estimated rows of each table: "links 42 · plays ≈1.2M".
func tableRows(tables []store.Table) string {
	var out []string
	for _, t := range tables {
		out = append(out, fmt.Sprintf("%s ≈%s", strings.ReplaceAll(t.Name, "_", " "), compact(t.Rows)))
	}
	return strings.Join(out, " · ")
}

// compact is a count at a glance: 950, 12.3k, 1.2M.
func compact(n int64) string {
	switch {
	case n < 10_000:
		return num(n)
	case n < 1_000_000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	default:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	}
}

// cmpSize is a size, or "?" when unknown.
func cmpSize(n uint64) string {
	if n == 0 {
		return "?"
	}
	return bytesize(n)
}

func firstWord(s string) string {
	if f := strings.Fields(s); len(f) > 0 {
		return f[0]
	}
	return s
}
