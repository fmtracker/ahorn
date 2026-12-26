package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/disgoorg/disgo"
	disgobot "github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/sharding"
	"github.com/disgoorg/snowflake/v2"
	fmtracker "github.com/fmtracker/libgo"

	ahornbot "github.com/elisiei/ahorn/internal/bot"
	"github.com/elisiei/ahorn/internal/store"
	"github.com/elisiei/ahorn/internal/web"
)

// serveWeb runs the sign-in pages femme's FEMME_WEB_URL points at. A listen failure is fatal;
// a later serve failure stops the bot. The returned func shuts the server down gracefully.
func serveWeb(stop context.CancelFunc, log *slog.Logger, addr string, site *web.Server) (func(), error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("web listen: %w", err)
	}
	srv := &http.Server{
		Handler:           site.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("web server failed", "err", err)
			stop()
		}
	}()
	log.Info("web sign-in pages listening", "addr", ln.Addr().String())
	return func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}, nil
}

func main() {
	log, level := newLogger()
	slog.SetDefault(log)
	if err := run(log, level); err != nil {
		log.Error("ahorn exited", "err", err)
		os.Exit(1)
	}
}

// newLogger logs at AHORN_LOG_LEVEL; the returned level can be changed while running, from /dev.
func newLogger() (*slog.Logger, *slog.LevelVar) {
	level := new(slog.LevelVar)
	var l slog.Level
	if l.UnmarshalText([]byte(os.Getenv("AHORN_LOG_LEVEL"))) == nil {
		level.Set(l)
	}
	opts := &slog.HandlerOptions{Level: level}
	if os.Getenv("AHORN_LOG_FORMAT") == "json" {
		return slog.New(slog.NewJSONHandler(os.Stderr, opts)), level
	}
	return slog.New(slog.NewTextHandler(os.Stderr, opts)), level
}

// withoutUserinfo is a URL fit for showing: any user and password in it are dropped.
func withoutUserinfo(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "(unparsable URL)"
	}
	u.User = nil
	return u.String()
}

// devIDs reads AHORN_DEV_IDS, the Discord user IDs allowed to use /dev: "123,456".
func devIDs() (map[snowflake.ID]bool, error) {
	ids := map[snowflake.ID]bool{}
	for part := range strings.SplitSeq(os.Getenv("AHORN_DEV_IDS"), ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		id, err := snowflake.Parse(part)
		if err != nil || id == 0 {
			return nil, fmt.Errorf("AHORN_DEV_IDS: %q is not a Discord user ID", part)
		}
		ids[id] = true
	}
	return ids, nil
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// shardOpts reads DISCORD_SHARD_IDS ("0,1,2") and DISCORD_SHARD_COUNT for splitting shards
// across processes. Unset, one process runs every shard Discord recommends.
func shardOpts() ([]sharding.ConfigOpt, error) {
	opts := []sharding.ConfigOpt{
		sharding.WithAutoScaling(true),
		sharding.WithGatewayConfigOpts(
			gateway.WithIntents(gateway.IntentsNone),
			gateway.WithCompression(gateway.CompressionZstdStream),
		),
	}
	ids, count := os.Getenv("DISCORD_SHARD_IDS"), os.Getenv("DISCORD_SHARD_COUNT")
	if ids == "" && count == "" {
		return opts, nil
	}
	n, err := strconv.Atoi(count)
	if err != nil || n < 1 {
		return nil, errors.New("DISCORD_SHARD_COUNT must be a positive integer when DISCORD_SHARD_IDS is set")
	}
	var shards []int
	if ids == "" {
		for id := range n {
			shards = append(shards, id)
		}
	} else {
		for part := range strings.SplitSeq(ids, ",") {
			id, err := strconv.Atoi(strings.TrimSpace(part))
			if err != nil || id < 0 || id >= n {
				return nil, fmt.Errorf("DISCORD_SHARD_IDS: %q is not a shard below %d", part, n)
			}
			shards = append(shards, id)
		}
	}
	// Fixed shard layouts must not re-shard on their own.
	return append(opts, sharding.WithShardCount(n), sharding.WithShardIDs(shards...), sharding.WithAutoScaling(false)), nil
}

func run(log *slog.Logger, level *slog.LevelVar) error {
	token := os.Getenv("DISCORD_TOKEN")
	if token == "" {
		return errors.New("DISCORD_TOKEN is required")
	}
	clientID := os.Getenv("FEMME_CLIENT_ID")
	if clientID == "" {
		return errors.New("FEMME_CLIENT_ID is required: register an app with POST /v1/me/apps on femme")
	}
	apiURL := env("FEMME_API_URL", "http://127.0.0.1:5882")
	dbURL := os.Getenv("AHORN_DATABASE_URL")
	if dbURL == "" {
		return errors.New("AHORN_DATABASE_URL is required, such as postgres://ahorn@127.0.0.1:5433/ahorn (devenv up starts one)")
	}
	shards, err := shardOpts()
	if err != nil {
		return err
	}
	devs, err := devIDs()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, dbURL)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()

	api, err := newFemmeClient(apiURL, clientID)
	if err != nil {
		return err
	}
	if addr := os.Getenv("AHORN_WEB_LISTEN"); addr != "" {
		shutdown, err := serveWeb(stop, log, addr, &web.Server{API: api, Log: log, TrustProxy: os.Getenv("AHORN_WEB_TRUST_PROXY") == "1"})
		if err != nil {
			return err
		}
		defer shutdown()
	}

	var guildIDs []snowflake.ID
	if gid := snowflake.GetEnv("DISCORD_GUILD_ID"); gid != 0 {
		guildIDs = append(guildIDs, gid)
	}
	indexer := os.Getenv("AHORN_INDEXER") != "0"

	app := ahornbot.New(ctx, api, clientID, st, log)
	app.DevIDs, app.LogLevel, app.Shutdown = devs, level, stop
	app.APIURL, app.CommandGuilds, app.IndexerOn = withoutUserinfo(apiURL), guildIDs, indexer
	// The FmTracker website names link to; set but empty turns the links off.
	if web, ok := os.LookupEnv("FMTRACKER_WEB_URL"); ok {
		if err := app.SetWebsite(web); err != nil {
			return fmt.Errorf("FMTRACKER_WEB_URL: %w", err)
		}
	}
	r := handler.New()
	app.Register(r)

	client, err := disgo.New(token,
		disgobot.WithLogger(log),
		disgobot.WithShardManagerConfigOpts(shards...),
		// Slash commands need no gateway intents or cached state.
		disgobot.WithCacheConfigOpts(cache.WithCaches(cache.FlagsNone)),
		// Each interaction runs in its own goroutine so slow API calls never block a shard.
		disgobot.WithEventManagerConfigOpts(disgobot.WithAsyncEventsEnabled()),
		disgobot.WithEventListeners(r),
		disgobot.WithEventListenerFunc(func(e *events.Ready) {
			log.Info("shard ready", "shard", e.ShardID(), "user", e.User.Username)
			app.OnReady(e) // the presence /bot-profile set
		}),
	)
	if err != nil {
		return fmt.Errorf("build bot: %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client.Close(closeCtx)
	}()

	if err := handler.SyncCommands(client, ahornbot.Commands(len(devs) > 0), guildIDs); err != nil {
		return fmt.Errorf("sync commands: %w", err)
	}

	// The play index behind Who Knows. With several processes on one database, AHORN_INDEXER=0
	// leaves the work to the others; running it in more than one is safe, only redundant.
	go app.Housekeep(ctx)
	indexed := make(chan struct{})
	if indexer {
		go func() {
			defer close(indexed)
			app.RunIndexer(ctx)
		}()
	} else {
		close(indexed)
	}

	log.Info("starting", "api", withoutUserinfo(apiURL), "db", st.Describe(), "devs", len(devs))
	if err := client.OpenShardManager(ctx); err != nil {
		return fmt.Errorf("open shards: %w", err)
	}
	<-ctx.Done()
	log.Info("shutting down")
	// Pending logins tell their users ahorn restarted before the gateway closes.
	app.Wait()
	<-indexed
	return nil
}

// newFemmeClient is the one femme client the bot and the sign-in pages share. The app's client ID
// is its API key, for the higher rate limit of reads without a user's token. Connections are
// pooled for many concurrent users, and the sign-in pages' visitor addresses are forwarded.
func newFemmeClient(apiURL, clientID string) (*fmtracker.Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 256
	transport.MaxIdleConnsPerHost = 64
	api, err := fmtracker.NewClient(apiURL,
		fmtracker.WithAPIKey(clientID),
		fmtracker.WithUserAgent("ahorn (Discord bot)"),
		fmtracker.WithHTTPClient(&http.Client{Timeout: 15 * time.Second, Transport: web.ForwardClientIP(transport)}),
	)
	if err != nil {
		return nil, fmt.Errorf("FEMME_API_URL: %w", err)
	}
	return api, nil
}
