package bot

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"
	fmtracker "github.com/fmtracker/libgo"

	"github.com/elisiei/ahorn/internal/store"
)

// femme has no search, so names are found in the index: autocomplete offers what the viewer and
// everyone else has played, and its choices carry the femme ID.

const idPrefix = "id:"

// item is what a command is about.
type item struct {
	Kind    kind
	ID      int64
	Name    string
	Artist  string            // for albums and tracks
	ArtistR fmtracker.Named   // when known, for art
	Album   *fmtracker.Titled // when known, for a track's cover
}

func (it item) label() string {
	if it.Kind == kindArtist {
		return it.Name
	}
	return it.Name + " — " + it.Artist
}

// resolveError is a resolution failure the user should read.
type resolveError struct{ title, body string }

func (e *resolveError) Error() string { return e.title }

// resolve finds the item for a query: an autocomplete choice, a typed name ("Title" or
// "Artist - Title"), or, when empty, what the viewer is playing or played last.
func (b *Bot) resolve(ctx context.Context, viewer snowflake.ID, k kind, query string) (item, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return b.current(ctx, viewer, k)
	}
	if rest, ok := strings.CutPrefix(query, idPrefix); ok {
		if id, err := strconv.ParseInt(rest, 10, 64); err == nil {
			return b.byID(ctx, k, id)
		}
	}
	find := func(name, artist string) (store.Item, error) {
		return b.Store.FindItemByName(ctx, store.FindItemByNameParams{DiscordUserID: viewer.String(), Kind: int16(k), NameKey: strings.ToLower(name), ArtistKey: strings.ToLower(artist)})
	}
	found, err := find(query, "")
	if errors.Is(err, store.ErrNotFound) && k != kindArtist {
		if artist, title, ok := strings.Cut(query, " - "); ok {
			found, err = find(strings.TrimSpace(title), strings.TrimSpace(artist))
		}
	}
	if errors.Is(err, store.ErrNotFound) {
		return item{}, &resolveError{"Nothing found", fmt.Sprintf("No %s called **%s** has been played by anyone ahorn knows. Pick one of the suggestions as you type.", k, md(query, 80))}
	}
	if err != nil {
		return item{}, err
	}
	return fromStore(found), nil
}

func fromStore(s store.Item) item {
	return item{Kind: kind(s.Kind), ID: s.ID, Name: s.Name, Artist: s.Artist}
}

// byID is an item from the index, or from femme's catalog when nobody ahorn knows played it.
func (b *Bot) byID(ctx context.Context, k kind, id int64) (item, error) {
	s, err := b.Store.GetItem(ctx, store.GetItemParams{Kind: int16(k), ID: id})
	if err == nil {
		return fromStore(s), nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return item{}, err
	}
	notFound := &resolveError{"Nothing found", "FmTracker does not know that " + k.String() + "."}
	switch k {
	case kindArtist:
		a, err := b.API.Artist(ctx, id)
		if err != nil {
			return item{}, catalogErr(err, notFound)
		}
		return item{Kind: k, ID: id, Name: a.Name, ArtistR: a.Named}, nil
	case kindAlbum:
		a, err := b.API.Album(ctx, id)
		if err != nil {
			return item{}, catalogErr(err, notFound)
		}
		return item{Kind: k, ID: id, Name: a.Title, Artist: a.Artist.Name, ArtistR: a.Artist}, nil
	default:
		t, err := b.API.Track(ctx, id)
		if err != nil {
			return item{}, catalogErr(err, notFound)
		}
		return item{Kind: k, ID: id, Name: t.Title, Artist: t.Artist.Name, ArtistR: t.Artist}, nil
	}
}

func catalogErr(err error, notFound error) error {
	if errors.Is(err, fmtracker.ErrNotFound) {
		return notFound
	}
	return err
}

// current is the viewer's playing or last played artist, album or track.
func (b *Bot) current(ctx context.Context, viewer snowflake.ID, k kind) (item, error) {
	link, err := b.link(ctx, viewer)
	if errors.Is(err, errNoLink) {
		return item{}, &resolveError{"Name something", fmt.Sprintf("Type %s, or `/login` so ahorn can use what you're playing.", article(k))}
	}
	if err != nil {
		return item{}, err
	}
	api := b.API.WithToken(link.AccessToken)
	var artist fmtracker.Named
	var track fmtracker.Titled
	var album *fmtracker.Titled
	profile, err := api.Profile(ctx, link.FmUsername)
	if err != nil {
		return item{}, err
	}
	if p := profile.NowPlaying; p != nil {
		artist, track, album = p.Artist, p.Track, p.Album
	} else {
		h, err := api.History(ctx, link.FmUsername, fmtracker.HistoryOptions{Limit: 1})
		if err != nil {
			return item{}, err
		}
		if len(h.Scrobbles) == 0 {
			return item{}, &resolveError{"Name something", fmt.Sprintf("You haven't played anything yet, so type %s.", article(k))}
		}
		s := h.Scrobbles[0]
		artist, track, album = s.Artist, s.Track, s.Album
	}
	it := item{Kind: k, ArtistR: artist, Album: album}
	switch k {
	case kindArtist:
		it.ID, it.Name = artist.ID, artist.Name
	case kindAlbum:
		if album == nil {
			return item{}, &resolveError{"No album", fmt.Sprintf("**%s** has no album, so type one.", md(track.Title, 80))}
		}
		it.ID, it.Name, it.Artist = album.ID, album.Title, artist.Name
	default:
		it.ID, it.Name, it.Artist = track.ID, track.Title, artist.Name
	}
	if it.ID == 0 {
		return item{}, &resolveError{"Not identified yet", fmt.Sprintf("FmTracker hasn't matched this %s to its catalog yet, so type one.", k)}
	}
	// So the name is known even before the next index update.
	if err := upsertItems(ctx, b.Store.Queries, []itemRow{{itemKey{k, it.ID}, it.Name, it.Artist}}); err != nil {
		b.Log.Warn("remember item", "err", err)
	}
	return it, nil
}

// onAutocomplete suggests the viewer's own matches first, then anyone's.
func (b *Bot) onAutocomplete(e *handler.AutocompleteEvent) error {
	k := kindArtist
	switch {
	case strings.Contains(e.Data.CommandPath(), "album"):
		k = kindAlbum
	case strings.Contains(e.Data.CommandPath(), "track"):
		k = kindTrack
	}
	needle := strings.ToLower(strings.TrimSpace(e.Data.Focused().String()))
	choices := make([]discord.AutocompleteChoice, 0, 25)
	seen := map[int64]bool{}
	add := func(id int64, name, artist string, plays int64) {
		if seen[id] || len(choices) == 25 {
			return
		}
		seen[id] = true
		label := name
		if artist != "" {
			label += " — " + artist
		}
		if plays > 0 {
			label += fmt.Sprintf(" · %s plays", num(plays))
		}
		choices = append(choices, discord.AutocompleteChoiceString{Name: clip(label, 100), Value: idPrefix + strconv.FormatInt(id, 10)})
	}
	own, err := b.Store.SearchUserItems(e.Ctx, store.SearchUserItemsParams{DiscordUserID: e.User().ID.String(), Kind: int16(k), Pattern: likePattern(needle), Lim: 25})
	if err != nil {
		return err
	}
	for _, r := range own {
		add(r.ID, r.Name, r.Artist, r.Plays)
	}
	// Under three characters there are no trigrams to search everyone's names with.
	if utf8.RuneCountInString(needle) >= 3 && len(choices) < 25 {
		anyone, err := b.Store.SearchItems(e.Ctx, store.SearchItemsParams{Kind: int16(k), Pattern: likePattern(needle), Lim: 25})
		if err != nil {
			return err
		}
		for _, r := range anyone {
			add(r.ID, r.Name, r.Artist, 0)
		}
	}
	return e.AutocompleteResult(choices)
}

// clip shortens s to max runes.
func clip(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// likePattern matches names containing needle, which is lower case.
func likePattern(needle string) string { return "%" + likeEscaper.Replace(needle) + "%" }
