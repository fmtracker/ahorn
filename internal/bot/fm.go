package bot

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"
	fmtracker "github.com/fmtracker/libgo"

	fmcard "github.com/elisiei/ahorn/internal/card"
)

func (b *Bot) onFM(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	target := e.User()
	if u, ok := d.OptUser("user"); ok {
		target = u
	}
	link, ok, err := b.targetLink(e.Ctx, e, target)
	if !ok {
		return err
	}
	if err := e.DeferCreateMessage(false); err != nil {
		return err
	}
	rd := b.readerFor(e.Ctx, e.User().ID, link)
	profile, err := rd.api.Profile(e.Ctx, link.FmUsername)
	if err != nil {
		return failPublic(e, b.apiFailure(e.Ctx, rd, link.FmUsername, err))
	}

	np := playing{Site: b.site, Username: profile.Username, Target: target.ID, InGuild: e.GuildID() != nil}
	if p := profile.NowPlaying; p != nil {
		np.Live, np.Track, np.Artist, np.Album, np.At, np.Client = true, p.Track.Title, p.Artist.Name, p.Album, p.StartedAt.Unix(), p.Client
		np.TrackID, np.ArtistID = p.Track.ID, p.Artist.ID
		np.Cover = b.cover(e.Ctx, p.Artist, p.Album)
	} else {
		// Nothing live: show the last play instead of an empty card.
		history, err := rd.api.History(e.Ctx, link.FmUsername, fmtracker.HistoryOptions{Limit: 1})
		if err != nil {
			return failPublic(e, b.apiFailure(e.Ctx, rd, link.FmUsername, err))
		}
		if len(history.Scrobbles) > 0 {
			s := history.Scrobbles[0]
			np.Track, np.Artist, np.Album, np.At = s.Track.Title, s.Artist.Name, s.Album, s.ListenedAt.Unix()
			np.TrackID, np.ArtistID = s.Track.ID, s.Artist.ID
			np.Cover = b.cover(e.Ctx, s.Artist, s.Album)
		}
	}
	if np.TrackID != 0 {
		np.TrackPlays = b.userPlays(e.Ctx, link.DiscordUserID, item{Kind: kindTrack, ID: np.TrackID})
	}
	if d.Bool("canvas") && np.Track != "" && np.Cover != nil {
		// Without a cover there is nothing to blur, so the usual card is shown instead.
		in := fmcard.FM{Cover: np.Cover.Data, Name: np.Track, Artist: np.Artist, User: np.Username, Lang: b.artistLang(e.Ctx, np.ArtistID)}
		if np.Album != nil {
			in.Album = np.Album.Title
		}
		if png, err := b.render(func() ([]byte, error) { return fmcard.Render(in) }); err == nil {
			np.Canvas = png
		} else {
			b.Log.Warn("fm card render failed", "err", err)
		}
	}
	return edit(e, renderPlaying(np))
}

// playing is what /fm shows: the live track, or the last play when Live is false.
type playing struct {
	Site       site
	Username   string
	Target     snowflake.ID
	InGuild    bool
	Live       bool
	Track      string
	TrackID    int64
	Artist     string
	ArtistID   int64
	Album      *fmtracker.Titled
	At         int64
	Client     string
	TrackPlays int64 // from the index, so up to a few minutes behind
	Cover      *cover
	Canvas     []byte // the image card of canvas:true, shown instead of the cover and text
}

const canvasFile = "fm.png"

func renderPlaying(p playing) view {
	user := p.Site.user(p.Username, 64)
	buttons := []discord.InteractiveComponent{
		discord.NewSecondaryButton("Recent plays", fmt.Sprintf("/fmrecent/%s", p.Target)).
			WithEmoji(discord.ComponentEmoji{Name: "🕘"}),
	}
	if p.ArtistID != 0 {
		scope := "g"
		if p.InGuild {
			scope = "s"
		}
		buttons = append(buttons, discord.NewSecondaryButton("Who knows", fmt.Sprintf("/wk/%s/artist/%d", scope, p.ArtistID)).
			WithEmoji(discord.ComponentEmoji{Name: "👥"}))
	}
	recent := actionRow(buttons...)
	if p.Track == "" {
		return card(colorMuted,
			discord.NewTextDisplay(fmt.Sprintf("-# %s\n### Nothing played yet\nPlays show up here once a player scrobbles to FmTracker.", user)))
	}

	accent := colorMuted
	label := "-# " + user + " · last played"
	if p.Live {
		accent = colorBrand
		label = "-# " + user + " · now playing"
	}
	if p.Cover != nil && p.Live {
		accent = p.Cover.Color
	}

	byline := "by **" + p.Site.item(kindArtist, p.ArtistID, p.Artist, 100) + "**"
	if p.Album != nil {
		byline += "\non *" + p.Site.item(kindAlbum, p.Album.ID, p.Album.Title, 100) + "*"
	}
	parts := section(p.Cover, label, "## "+p.Site.item(kindTrack, p.TrackID, p.Track, 120), byline)

	meta := []string{}
	if p.Live {
		meta = append(meta, "started "+timestamp(p.At, "R"))
	} else {
		meta = append(meta, timestamp(p.At, "R"))
	}
	if p.Client != "" {
		meta = append(meta, "via "+md(p.Client, 40))
	}
	if p.TrackPlays > 0 {
		meta = append(meta, plural(p.TrackPlays, "play"))
	}
	if p.Canvas != nil {
		// The image already names the track, artist, album and user.
		state := "last played"
		if p.Live {
			state = "now playing"
		}
		v := card(accent,
			discord.NewMediaGallery(discord.MediaGalleryItem{
				Media:       discord.UnfurledMediaItem{URL: "attachment://" + canvasFile},
				Description: clip(p.Track+" by "+p.Artist, maxAltText),
			}),
			discord.NewTextDisplay("-# "+state+" · "+strings.Join(meta, " · ")),
			recent,
		)
		v.Files = []*discord.File{discord.NewFile(canvasFile, "", bytes.NewReader(p.Canvas))}
		return v
	}
	parts = append(parts,
		discord.NewSmallSeparator(),
		discord.NewTextDisplay("-# "+strings.Join(meta, " · ")),
		recent,
	)

	v := card(accent, parts...)
	if p.Cover != nil {
		v.Files = []*discord.File{p.Cover.file()}
	}
	return v
}
