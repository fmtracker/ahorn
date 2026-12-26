package bot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	fmtracker "github.com/fmtracker/libgo"

	"github.com/elisiei/ahorn/internal/store"
)

// loginScope lets /fm and /recent show a user's own private profile. ahorn never scrobbles.
const loginScope = fmtracker.ScopeReadPrivate

type pendingLogin struct {
	cancel           func()
	started, expires time.Time
}

var errLoginReplaced = errors.New("login replaced")

// editFunc edits the /login message after the command handler has returned.
type editFunc func(context.Context, discord.MessageUpdate) error

func (b *Bot) onLogin(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	device, err := b.OAuth.StartDevice(e.Ctx, loginScope)
	if err != nil {
		// server_error "no website is configured" lands here when femme's FEMME_WEB_URL is unset.
		b.Log.Error("start device sign-in", "err", err)
		if errors.Is(err, fmtracker.ErrRateLimited) {
			return edit(e, notice(colorWarn, "Too many sign-ins", "FmTracker is limiting new sign-ins. Try again later.", ""))
		}
		return edit(e, errorCard("Sign-in unavailable", "FmTracker could not start a sign-in. Try again in a moment."))
	}

	var current string
	if link, err := b.link(e.Ctx, e.User().ID); err == nil {
		current = link.FmUsername
	}
	expires := time.Now().Add(time.Duration(device.ExpiresIn) * time.Second)
	if err := edit(e, renderLoginPrompt(device, expires, current)); err != nil {
		return err
	}

	rst, appID, token := e.Client().Rest, e.ApplicationID(), e.Token()
	b.startLogin(e.User().ID, device, func(ctx context.Context, u discord.MessageUpdate) error {
		_, err := rst.UpdateInteractionResponse(appID, token, u, rest.WithCtx(ctx))
		return err
	})
	return nil
}

// startLogin polls the device flow in the background and edits the /login message with the
// outcome. A newer /login from the same user replaces it.
func (b *Bot) startLogin(userID snowflake.ID, device *fmtracker.DeviceAuth, edit editFunc) {
	base, cancelBase := context.WithCancelCause(b.ctx)
	ctx, cancel := context.WithTimeout(base, time.Duration(device.ExpiresIn)*time.Second)
	now := time.Now()
	pending := &pendingLogin{cancel: func() { cancelBase(errLoginReplaced) }, started: now, expires: now.Add(time.Duration(device.ExpiresIn) * time.Second)}
	b.mu.Lock()
	if prev := b.logins[userID]; prev != nil {
		prev.cancel()
	}
	b.logins[userID] = pending
	b.mu.Unlock()

	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		defer cancelBase(nil)
		defer cancel()
		defer func() {
			b.mu.Lock()
			if b.logins[userID] == pending {
				delete(b.logins, userID)
			}
			b.mu.Unlock()
		}()

		v := b.pollLogin(ctx, userID, device)
		// The poll context may be done; the edit gets its own short deadline.
		editCtx, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		if err := edit(editCtx, v.update()); err != nil {
			b.Log.Warn("edit login message", "user", userID, "err", err)
		}
	}()
}

func (b *Bot) cancelLogin(userID snowflake.ID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if p := b.logins[userID]; p != nil {
		p.cancel()
		delete(b.logins, userID)
	}
}

func (b *Bot) pollLogin(ctx context.Context, userID snowflake.ID, device *fmtracker.DeviceAuth) view {
	for {
		token, err := b.OAuth.WaitDevice(ctx, device)
		switch {
		case err == nil:
			return b.finishLogin(ctx, userID, token)
		case ctx.Err() != nil:
			switch cause := context.Cause(ctx); {
			case errors.Is(cause, errLoginReplaced):
				return notice(colorMuted, "Sign-in replaced", "A newer `/login` or `/logout` took over.", "")
			case errors.Is(cause, context.DeadlineExceeded):
				return notice(colorMuted, "Code expired", "Run `/login` to get a new one.", "")
			default:
				return notice(colorMuted, "Sign-in interrupted", "ahorn restarted. Run `/login` again.", "")
			}
		case errors.Is(err, fmtracker.ErrAccessDenied):
			return notice(colorError, "Sign-in declined", "Nothing was linked. Run `/login` if that was a mistake.", "")
		case errors.Is(err, fmtracker.ErrExpiredToken):
			return notice(colorMuted, "Code expired", "Run `/login` to get a new one.", "")
		case isRefusal(err):
			b.Log.Warn("device sign-in failed", "user", userID, "err", err)
			return errorCard("Sign-in failed", "FmTracker rejected the sign-in. Run `/login` to try again.")
		default:
			// Lost connection, femme down or busy: WaitDevice can go on waiting until the code expires.
			b.Log.Debug("poll device", "user", userID, "err", err)
		}
	}
}

// isRefusal is a femme answer that waiting longer will not change, such as an unknown device code.
func isRefusal(err error) bool {
	var apiErr *fmtracker.Error
	return errors.As(err, &apiErr) && apiErr.StatusCode < 500 && !errors.Is(err, fmtracker.ErrRateLimited)
}

func (b *Bot) finishLogin(ctx context.Context, userID snowflake.ID, token *fmtracker.AppToken) view {
	revoke := func(t string) {
		if err := b.OAuth.Revoke(context.WithoutCancel(ctx), t); err != nil {
			b.Log.Warn("revoke token", "user", userID, "err", err)
		}
	}
	me, err := b.API.WithToken(token.AccessToken).Me(ctx)
	if err != nil {
		b.Log.Error("read account after sign-in", "user", userID, "err", err)
		revoke(token.AccessToken)
		return errorCard("Sign-in failed", "FmTracker approved the sign-in but the account could not be read. Run `/login` again.")
	}

	previous, prevErr := b.link(ctx, userID)
	// The old index goes with the old link: the account may be another one now.
	if err := b.Store.Tx(ctx, func(q *store.Queries) error {
		if err := q.UpsertLink(ctx, store.UpsertLinkParams{
			DiscordUserID: userID.String(),
			FmUsername:    me.Username,
			AccessToken:   token.AccessToken,
			Scope:         token.Scopes.String(),
			CreatedAt:     time.Now().Unix(),
		}); err != nil {
			return err
		}
		return q.DeletePlays(ctx, userID.String())
	}); err != nil {
		b.Log.Error("save link", "user", userID, "err", err)
		revoke(token.AccessToken)
		return errorCard("Sign-in failed", "The account could not be saved. Try again in a moment.")
	}
	// One live token per Discord user.
	if prevErr == nil && previous.AccessToken != token.AccessToken {
		revoke(previous.AccessToken)
	}
	b.Log.Info("linked account", "user", userID, "fm_user", me.Username)
	b.wake() // index the new account now

	return card(colorOK, discord.NewTextDisplay(fmt.Sprintf(
		"### Linked to %s\nTry `/fm` to show what you're playing, or `/recent` for your history.\n-# ahorn can read your plays, including a private profile. It cannot scrobble or change your account. `/logout` revokes access.",
		b.site.user(me.Username, 64))))
}

func renderLoginPrompt(d *fmtracker.DeviceAuth, expires time.Time, current string) view {
	steps := "1. Open FmTracker with the button below and sign in.\n2. Check the code matches, then approve **ahorn**."
	parts := []discord.ContainerSubComponent{
		discord.NewTextDisplay("### Link your FmTracker account\n" + steps),
		discord.NewTextDisplay("## `" + strings.ReplaceAll(d.UserCode, "`", "") + "`"),
		discord.NewSmallSeparator(),
	}
	foot := fmt.Sprintf("-# Expires %s. No password is shared with Discord or ahorn.", timestamp(expires.Unix(), "R"))
	if current != "" {
		foot += fmt.Sprintf("\n-# Currently linked to **%s**; approving replaces it.", md(current, 64))
	}
	parts = append(parts, discord.NewTextDisplay(foot))

	uri := d.VerificationURIComplete
	if uri == "" {
		uri = d.VerificationURI
	}
	if uri != "" {
		parts = append(parts, discord.NewActionRow(
			discord.NewLinkButton("Open FmTracker", uri).WithEmoji(discord.ComponentEmoji{Name: "🔗"}),
		))
	}
	return card(colorBrand, parts...)
}

func (b *Bot) onLogout(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	userID := e.User().ID
	b.cancelLogin(userID)
	link, err := b.link(e.Ctx, userID)
	if errors.Is(err, errNoLink) {
		return e.CreateMessage(notice(colorMuted, "Not linked", "There is no FmTracker account to unlink.", "").create(true))
	}
	if err != nil {
		return err
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	if err := b.Store.DeleteLink(e.Ctx, userID.String()); err != nil {
		return edit(e, errorCard("Could not unlink", "Try again in a moment."))
	}
	foot := "Access was revoked on FmTracker."
	if err := b.OAuth.Revoke(e.Ctx, link.AccessToken); err != nil {
		b.Log.Warn("revoke on logout", "user", userID, "err", err)
		foot = "FmTracker could not be reached to revoke access; remove ahorn from your authorized apps there."
	}
	return edit(e, notice(colorOK, "Unlinked", fmt.Sprintf("ahorn no longer reads **%s**.", md(link.FmUsername, 64)), foot))
}
