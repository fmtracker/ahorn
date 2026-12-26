package bot

import (
	"bufio"
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	disgobot "github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/elisiei/ahorn/internal/store"
)

// ops is what this process counts about itself, for /bot-stats and /dev. Everything here is per
// process: with several, each has its own.
type ops struct {
	started time.Time

	mu       sync.Mutex
	commands map[string]int64 // slash command → uses

	components, modals, autocompletes, failures atomic.Int64

	indexPaused            atomic.Bool
	passEnded, passTook    atomic.Int64 // Unix nanoseconds, nanoseconds
	indexJobs, indexFailed atomic.Int64
	maintenance            atomic.Pointer[string] // the message shown to everyone but devs; nil is off
	maintenanceSince       atomic.Int64
}

func newOps() *ops { return &ops{started: time.Now(), commands: map[string]int64{}} }

func (o *ops) countCommand(name string) {
	o.mu.Lock()
	o.commands[name]++
	o.mu.Unlock()
}

type commandUse struct {
	Name string
	Uses int64
}

// topCommands is the most used slash commands, and the total over all of them.
func (o *ops) topCommands(n int) ([]commandUse, int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var all []commandUse
	var total int64
	for _, name := range slices.Sorted(maps.Keys(o.commands)) {
		all = append(all, commandUse{name, o.commands[name]})
		total += o.commands[name]
	}
	slices.SortStableFunc(all, func(a, b commandUse) int { return cmp.Compare(b.Uses, a.Uses) })
	return all[:min(n, len(all))], total
}

func (o *ops) maintenanceMessage() (string, bool) {
	if m := o.maintenance.Load(); m != nil {
		return *m, true
	}
	return "", false
}

func (o *ops) setMaintenance(msg string) {
	if msg == "" {
		o.maintenance.Store(nil)
		return
	}
	if o.maintenance.Swap(&msg) == nil { // an edited message keeps "on since"
		o.maintenanceSince.Store(time.Now().Unix())
	}
}

// isDev reports whether id is in AHORN_DEV_IDS.
func (b *Bot) isDev(id snowflake.ID) bool { return b.DevIDs[id] }

// observe counts every interaction and, in maintenance, turns away everyone but devs.
func (b *Bot) observe(next handler.Handler) handler.Handler {
	return func(e *handler.InteractionEvent) error {
		switch i := e.Interaction.(type) {
		case discord.ApplicationCommandInteraction:
			b.ops.countCommand("/" + i.Data.CommandName())
		case discord.ComponentInteraction:
			b.ops.components.Add(1)
		case discord.ModalSubmitInteraction:
			b.ops.modals.Add(1)
		case discord.AutocompleteInteraction:
			b.ops.autocompletes.Add(1)
		}
		msg, on := b.ops.maintenanceMessage()
		if !on || b.isDev(e.User().ID) {
			return next(e)
		}
		if e.Type() == discord.InteractionTypeAutocomplete {
			return e.AutocompleteResult(nil)
		}
		return e.CreateMessage(notice(colorWarn, "ahorn is under maintenance", multiline(msg, 500), "Try again in a little while.").create(true))
	}
}

// snapshot is everything /bot-stats and the /dev panel show, read at once.
type snapshot struct {
	At       time.Time
	Uptime   time.Duration
	Build    buildInfo
	Host     hostInfo
	Runtime  runtimeInfo
	Shards   []shardInfo
	App      *discord.Application // nil when Discord did not answer
	DB       store.Info
	DBErr    error
	Links    store.LinkStatsRow
	LinksErr error
	Guilds   store.GuildStatsRow
	Femme    femmeInfo
	Art      cacheInfo
	Reads    cacheInfo
	Index    indexInfo
	Uses     []commandUse
	Commands int64 // slash commands run
	Clicks   int64 // buttons and menus
	Modals   int64
	Searches int64 // autocompletes
	Failures int64
	Logins   int // pending /login sign-ins
	Maint    string
	MaintOn  bool
}

type buildInfo struct {
	Go, Module, Revision, Time string
	Modified                   bool
}

type hostInfo struct {
	Name           string
	OS, Arch       string
	CPUs, MaxProcs int
	PID            int
	Load           []float64 // 1, 5 and 15 minutes; nil off Linux
	MemTotal       uint64    // bytes; 0 when unknown
	MemAvailable   uint64
	RSS            uint64 // this process
}

type runtimeInfo struct {
	Goroutines                     int
	HeapAlloc, HeapSys, Sys, Stack uint64
	NumGC                          uint32
	PauseTotal                     time.Duration
	LastGC                         time.Time
	Objects                        uint64
}

type shardInfo struct {
	ID      int
	Status  string
	Ready   bool
	Latency time.Duration
}

type femmeInfo struct {
	URL     string
	Latency time.Duration
	Err     error
}

type cacheInfo struct {
	Entries      int
	Hits, Misses int64
}

func (c cacheInfo) hitRate() string {
	if c.Hits+c.Misses == 0 {
		return "no reads yet"
	}
	return fmt.Sprintf("%.0f%% hits", 100*float64(c.Hits)/float64(c.Hits+c.Misses))
}

type indexInfo struct {
	Enabled, Paused bool
	Running         int
	PassEnded       time.Time // zero before the first pass
	PassTook        time.Duration
	Jobs, Failed    int64
}

// snapshot reads every part at once; slow or failing services only leave their part empty.
func (b *Bot) snapshot(ctx context.Context, client *disgobot.Client) snapshot {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	s := snapshot{At: time.Now(), Uptime: time.Since(b.ops.started), Build: readBuild(), Host: readHost(), Runtime: readRuntime()}
	s.Maint, s.MaintOn = b.ops.maintenanceMessage()
	var wg sync.WaitGroup
	wg.Go(func() { s.DB, s.DBErr = b.Store.Info(ctx) })
	wg.Go(func() {
		s.Links, s.LinksErr = b.Store.LinkStats(ctx, linkStatsAt(time.Now()))
		s.Guilds, _ = b.Store.GuildStats(ctx)
	})
	wg.Go(func() {
		s.Femme.URL = b.APIURL
		start := time.Now()
		s.Femme.Err = b.API.Health(ctx)
		s.Femme.Latency = time.Since(start)
	})
	if client != nil {
		if client.ShardManager != nil {
			for g := range client.ShardManager.Shards() {
				st := g.Status()
				s.Shards = append(s.Shards, shardInfo{ID: g.ShardID(), Status: st.String(), Ready: st.IsConnected(), Latency: g.Latency()})
			}
			slices.SortFunc(s.Shards, func(a, b shardInfo) int { return cmp.Compare(a.ID, b.ID) })
		}
		if client.Rest != nil {
			wg.Go(func() {
				// Approximate counts change slowly; a minute spares Discord's rate limit.
				s.App, _ = cached(b, "ops/application", time.Minute, func() (*discord.Application, error) {
					return client.Rest.GetCurrentApplication(rest.WithCtx(ctx))
				})
			})
		}
	}

	s.Art.Entries = b.art.Len()
	s.Art.Hits, s.Art.Misses = b.art.Stats()
	s.Reads.Entries = b.reads.Len()
	s.Reads.Hits, s.Reads.Misses = b.reads.Stats()

	b.indexMu.Lock()
	s.Index.Running = len(b.indexing)
	b.indexMu.Unlock()
	s.Index.Enabled, s.Index.Paused = b.IndexerOn, b.ops.indexPaused.Load()
	if n := b.ops.passEnded.Load(); n > 0 {
		s.Index.PassEnded = time.Unix(0, n)
	}
	s.Index.PassTook = time.Duration(b.ops.passTook.Load())
	s.Index.Jobs, s.Index.Failed = b.ops.indexJobs.Load(), b.ops.indexFailed.Load()

	s.Uses, s.Commands = b.ops.topCommands(6) // one more, as /dev is left out for most
	s.Clicks, s.Modals, s.Searches, s.Failures = b.ops.components.Load(), b.ops.modals.Load(), b.ops.autocompletes.Load(), b.ops.failures.Load()
	b.mu.Lock()
	s.Logins = len(b.logins)
	b.mu.Unlock()
	wg.Wait()
	return s
}

// publicSnapshotTTL is how long /bot-stats reuses a snapshot: anyone may run it, and each one
// scans links and guild_users and asks femme and Discord.
const publicSnapshotTTL = 20 * time.Second

// sharedSnapshot is a recent snapshot, shared by everyone asking within publicSnapshotTTL.
func (b *Bot) sharedSnapshot(ctx context.Context, client *disgobot.Client) snapshot {
	s, _ := cached(b, "ops/snapshot", publicSnapshotTTL, func() (snapshot, error) {
		// Not the asker's context: the load is shared with whoever asks meanwhile.
		return b.snapshot(context.WithoutCancel(ctx), client), nil
	})
	return s
}

func linkStatsAt(now time.Time) store.LinkStatsParams {
	return store.LinkStatsParams{FullBefore: now.Add(-fullEvery).Unix(), UpdateBefore: now.Add(-updateEvery).Unix(), Now: now.Unix()}
}

// multiline escapes text for Discord markdown like md, but keeps its line breaks.
func multiline(s string, max int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i, l := range lines {
		lines[i] = md(l, max)
	}
	out := strings.Join(lines, "\n")
	if utf8.RuneCountInString(out) > max {
		out = clip(out, max)
	}
	return out
}

func readBuild() buildInfo {
	out := buildInfo{Go: runtime.Version()}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return out
	}
	out.Module = bi.Main.Version
	for _, kv := range bi.Settings {
		switch kv.Key {
		case "vcs.revision":
			out.Revision = kv.Value
		case "vcs.time":
			out.Time = kv.Value
		case "vcs.modified":
			out.Modified = kv.Value == "true"
		}
	}
	return out
}

// short is the revision as git abbreviates it, marked when the tree had changes.
func (bi buildInfo) short() string {
	rev := bi.Revision
	if rev == "" {
		rev = cmp.Or(bi.Module, "unknown build")
	} else if len(rev) > 7 {
		rev = rev[:7]
	}
	if bi.Modified {
		rev += " (modified)"
	}
	return rev
}

func readHost() hostInfo {
	h := hostInfo{OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU(), MaxProcs: runtime.GOMAXPROCS(0), PID: os.Getpid()}
	h.Name, _ = os.Hostname()
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		if f := strings.Fields(string(b)); len(f) >= 3 {
			for _, v := range f[:3] {
				n, _ := strconv.ParseFloat(v, 64)
				h.Load = append(h.Load, n)
			}
		}
	}
	kb := procKB("/proc/meminfo", "MemTotal:", "MemAvailable:")
	h.MemTotal, h.MemAvailable = kb[0], kb[1]
	h.RSS = procKB("/proc/self/status", "VmRSS:")[0]
	return h
}

// procKB reads "Key: 123 kB" lines of a /proc file, in bytes; 0 for what is missing.
func procKB(path string, keys ...string) []uint64 {
	out := make([]uint64, len(keys))
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		if i := slices.Index(keys, fields[0]); i >= 0 {
			n, _ := strconv.ParseUint(fields[1], 10, 64)
			out[i] = n * 1024
		}
	}
	return out
}

func readRuntime() runtimeInfo {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	r := runtimeInfo{
		Goroutines: runtime.NumGoroutine(), HeapAlloc: m.HeapAlloc, HeapSys: m.HeapSys, Sys: m.Sys, Stack: m.StackInuse,
		NumGC: m.NumGC, PauseTotal: time.Duration(m.PauseTotalNs), Objects: m.HeapObjects,
	}
	if m.LastGC > 0 {
		r.LastGC = time.Unix(0, int64(m.LastGC))
	}
	return r
}

// bytesize is a size in binary units: 512 B, 3.4 MiB.
func bytesize[T ~int64 | ~uint64](n T) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := float64(unit), 0
	for v := float64(n) / unit; v >= unit && exp < 4; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/div, "KMGTP"[exp])
}

// ms is a short latency: 0.4 ms, 12 ms, 1.2 s.
func ms(d time.Duration) string {
	switch {
	case d < time.Millisecond:
		return fmt.Sprintf("%.1f ms", float64(d)/float64(time.Millisecond))
	case d < time.Second:
		return fmt.Sprintf("%d ms", d.Milliseconds())
	default:
		return fmt.Sprintf("%.1f s", d.Seconds())
	}
}

// uptime is a coarse duration: 3d 4h, 5h 12m, 42m, 12s.
func uptime(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	return span(d)
}
