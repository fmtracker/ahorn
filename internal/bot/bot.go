package bot

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"

	"github.com/elisiei/ahorn/internal/femme"
	"github.com/elisiei/ahorn/internal/store"
)

// NOTE: username/password auth is temporal

const (
	loginModalID   = "/fm_login"
	usernameInput  = "fm_username"
	passwordInput  = "fm_password"
	accentColor    = 0x5865f2
	maxRecentText  = 3900
	maxRecentPages = 20
)

var markdownEscaper = strings.NewReplacer(
	`*`, `\*`, `_`, `\_`, "`", "\\`", `~`, `\~`, `|`, `\|`, `>`, `\>`,
)

var (
	errNotLinked  = errors.New("Not linked. Use `/login` first.")
	errExpired    = errors.New("FmTracker session expired. Use `/login` again.")
	errBadSession = errors.New("Could not reach the FmTracker API.")
)

type Bot struct {
	API   *femme.Client
	Store *store.Queries
}

func Commands() []discord.ApplicationCommandCreate {
	return []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{
			Name:        "fm",
			Description: "Show what you are currently listening to",
		},
		discord.SlashCommandCreate{
			Name:        "recent",
			Description: "Show your recently played tracks",
		},
		discord.SlashCommandCreate{
			Name:        "login",
			Description: "Link your FmTracker account to Discord",
		},
		discord.SlashCommandCreate{
			Name:        "logout",
			Description: "Unlink your FmTracker account from Discord",
		},
	}
}

func (b *Bot) Register(r *handler.Mux) {
	r.SlashCommand("/fm", b.onFM)
	r.SlashCommand("/recent", b.onRecent)
	r.SlashCommand("/login", b.onLogin)
	r.SlashCommand("/logout", b.onLogout)
	r.Modal(loginModalID, b.onLoginSubmit)
}

func (b *Bot) onLogin(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	// shortcut: password modal until femme adds OAuth, then replace with the OAuth flow
	return e.Respond(discord.InteractionResponseTypeModal, discord.NewModalCreate(
		loginModalID, "FmTracker Login",
		discord.NewLabel("Username", discord.NewShortTextInput(usernameInput).
			WithPlaceholder("FmTracker username").WithMaxLength(32).WithRequired(true)),
		discord.NewLabel("Password", discord.NewShortTextInput(passwordInput).
			WithRequired(true)),
	))
}

func (b *Bot) onLoginSubmit(e *handler.ModalEvent) error {
	if err := e.Respond(discord.InteractionResponseTypeDeferredCreateMessage,
		discord.MessageCreate{Flags: discord.MessageFlagEphemeral}); err != nil {
		return err
	}
	username := strings.TrimSpace(e.Data.Text(usernameInput))
	password := e.Data.Text(passwordInput)
	if username == "" || password == "" {
		return b.respondError(e, "Username and password are required.")
	}

	session, err := b.API.Login(e.Ctx, username, password)
	if err != nil {
		var apiErr *femme.APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusUnauthorized {
			return b.respondError(e, "Wrong username or password.")
		}
		return b.respondError(e, "Could not log in to FmTracker. Try again later.")
	}
	err = b.Store.UpsertLink(e.Ctx, store.UpsertLinkParams{
		DiscordUserID: e.User().ID.String(),
		FmUsername:    session.User.Username,
		SessionToken:  session.Token,
		CreatedAt:     time.Now().Unix(),
	})
	if err != nil {
		return b.respondError(e, "Logged in, but failed to save the link locally.")
	}
	return b.respondError(e, fmt.Sprintf("Linked to FmTracker account **%s**.", markdownEscaper.Replace(session.User.Username)))
}

func (b *Bot) onLogout(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if err := e.Respond(discord.InteractionResponseTypeDeferredCreateMessage,
		discord.MessageCreate{Flags: discord.MessageFlagEphemeral}); err != nil {
		return err
	}
	userID := e.User().ID.String()
	link, err := b.Store.GetLink(e.Ctx, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return b.respondError(e, "Your Discord account is not linked to FmTracker.")
	}
	if err != nil {
		return b.respondError(e, "Failed to read the link from the database.")
	}
	// Revoke the FmTracker session, but unlink locally even if the API is unreachable.
	_ = b.API.Logout(e.Ctx, link.SessionToken)
	if err := b.Store.DeleteLink(e.Ctx, userID); err != nil {
		return b.respondError(e, "Failed to remove the link from the database.")
	}
	return b.respondError(e, "Unlinked from FmTracker.")
}

func (b *Bot) linkedLink(ctx context.Context, userID string) (store.Link, error) {
	link, err := b.Store.GetLink(ctx, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return link, errNotLinked
	}
	if err != nil {
		return link, errors.New("Failed to read the link from the database.")
	}
	return link, nil
}

func (b *Bot) apiError(ctx context.Context, userID string, err error) error {
	var apiErr *femme.APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusUnauthorized {
		_ = b.Store.DeleteLink(ctx, userID)
		return errExpired
	}
	return errBadSession
}

func (b *Bot) onFM(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if err := e.Respond(discord.InteractionResponseTypeDeferredCreateMessage, nil); err != nil {
		return err
	}
	userID := e.User().ID.String()
	link, err := b.linkedLink(e.Ctx, userID)
	if err != nil {
		return b.respondError(e, err.Error())
	}
	profile, err := b.API.Profile(e.Ctx, link.SessionToken, link.FmUsername)
	if err != nil {
		return b.respondError(e, b.apiError(e.Ctx, userID, err).Error())
	}
	if profile.NowPlaying == nil {
		_, err := e.UpdateInteractionResponse(discord.NewMessageUpdateV2(renderNotice("Not listening to anything right now.")))
		return err
	}

	view := b.nowPlayingView(e.Ctx, profile)
	msg := renderNowPlaying(view)
	update := discord.NewMessageUpdateV2(msg.Components...)
	update.Files = msg.Files
	_, err = e.UpdateInteractionResponse(update)
	return err
}

func (b *Bot) onRecent(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if err := e.Respond(discord.InteractionResponseTypeDeferredCreateMessage, nil); err != nil {
		return err
	}
	userID := e.User().ID.String()
	link, err := b.linkedLink(e.Ctx, userID)
	if err != nil {
		return b.respondError(e, err.Error())
	}

	scrobbles, err := b.recentTracks(e.Ctx, link)
	if err != nil {
		return b.respondError(e, b.apiError(e.Ctx, userID, err).Error())
	}
	update := renderRecent(scrobbles)
	_, err = e.UpdateInteractionResponse(update)
	return err
}

func (b *Bot) recentTracks(ctx context.Context, link store.Link) ([]femme.Scrobble, error) {
	var all []femme.Scrobble
	size := 0
	for before, page := "", 0; page < maxRecentPages; page++ {
		result, err := b.API.History(ctx, link.SessionToken, link.FmUsername, before)
		if err != nil {
			return nil, err
		}
		for _, s := range result.Scrobbles {
			lineSize := len(recentLine(s)) + 1
			if size+lineSize > maxRecentText {
				return all, nil
			}
			size += lineSize
			all = append(all, s)
		}
		if result.Next == nil || *result.Next == "" {
			return all, nil
		}
		before = *result.Next
	}
	return all, nil
}

type nowPlayingView struct {
	Username   string
	NowPlaying femme.NowPlaying
	CoverExt   string
	CoverData  []byte
}

func (b *Bot) nowPlayingView(ctx context.Context, profile femme.Profile) nowPlayingView {
	np := *profile.NowPlaying
	view := nowPlayingView{Username: profile.Username, NowPlaying: np}
	kind, id := "artists", np.Artist.ID
	if np.Album != nil {
		kind, id = "albums", np.Album.ID
	}
	// Cover art is best-effort; the API serves an SVG placeholder when no cover exists.
	ext, data, err := b.API.Art(ctx, kind, id)
	if err == nil {
		view.CoverExt, view.CoverData = ext, data
	}
	return view
}

func renderNotice(text string) discord.LayoutComponent {
	return discord.NewContainer(discord.NewTextDisplay(text)).WithAccentColor(accentColor)
}

func renderNowPlaying(v nowPlayingView) discord.MessageCreate {
	np := v.NowPlaying
	trackLine := fmt.Sprintf("**%s**\n%s", markdownEscaper.Replace(np.Track.Title), markdownEscaper.Replace(np.Artist.Name))
	if np.Album != nil {
		trackLine += "\n" + markdownEscaper.Replace(np.Album.Title)
	}
	heading := discord.NewTextDisplay(fmt.Sprintf("### Now playing · %s", markdownEscaper.Replace(v.Username)))
	body := discord.NewTextDisplay(trackLine)

	var children []discord.ContainerSubComponent
	if len(v.CoverData) > 0 {
		name := "cover" + v.CoverExt
		children = append(children, discord.NewSection(heading, body).WithAccessory(
			discord.NewThumbnail("attachment://"+name).
				WithDescription("Album cover").WithSize(discord.ThumbnailSizeMedium)))
	} else {
		children = append(children, heading, body)
	}

	msg := discord.NewMessageCreateV2(discord.NewContainer(children...).WithAccentColor(accentColor))
	if len(v.CoverData) > 0 {
		msg.Files = []*discord.File{discord.NewFile("cover"+v.CoverExt, "", bytes.NewReader(v.CoverData))}
	}
	return msg
}

func recentLine(s femme.Scrobble) string {
	line := fmt.Sprintf("<t:%d:t> %s — %s", s.ListenedAt,
		markdownEscaper.Replace(s.Artist.Name), markdownEscaper.Replace(s.Track.Title))
	if s.Album != nil {
		line += " · " + markdownEscaper.Replace(s.Album.Title)
	}
	return line
}

func renderRecent(scrobbles []femme.Scrobble) discord.MessageUpdate {
	if len(scrobbles) == 0 {
		return discord.NewMessageUpdateV2(renderNotice("No recent tracks yet."))
	}
	var lines []string
	size := 0
	for _, s := range scrobbles {
		line := recentLine(s)
		if size+len(line)+1 > maxRecentText {
			break
		}
		size += len(line) + 1
		lines = append(lines, line)
	}
	return discord.NewMessageUpdateV2(discord.NewContainer(
		discord.NewTextDisplay("### Recent tracks"),
		discord.NewTextDisplay(strings.Join(lines, "\n")),
	).WithAccentColor(accentColor))
}

type responseEditor interface {
	UpdateInteractionResponse(discord.MessageUpdate, ...rest.RequestOpt) (*discord.Message, error)
}

func (b *Bot) respondError(e responseEditor, text string) error {
	_, err := e.UpdateInteractionResponse(discord.NewMessageUpdate().WithContent(text))
	return err
}
