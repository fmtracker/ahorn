package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	disgobot "github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"

	"github.com/elisiei/ahorn/internal/store"
)

// The bot's presence, its status and activity, is a gateway setting of each shard: Discord
// forgets it when a shard connects again, and disgo sends only the presence a shard started with.
// So ahorn keeps it in the database, sends it to every shard of this process when it changes and
// to each shard when it is ready, and every process follows changes made by another within
// presenceSync.

const (
	presenceKey  = "presence"
	presenceSync = time.Minute
	maxActivity  = 128 // Discord cuts activity texts here
)

// presence is what /bot-profile presence sets.
type presence struct {
	Status   string `json:"status"`   // online, idle, dnd or invisible
	Activity string `json:"activity"` // playing, listening, watching, competing or custom; empty for none
	Text     string `json:"text"`
}

var (
	statuses   = []string{"online", "idle", "dnd", "invisible"}
	activities = []string{"playing", "listening", "watching", "competing", "custom"}
)

// opts is the whole presence as gateway options: status and activity, no activity included.
func (p presence) opts() []gateway.PresenceOpt {
	status := discord.OnlineStatus(p.Status)
	if p.Status == "" {
		status = discord.OnlineStatusOnline
	}
	opts := []gateway.PresenceOpt{
		gateway.WithOnlineStatus(status),
		func(u *gateway.MessageDataPresenceUpdate) { u.Activities = []discord.Activity{} }, // [] clears; null is refused
	}
	switch p.Activity {
	case "playing":
		opts = append(opts, gateway.WithPlayingActivity(p.Text))
	case "listening":
		opts = append(opts, gateway.WithListeningActivity(p.Text))
	case "watching":
		opts = append(opts, gateway.WithWatchingActivity(p.Text))
	case "competing":
		opts = append(opts, gateway.WithCompetingActivity(p.Text))
	case "custom":
		opts = append(opts, gateway.WithCustomActivity(p.Text))
	}
	return opts
}

// String is the presence as Discord shows it: "online · Listening to music".
func (p presence) String() string {
	status := p.Status
	if status == "" {
		status = "online"
	}
	dot := map[string]string{"online": "🟢", "idle": "🌙", "dnd": "⛔", "invisible": "⚫"}[status]
	if status == "dnd" {
		status = "do not disturb"
	}
	line := dot + " " + status
	switch p.Activity {
	case "":
	case "custom":
		line += " · " + p.Text
	case "listening":
		line += " · Listening to " + p.Text
	case "competing":
		line += " · Competing in " + p.Text
	default:
		line += " · " + strings.ToUpper(p.Activity[:1]) + p.Activity[1:] + " " + p.Text
	}
	return line
}

// presenceState is the stored presence and the Discord client of this process, once a shard is
// ready.
type presenceState struct {
	mu      sync.Mutex
	client  *disgobot.Client
	applied *presence // what this process last sent
}

func (b *Bot) storedPresence(ctx context.Context) (presence, error) {
	var p presence
	raw, err := b.Store.GetSetting(ctx, presenceKey)
	if errors.Is(err, store.ErrNotFound) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal([]byte(raw), &p)
}

// setPresence stores p for every process and sends it to this process's shards.
func (b *Bot) setPresence(ctx context.Context, client *disgobot.Client, p presence) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err := b.Store.PutSetting(ctx, store.PutSettingParams{Key: presenceKey, Value: string(raw), UpdatedAt: time.Now().Unix()}); err != nil {
		return err
	}
	return b.sendPresence(ctx, client, p)
}

// data is p as the gateway's presence message: the whole presence, so nothing of an earlier one
// stays.
func (p presence) data() gateway.MessageDataPresenceUpdate {
	var u gateway.MessageDataPresenceUpdate
	for _, opt := range p.opts() {
		opt(&u)
	}
	return u
}

// shardsOf is the shards of this process. disgo's shard manager holds its lock, which is not
// reentrant, for as long as Shards yields: calling it again inside that loop, as
// SetPresenceForShard does to find the shard, blocks forever and every shard operation after it.
// So the shards are copied out first.
func shardsOf(client *disgobot.Client) []gateway.Gateway {
	if client == nil || client.ShardManager == nil {
		return nil
	}
	var shards []gateway.Gateway
	for g := range client.ShardManager.Shards() {
		shards = append(shards, g)
	}
	return shards
}

// sendPresence sends p to every connected shard of this process.
func (b *Bot) sendPresence(ctx context.Context, client *disgobot.Client, p presence) error {
	var errs []error
	for _, g := range shardsOf(client) {
		if !g.Status().IsConnected() {
			continue // it gets the presence when it is ready
		}
		if err := g.Send(ctx, gateway.OpcodePresenceUpdate, p.data()); err != nil {
			errs = append(errs, fmt.Errorf("shard %d: %w", g.ShardID(), err))
		}
	}
	b.presence.mu.Lock()
	b.presence.applied = &p
	b.presence.mu.Unlock()
	return errors.Join(errs...)
}

// OnReady gives a shard that has just connected the stored presence, and keeps the client for
// later changes.
func (b *Bot) OnReady(e *events.Ready) {
	b.presence.mu.Lock()
	b.presence.client = e.Client()
	b.presence.mu.Unlock()
	ctx, cancel := context.WithTimeout(b.ctx, 10*time.Second)
	defer cancel()
	p, err := b.storedPresence(ctx)
	if err != nil {
		b.Log.Warn("read presence", "err", err)
		return
	}
	if p == (presence{}) {
		return // never set: Discord's default
	}
	shard := e.Client().ShardManager.Shard(e.ShardID())
	if shard == nil {
		return
	}
	if err := shard.Send(ctx, gateway.OpcodePresenceUpdate, p.data()); err != nil {
		b.Log.Warn("set presence", "shard", e.ShardID(), "err", err)
	}
}

// syncPresence follows a presence another process stored.
func (b *Bot) syncPresence(ctx context.Context) {
	b.presence.mu.Lock()
	client, applied := b.presence.client, b.presence.applied
	b.presence.mu.Unlock()
	if client == nil {
		return
	}
	p, err := b.storedPresence(ctx)
	if err != nil || p == (presence{}) || (applied != nil && *applied == p) {
		return
	}
	if err := b.sendPresence(ctx, client, p); err != nil {
		b.Log.Warn("follow presence", "err", err)
	}
}
