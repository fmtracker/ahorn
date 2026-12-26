// Package bot holds ahorn's slash commands, buttons and their Components V2 views.
package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	fmtracker "github.com/fmtracker/libgo"

	"github.com/elisiei/ahorn/internal/cache"
	"github.com/elisiei/ahorn/internal/store"
)

type Bot struct {
	// API has no token: it is the bot's own client, with its app's API key. Calls for a user go
	// through API.WithToken, which shares its connections.
	API *fmtracker.Client
	// OAuth is the device flow of ahorn's app.
	OAuth *fmtracker.OAuth
	Store *store.Store
	Log   *slog.Logger

	// Set by main before Register; all optional.
	DevIDs        map[snowflake.ID]bool // who may use /dev: AHORN_DEV_IDS
	LogLevel      *slog.LevelVar        // the level /dev changes
	Shutdown      func()                // stops the process gracefully, from /dev
	APIURL        string                // femme's address, for diagnostics
	CommandGuilds []snowflake.ID        // where commands are registered; none is globally
	IndexerOn     bool                  // this process runs RunIndexer

	ops      *ops
	renders  chan struct{} // image renders running; see render
	site     site          // the FmTracker website names link to
	presence presenceState // see presence.go
	clientID string        // femme app, also its API key
	ctx      context.Context
	wg       sync.WaitGroup
	art      *cache.Cache[string, *cover]
	reads    *cache.Cache[string, any] // femme answers; see reads.go

	mu     sync.Mutex
	logins map[snowflake.ID]*pendingLogin

	indexMu  sync.Mutex
	indexing map[string]chan struct{} // closed when the user's index work ends
	kick     chan struct{}            // wakes the indexer, such as after a login

	seenMu     sync.Mutex
	seen       map[sighting]time.Time
	guildNames map[snowflake.ID]guildName
}

// New creates the bot for the app with clientID. Background work (pending logins) stops when ctx
// is done; Wait blocks until it has.
func New(ctx context.Context, api *fmtracker.Client, clientID string, st *store.Store, log *slog.Logger) *Bot {
	return &Bot{
		API:        api,
		OAuth:      api.OAuth(clientID),
		Store:      st,
		Log:        log,
		ctx:        ctx,
		ops:        newOps(),
		renders:    make(chan struct{}, max(2, runtime.GOMAXPROCS(0))),
		clientID:   clientID,
		site:       DefaultWebsite,
		art:        cache.New[string, *cover](artCacheSize),
		reads:      cache.New[string, any](readCacheSize),
		logins:     make(map[snowflake.ID]*pendingLogin),
		indexing:   make(map[string]chan struct{}),
		kick:       make(chan struct{}, 1),
		seen:       make(map[sighting]time.Time),
		guildNames: make(map[snowflake.ID]guildName),
	}
}

// wake asks the indexer to look for work now.
func (b *Bot) wake() {
	select {
	case b.kick <- struct{}{}:
	default:
	}
}

// Wait blocks until background work has finished after the bot's context is done.
func (b *Bot) Wait() { b.wg.Wait() }

var (
	everywhere = []discord.InteractionContextType{
		discord.InteractionContextTypeGuild,
		discord.InteractionContextTypeBotDM,
		discord.InteractionContextTypePrivateChannel,
	}
	// Server charts mean nothing in DMs.
	inServers   = []discord.InteractionContextType{discord.InteractionContextTypeGuild}
	installable = []discord.ApplicationIntegrationType{
		discord.ApplicationIntegrationTypeGuildInstall,
		discord.ApplicationIntegrationTypeUserInstall,
	}
)

func userOption(description string) []discord.ApplicationCommandOption {
	return []discord.ApplicationCommandOption{discord.ApplicationCommandOptionUser{Name: "user", Description: description}}
}

func ptr[T any](v T) *T { return &v }

// canvasOption is the switch of the social views between text and an image card.
var canvasOption = discord.ApplicationCommandOptionBool{Name: "canvas", Description: "Show it as an image card"}

func serverSubcommands() []discord.ApplicationCommandOption {
	var subs []discord.ApplicationCommandOption
	for _, k := range []kind{kindArtist, kindAlbum, kindTrack} {
		subs = append(subs, discord.ApplicationCommandOptionSubCommand{
			Name: k.plural(), Description: fmt.Sprintf("The %s this server's members play the most", k.plural()),
			Options: []discord.ApplicationCommandOption{canvasOption},
		})
	}
	return subs
}

func nameOption(k kind) discord.ApplicationCommandOption {
	return discord.ApplicationCommandOptionString{
		Name:         "name",
		Description:  fmt.Sprintf("The %s (defaults to what you're playing)", k),
		Autocomplete: true,
	}
}

// itemSubcommands are artist, album and track subcommands, each with a name to autocomplete.
func itemSubcommands(describe func(kind) string) []discord.ApplicationCommandOption {
	var subs []discord.ApplicationCommandOption
	for _, k := range []kind{kindArtist, kindAlbum, kindTrack} {
		subs = append(subs, discord.ApplicationCommandOptionSubCommand{
			Name: k.String(), Description: describe(k), Options: []discord.ApplicationCommandOption{nameOption(k), canvasOption},
		})
	}
	return subs
}

func overviewCommand(k kind) discord.SlashCommandCreate {
	return discord.SlashCommandCreate{
		Name:             k.String(),
		Description:      fmt.Sprintf("Overview of %s: stats, listeners and your plays", article(k)),
		Options:          []discord.ApplicationCommandOption{nameOption(k)},
		IntegrationTypes: installable,
		Contexts:         everywhere,
	}
}

// Commands are the slash commands; /dev only when dev is true, so it stays out of everyone's list
// when no developer is configured.
func Commands(dev bool) []discord.ApplicationCommandCreate {
	topSubs := []discord.ApplicationCommandOption{}
	for k := kindArtist; k <= kindYear; k++ {
		about := "Most played " + k.plural()
		switch k {
		case kindCountry:
			about = "Countries of the artists you play the most"
		case kindYear:
			about = "Release years you play the most"
		}
		topSubs = append(topSubs, discord.ApplicationCommandOptionSubCommand{
			Name: k.plural(), Description: about,
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionString{Name: "period", Description: "Time span (defaults to all time)", Choices: periodChoices()},
				discord.ApplicationCommandOptionUser{Name: "user", Description: "Whose top list (defaults to you)"},
			},
		})
	}
	cmds := []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{
			Name:        "whoknows",
			Description: "Who in this server listens to an artist, album or track the most",
			Options: itemSubcommands(func(k kind) string {
				return fmt.Sprintf("Who in this server listens to %s the most", article(k))
			}),
			IntegrationTypes: installable,
			Contexts:         everywhere,
		},
		discord.SlashCommandCreate{
			Name:        "globalwhoknows",
			Description: "Who on ahorn listens to an artist, album or track the most",
			Options: itemSubcommands(func(k kind) string {
				return fmt.Sprintf("Who on ahorn listens to %s the most", article(k))
			}),
			IntegrationTypes: installable,
			Contexts:         everywhere,
		},
		overviewCommand(kindArtist),
		overviewCommand(kindAlbum),
		overviewCommand(kindTrack),
		discord.SlashCommandCreate{
			Name:             "profile",
			Description:      "An FmTracker profile: totals, streaks, favourites and activity",
			Options:          userOption("Whose profile (defaults to you)"),
			IntegrationTypes: installable,
			Contexts:         everywhere,
		},
		discord.SlashCommandCreate{
			Name:             "top",
			Description:      "Most played artists, albums or tracks",
			Options:          topSubs,
			IntegrationTypes: installable,
			Contexts:         everywhere,
		},
		discord.SlashCommandCreate{
			Name:        "fm",
			Description: "Show what you or someone else is listening to",
			Options: append(userOption("Whose listening to show (defaults to you)"),
				discord.ApplicationCommandOptionBool{Name: "canvas", Description: "Show it as an image card"}),
			IntegrationTypes: installable,
			Contexts:         everywhere,
		},
		discord.SlashCommandCreate{
			Name:             "recent",
			Description:      "Browse recently played tracks",
			Options:          userOption("Whose plays to show (defaults to you)"),
			IntegrationTypes: installable,
			Contexts:         everywhere,
		},
		discord.SlashCommandCreate{
			Name:             "login",
			Description:      "Link your FmTracker account",
			IntegrationTypes: installable,
			Contexts:         everywhere,
		},
		discord.SlashCommandCreate{
			Name:             "logout",
			Description:      "Unlink your FmTracker account and revoke ahorn's access",
			IntegrationTypes: installable,
			Contexts:         everywhere,
		},
		discord.SlashCommandCreate{
			Name:             "update",
			Description:      "Re-read all your plays now, such as after correcting, importing or syncing history",
			IntegrationTypes: installable,
			Contexts:         everywhere,
		},
		discord.SlashCommandCreate{
			Name:        "chart",
			Description: "A grid of your most played album covers",
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionInt{Name: "size", Description: "How many covers a side (defaults to 3×3)", Choices: collageSizeChoices()},
				discord.ApplicationCommandOptionString{Name: "period", Description: "Time span (defaults to the last 7 days)", Choices: periodChoices()},
				discord.ApplicationCommandOptionUser{Name: "user", Description: "Whose chart (defaults to you)"},
			},
			IntegrationTypes: installable,
			Contexts:         everywhere,
		},
		discord.SlashCommandCreate{
			Name:        "taste",
			Description: "Compare your taste with someone else's",
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionUser{Name: "user", Description: "Who to compare with", Required: true},
				discord.ApplicationCommandOptionString{Name: "period", Description: "Time span of the top artists (defaults to all time)", Choices: periodChoices()},
				canvasOption,
			},
			IntegrationTypes: installable,
			Contexts:         everywhere,
		},
		discord.SlashCommandCreate{
			Name:             "server",
			Description:      "What this server's members play the most",
			Options:          serverSubcommands(),
			IntegrationTypes: installable,
			Contexts:         inServers,
		},
		discord.SlashCommandCreate{
			Name:             "crowns",
			Description:      "Artists someone plays more than anyone else in this server",
			Options:          append(userOption("Whose crowns (defaults to you)"), canvasOption),
			IntegrationTypes: installable,
			Contexts:         inServers,
		},
		discord.SlashCommandCreate{
			Name:             "plays",
			Description:      "How often you or someone else played an artist, album or track",
			Options:          playsSubcommands(),
			IntegrationTypes: installable,
			Contexts:         everywhere,
		},
		discord.SlashCommandCreate{
			Name:        "pace",
			Description: "When you'll reach your next play milestone at your current pace",
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionInt{Name: "goal", Description: "A play count to reach (defaults to the next milestone)", MinValue: ptr(1)},
				discord.ApplicationCommandOptionUser{Name: "user", Description: "Whose pace (defaults to you)"},
			},
			IntegrationTypes: installable,
			Contexts:         everywhere,
		},
		discord.SlashCommandCreate{
			Name:        "year",
			Description: "A year in review: totals, favourites, genres and the busiest month",
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionInt{Name: "year", Description: "Which year (defaults to this one)", MinValue: ptr(firstYear)},
				discord.ApplicationCommandOptionUser{Name: "user", Description: "Whose year (defaults to you)"},
			},
			IntegrationTypes: installable,
			Contexts:         everywhere,
		},
		discord.SlashCommandCreate{
			Name:        "recommend",
			Description: "Artists or tracks you haven't played yet, from your taste",
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionString{Name: "kind", Description: "Artists or tracks (defaults to artists)", Choices: []discord.ApplicationCommandOptionChoiceString{
					{Name: "Artists", Value: string(fmtracker.RecommendArtists)}, {Name: "Tracks", Value: string(fmtracker.RecommendTracks)},
				}},
			},
			IntegrationTypes: installable,
			Contexts:         everywhere,
		},
		discord.SlashCommandCreate{
			Name:             "neighbours",
			Description:      "FmTracker users whose taste is closest to yours",
			Options:          []discord.ApplicationCommandOption{canvasOption},
			IntegrationTypes: installable,
			Contexts:         everywhere,
		},
		serverProfileCommand(),
		discord.SlashCommandCreate{
			Name:             "bot-stats",
			Description:      "How ahorn and the services behind it are doing",
			IntegrationTypes: installable,
			Contexts:         everywhere,
		},
	}
	if dev {
		cmds = append(cmds, discord.SlashCommandCreate{
			Name:        "dev",
			Description: "ahorn's control panel, for its developers",
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionUser{Name: "user", Description: "Open this user's page"},
			},
			IntegrationTypes: installable,
			Contexts:         everywhere,
		}, botProfileCommand())
	}
	return cmds
}

func (b *Bot) Register(r *handler.Mux) {
	r.Error(b.onError)
	// The deadline first, so it covers the others; maintenance before the sighting's database
	// write, so it still answers while the database is slow or down.
	r.Use(b.deadline, b.observe, b.seeMembers)
	r.SlashCommand("/fm", b.onFM)
	r.SlashCommand("/recent", b.onRecent)
	r.SlashCommand("/login", b.onLogin)
	r.SlashCommand("/logout", b.onLogout)
	// Routes match by prefix, so these take every subcommand.
	r.SlashCommand("/whoknows", b.onWhoKnows(false))
	r.SlashCommand("/globalwhoknows", b.onWhoKnows(true))
	r.SlashCommand("/artist", b.onOverview(kindArtist))
	r.SlashCommand("/album", b.onOverview(kindAlbum))
	r.SlashCommand("/track", b.onOverview(kindTrack))
	r.SlashCommand("/profile", b.onProfile)
	r.SlashCommand("/top", b.onTop)
	r.SlashCommand("/update", b.onUpdate)
	r.SlashCommand("/chart", b.onChart)
	r.SelectMenuComponent("/chartp/{owner}/{target}/{size}", b.onChartPeriod)
	r.SlashCommand("/taste", b.onTaste)
	r.SelectMenuComponent("/nbtaste", b.onNeighbourTaste)
	r.SlashCommand("/server", b.onServer)
	r.ButtonComponent("/srv/{owner}/{kind}/{page}", b.onServerPage(false))
	r.ButtonComponent("/srvc/{owner}/{kind}/{page}", b.onServerPage(true))
	r.SelectMenuComponent("/srvwk/{kind}", b.onServerWhoKnows)
	r.SlashCommand("/crowns", b.onCrowns)
	r.ButtonComponent("/crowns/{owner}/{target}/{page}", b.onCrownsPage(false))
	r.ButtonComponent("/crownsc/{owner}/{target}/{page}", b.onCrownsPage(true))
	r.SlashCommand("/plays", b.onPlays)
	r.SlashCommand("/pace", b.onPace)
	r.SlashCommand("/year", b.onYear)
	r.SlashCommand("/recommend", b.onRecommend)
	r.SelectMenuComponent("/recov/{kind}", b.onRecommendPick)
	r.SlashCommand("/neighbours", b.onNeighbours)
	for _, path := range []string{"/whoknows", "/globalwhoknows", "/artist", "/album", "/track", "/plays"} {
		r.Autocomplete(path, b.onAutocomplete)
	}
	r.ButtonComponent("/recent/{owner}/{target}/{page}/{cursor}", b.onRecentPage)
	r.ButtonComponent("/fmrecent/{target}", b.onFMRecent)
	r.ButtonComponent("/wk/{scope}/{kind}/{id}", b.onWhoKnowsButton)
	r.ButtonComponent("/ov/{kind}/{id}", b.onOverviewButton)
	r.ButtonComponent("/top/{owner}/{target}/{kind}/{period}/{page}", b.onTopButton)
	r.SelectMenuComponent("/topp/{owner}/{target}/{kind}", b.onTopPeriod)
	r.SlashCommand("/server-profile", b.onServerProfile)
	r.SlashCommand("/bot-stats", b.onBotStats)
	r.ButtonComponent("/botstats", b.onBotStatsRefresh)
	b.registerDev(r)
}

// interactionDeadline bounds an interaction's work: its token lasts 15 minutes, after which nothing
// it does can be shown. disgo gives every interaction a context that is never cancelled.
const interactionDeadline = 14 * time.Minute

func (b *Bot) deadline(next handler.Handler) handler.Handler {
	return func(e *handler.InteractionEvent) error {
		parent := e.Ctx
		ctx, cancel := context.WithTimeout(parent, interactionDeadline)
		defer cancel()
		e.Ctx = ctx
		err := next(e)
		e.Ctx = parent // the error handler still answers after this returns
		return err
	}
}

// onError logs a failed interaction and tells the user, so a deferred "thinking…" never hangs.
// Unanswered, the answer is private; answered, a command's response is replaced, and a button or
// form gets a private note rather than losing the message it is on.
func (b *Bot) onError(e *handler.InteractionEvent, err error) {
	b.ops.failures.Add(1)
	b.Log.Error("interaction failed", "type", e.Type(), "user", e.User().ID, "err", err)
	if e.Type() == discord.InteractionTypeAutocomplete {
		return
	}
	v := errorCard("Something went wrong", "Try again in a moment.")
	if e.CreateMessage(v.create(true)) == nil {
		return
	}
	switch e.Type() {
	case discord.InteractionTypeComponent, discord.InteractionTypeModalSubmit:
		_, _ = e.CreateFollowupMessage(v.create(true))
	default:
		_, _ = e.UpdateInteractionResponse(v.update())
	}
}

// interaction is what command and component events have in common.
type interaction interface {
	User() discord.User
	CreateMessage(discord.MessageCreate, ...rest.RequestOpt) error
	DeferCreateMessage(bool, ...rest.RequestOpt) error
	UpdateInteractionResponse(discord.MessageUpdate, ...rest.RequestOpt) (*discord.Message, error)
	DeleteInteractionResponse(...rest.RequestOpt) error
	CreateFollowupMessage(discord.MessageCreate, ...rest.RequestOpt) (*discord.Message, error)
}

// failPublic replaces a deferred public response with a private error, so mistakes do not
// clutter the channel.
func failPublic(e interaction, v view) error {
	if err := e.DeleteInteractionResponse(); err != nil {
		_, err = e.UpdateInteractionResponse(v.update())
		return err
	}
	_, err := e.CreateFollowupMessage(v.create(true))
	return err
}

func edit(e interaction, v view) error {
	_, err := e.UpdateInteractionResponse(v.update())
	return err
}

var errNoLink = errors.New("not linked")

func (b *Bot) link(ctx context.Context, userID snowflake.ID) (store.Link, error) {
	link, err := b.Store.GetLink(ctx, userID.String())
	if errors.Is(err, store.ErrNotFound) {
		return link, errNoLink
	}
	return link, err
}

// reader is the client a read is made with, and the Discord user whose token it carries.
type reader struct {
	api   *fmtracker.Client
	owner snowflake.ID
	token string
}

// readerFor picks the token for viewing target's data: target's own token when viewing
// yourself, so private profiles work; otherwise the viewer's, which femme does not rate limit
// and which cannot see someone else's private profile. Without one, reads count against the
// app's API key limit.
func (b *Bot) readerFor(ctx context.Context, viewer snowflake.ID, target store.Link) reader {
	token := ""
	if target.DiscordUserID == viewer.String() {
		token = target.AccessToken
	} else if own, err := b.link(ctx, viewer); err == nil {
		token = own.AccessToken
	}
	if token == "" {
		return reader{api: b.API}
	}
	return reader{api: b.API.WithToken(token), owner: viewer, token: token}
}

// revoked reports whether femme no longer knows rd's token, and drops the link if so. femme reads
// an unknown token as none, so a revoked one never fails a read: it only shows as the owner's
// private profile going missing, which is when this is asked.
func (b *Bot) revoked(ctx context.Context, rd reader) bool {
	if rd.token == "" {
		return false
	}
	if _, err := rd.api.Me(ctx); !errors.Is(err, fmtracker.ErrUnauthorized) {
		return false
	}
	if _, err := b.Store.DeleteLinkWithToken(ctx, store.DeleteLinkWithTokenParams{
		DiscordUserID: rd.owner.String(), AccessToken: rd.token,
	}); err != nil {
		b.Log.Error("drop revoked link", "user", rd.owner, "err", err)
	}
	return true
}

var revokedCard = notice(colorWarn, "FmTracker access was revoked", "Run `/login` to link your account again.", "")

// apiFailure turns a femme error into a card.
func (b *Bot) apiFailure(ctx context.Context, rd reader, target string, err error) view {
	var apiErr *fmtracker.Error
	switch {
	case errors.Is(err, fmtracker.ErrNotFound):
		if b.revoked(ctx, rd) {
			return revokedCard
		}
		return errorCard("Profile not visible", fmt.Sprintf("**%s** is private or no longer exists on FmTracker.", md(target, 64)))
	case errors.Is(err, fmtracker.ErrUnauthorized) && b.revoked(ctx, rd):
		return revokedCard
	case errors.Is(err, fmtracker.ErrRateLimited):
		wait := 5 * time.Second
		if errors.As(err, &apiErr) {
			wait = max(apiErr.RetryAfter, wait)
		}
		return notice(colorWarn, "FmTracker is busy", fmt.Sprintf("Try again %s.", timestamp(time.Now().Add(wait).Unix(), "R")), "")
	default:
		b.Log.Warn("femme request failed", "err", err)
		return errorCard("FmTracker is unreachable", "Try again in a moment.")
	}
}

func notLinked(self bool, name string) view {
	if self {
		return notice(colorBrand, "Link FmTracker first", "Run `/login` to connect your FmTracker account.", "")
	}
	return notice(colorMuted, "Not linked", fmt.Sprintf("**%s** has not linked FmTracker yet.", md(name, 64)), "")
}

// targetLink resolves the optional user option. ok is false when a private error was sent.
func (b *Bot) targetLink(ctx context.Context, e interaction, target discord.User) (store.Link, bool, error) {
	self := target.ID == e.User().ID
	if target.Bot {
		return store.Link{}, false, e.CreateMessage(notice(colorMuted, "Bots don't scrobble", "Pick a person instead.", "").create(true))
	}
	link, err := b.link(ctx, target.ID)
	if errors.Is(err, errNoLink) {
		return link, false, e.CreateMessage(notLinked(self, target.EffectiveName()).create(true))
	}
	if err != nil {
		b.Log.Error("read link", "user", target.ID, "err", err)
		return link, false, e.CreateMessage(errorCard("Something went wrong", "Try again in a moment.").create(true))
	}
	return link, true, nil
}
