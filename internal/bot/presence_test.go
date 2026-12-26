package bot

import (
	"context"
	"encoding/json"
	"iter"
	"sync"
	"testing"
	"time"

	disgobot "github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/sharding"

	"github.com/elisiei/ahorn/internal/store"
)

// fakeShards locks like disgo's shard manager, where it matters: one lock, not reentrant, held
// for as long as Shards yields, and taken by Shard too.
type fakeShards struct {
	sharding.ShardManager
	mu     sync.Mutex
	shards []*fakeShard
}

func (m *fakeShards) Shards() iter.Seq[gateway.Gateway] {
	return func(yield func(gateway.Gateway) bool) {
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, s := range m.shards {
			if !yield(s) {
				return
			}
		}
	}
}

func (m *fakeShards) Shard(id int) gateway.Gateway {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.shards {
		if s.id == id {
			return s
		}
	}
	return nil
}

type fakeShard struct {
	gateway.Gateway
	id     int
	status gateway.Status
	mu     sync.Mutex
	sent   []gateway.MessageDataPresenceUpdate
}

func (s *fakeShard) ShardID() int                                 { return s.id }
func (s *fakeShard) Status() gateway.Status                       { return s.status }
func (s *fakeShard) Latency() time.Duration                       { return 40 * time.Millisecond }
func (s *fakeShard) Presence() *gateway.MessageDataPresenceUpdate { return nil }

func (s *fakeShard) Send(_ context.Context, op gateway.Opcode, d gateway.MessageData) error {
	if p, ok := d.(gateway.MessageDataPresenceUpdate); ok && op == gateway.OpcodePresenceUpdate {
		s.mu.Lock()
		s.sent = append(s.sent, p)
		s.mu.Unlock()
	}
	return nil
}

func (s *fakeShard) presences() []gateway.MessageDataPresenceUpdate {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]gateway.MessageDataPresenceUpdate(nil), s.sent...)
}

// within fails the test when do has not returned after a few seconds: a deadlock.
func within(t *testing.T, what string, do func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); do() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not return: deadlocked", what)
	}
}

// Sending the presence must not hold the shard manager's lock while asking it for a shard: that
// deadlocked every later look at the shards, /dev and /bot-stats included.
func TestPresenceReachesShardsWithoutDeadlock(t *testing.T) {
	ctx := context.Background()
	b, _ := devBot(t)
	ready, down := &fakeShard{id: 0, status: gateway.StatusReady}, &fakeShard{id: 1, status: gateway.StatusDisconnected}
	client := &disgobot.Client{ShardManager: &fakeShards{shards: []*fakeShard{ready, down}}}

	p := presence{Status: "idle", Activity: "listening", Text: "your scrobbles"}
	within(t, "setting the presence", func() {
		if err := b.setPresence(ctx, client, p); err != nil {
			t.Error(err)
		}
	})
	sent := ready.presences()
	if len(sent) != 1 || sent[0].Status != discord.OnlineStatusIdle || len(sent[0].Activities) != 1 || sent[0].Activities[0].Name != "your scrobbles" {
		t.Fatalf("ready shard got %+v", sent)
	}
	if len(down.presences()) != 0 {
		t.Fatal("a disconnected shard was sent the presence; it gets it when ready")
	}

	// The shards are still there to look at, as /dev and /bot-stats do.
	var s snapshot
	within(t, "the snapshot", func() { s = b.snapshot(ctx, client) })
	if len(s.Shards) != 2 || !s.Shards[0].Ready || s.Shards[1].Ready {
		t.Fatalf("shards = %+v", s.Shards)
	}

	// Another process changed it: this one follows, without deadlocking either.
	b.presence.mu.Lock()
	b.presence.client = client
	b.presence.mu.Unlock()
	if err := b.Store.PutSetting(ctx, storePresence(t, presence{Status: "dnd"})); err != nil {
		t.Fatal(err)
	}
	within(t, "following the presence", func() { b.syncPresence(ctx) })
	if sent := ready.presences(); len(sent) != 2 || sent[1].Status != discord.OnlineStatusDND || len(sent[1].Activities) != 0 {
		t.Fatalf("after following: %+v", sent)
	}
	within(t, "following again", func() { b.syncPresence(ctx) })
	if len(ready.presences()) != 2 {
		t.Fatal("an unchanged presence was sent again")
	}
}

// storePresence is p as another process stores it.
func storePresence(t *testing.T, p presence) store.PutSettingParams {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return store.PutSettingParams{Key: presenceKey, Value: string(raw), UpdatedAt: time.Now().Unix()}
}
