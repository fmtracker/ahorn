package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/disgoorg/disgo"
	disgobot "github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	ahornbot "github.com/elisiei/ahorn/internal/bot"
	"github.com/elisiei/ahorn/internal/femme"
	"github.com/elisiei/ahorn/internal/store"
)

func main() {
	if err := run(); err != nil {
		slog.Error("ahorn exited", slog.Any("err", err))
		os.Exit(1)
	}
}

func run() error {
	token := os.Getenv("DISCORD_TOKEN")
	if token == "" {
		return errors.New("DISCORD_TOKEN is required")
	}
	apiURL := os.Getenv("FEMME_API_URL")
	if apiURL == "" {
		apiURL = "http://127.0.0.1:5882"
	}
	dbPath := os.Getenv("AHORN_DB_PATH")
	if dbPath == "" {
		dbPath = "ahorn.db"
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	queries, err := store.Open(ctx, dbPath)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer queries.Close()

	app := &ahornbot.Bot{
		API:   femme.New(apiURL),
		Store: queries,
	}
	r := handler.New()
	app.Register(r)

	client, err := disgo.New(token,
		disgobot.WithDefaultGateway(),
		disgobot.WithEventListeners(r),
		disgobot.WithEventListenerFunc(func(e *events.Ready) {
			slog.Info("connected to Discord", slog.String("user", e.User.Username))
		}),
	)
	if err != nil {
		return fmt.Errorf("build bot: %w", err)
	}
	defer client.Close(context.Background())

	var guildIDs []snowflake.ID
	if gid := snowflake.GetEnv("DISCORD_GUILD_ID"); gid != 0 {
		guildIDs = append(guildIDs, gid)
	}
	if err := handler.SyncCommands(client, ahornbot.Commands(), guildIDs); err != nil {
		return fmt.Errorf("sync commands: %w", err)
	}

	slog.Info("starting gateway", slog.String("api", apiURL))
	if err := client.OpenGateway(ctx); err != nil {
		return fmt.Errorf("open gateway: %w", err)
	}
	<-ctx.Done()
	return nil
}
