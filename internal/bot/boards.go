package bot

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/disgoorg/disgo/discord"

	"github.com/elisiei/ahorn/internal/canvas"
	"github.com/elisiei/ahorn/internal/fonts"
)

// canvas:true answers a social view with an image card instead of text: the same figures as a
// Board, with the view's buttons and menus under it.

const boardFile = "board.png"

// render runs an image render, a few at a time: they are CPU-bound, and a burst of them must not
// starve every other command.
func (b *Bot) render(draw func() ([]byte, error)) ([]byte, error) {
	b.renders <- struct{}{}
	defer func() { <-b.renders }()
	return draw()
}

// board is the image card of bd, with the view's controls under it.
func (b *Bot) board(bd canvas.Board, accent int, controls ...discord.ContainerSubComponent) view {
	bd.Accent = canvas.RGB(accent)
	png, err := b.render(func() ([]byte, error) { return canvas.Render(bd) })
	if err != nil {
		b.Log.Warn("render board", "err", err)
		return errorCard("Image unavailable", "The card could not be drawn. Try again without `canvas`.")
	}
	parts := []discord.ContainerSubComponent{discord.NewMediaGallery(discord.MediaGalleryItem{
		Media:       discord.UnfurledMediaItem{URL: "attachment://" + boardFile},
		Description: clip(boardAlt(bd), maxAltText),
	})}
	parts = append(parts, controls...)
	v := card(accent, parts...)
	v.Files = []*discord.File{discord.NewFile(boardFile, "", bytes.NewReader(png))}
	return v
}

// boardAlt is the card in words, for screen readers.
func boardAlt(bd canvas.Board) string {
	parts := []string{bd.Kicker + ": " + bd.Title}
	for _, s := range []string{bd.Subtitle, bd.Stats} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	for _, r := range bd.Rows {
		entry := r.Name
		if r.Value != "" {
			entry += " " + r.Value
		}
		if r.Value2 != "" {
			entry += " and " + r.Value2
		}
		parts = append(parts, entry)
	}
	return strings.Join(parts, ". ")
}

// artistLang is the language an artist's names are in, from their country, for the Han characters
// of names that do not tell their own (see fonts.Lang). femme's answer is cached like the
// catalog's; Unknown when it does not know the country.
func (b *Bot) artistLang(ctx context.Context, artistID int64) fonts.Lang {
	if artistID == 0 {
		return fonts.Unknown
	}
	info, err := b.catalog(ctx, item{Kind: kindArtist, ID: artistID})
	if err != nil {
		return fonts.Unknown
	}
	return fonts.LangOfCountry(info.Country)
}

// coverAccent is a cover's colour, or the brand's without one.
func coverAccent(c *cover) int {
	if c == nil {
		return colorBrand
	}
	return c.Color
}

func coverData(c *cover) []byte {
	if c == nil {
		return nil
	}
	return c.Data
}

// share is n against the largest, for a row's bar.
func share[T ~int | ~int64](n, largest T) float64 {
	if largest <= 0 {
		return 0
	}
	return float64(n) / float64(largest)
}

func whoKnowsBoard(w whoKnowsView) canvas.Board {
	where := "in " + w.Scope
	if w.Global {
		where = "on ahorn"
	}
	bd := canvas.Board{
		Cover:  coverData(w.Cover),
		Kicker: fmt.Sprintf("%s · who knows %s", w.Item.Kind, where),
		Title:  w.Item.Name,
		Stats:  plural(w.Listeners, "listener") + " · " + plural(w.Plays, "play"),
		Empty:  "Nobody here has played this yet.",
	}
	if w.Global {
		bd.Empty = "Nobody on ahorn has played this yet."
	}
	switch {
	case w.Item.Kind != kindArtist:
		bd.Subtitle = "by " + w.Item.Artist
	case w.Catalog != nil:
		bd.Subtitle = plainGenres(w.Catalog, 3)
	}
	largest := w.ViewerPlays
	if len(w.Rows) > 0 {
		largest = max(largest, w.Rows[0].Plays)
	}
	for i, r := range w.Rows {
		bd.Rows = append(bd.Rows, canvas.Row{Rank: i + 1, Name: r.Name, Value: num(r.Plays), Share: share(r.Plays, largest), Highlight: r.UserID == w.Viewer})
	}
	if w.ViewerRank > 0 {
		bd.Rows = append(bd.Rows, canvas.Row{Rank: int(w.ViewerRank), Name: w.ViewerName, Value: num(w.ViewerPlays),
			Share: share(w.ViewerPlays, largest), Highlight: true, Gap: true})
	}
	if c := w.Catalog; c != nil {
		bd.Footer = fmt.Sprintf("All of FmTracker: %s · %s", plural(c.Listeners, "listener"), plural(c.Plays, "play"))
	}
	return bd
}

// plainGenres is the most voted genres as plain text, for images.
func plainGenres(c *catalogInfo, n int) string {
	var names []string
	for _, g := range c.Genres[:min(n, len(c.Genres))] {
		names = append(names, g.Name)
	}
	return strings.Join(names, " · ")
}

func serverBoard(c serverChart) canvas.Board {
	bd := canvas.Board{
		Cover:    coverData(c.Cover),
		Kicker:   fmt.Sprintf("Server top %s · all time", c.Kind.plural()),
		Title:    c.Scope,
		Subtitle: fmt.Sprintf("from %s ahorn knows · page %d", plural(c.Members, "member"), c.Page),
		Empty:    "Nobody here has plays ahorn knows of yet.",
		Footer:   "Members who have used ahorn here, private profiles left out",
	}
	if c.Page > 1 {
		bd.Empty = "That's everything."
	}
	var largest int64
	if len(c.Rows) > 0 {
		largest = c.Rows[0].Plays
	}
	for i, r := range c.Rows {
		bd.Rows = append(bd.Rows, canvas.Row{Rank: (c.Page-1)*serverPageSize + i + 1, Name: r.Name, Sub: r.Artist,
			Note: plural(r.Listeners, "listener"), Value: num(r.Plays), Share: share(r.Plays, largest)})
	}
	return bd
}

func crownsBoard(c crownsView) canvas.Board {
	name := c.Name
	if name == "" {
		name = "Crowns"
	}
	bd := canvas.Board{
		Cover:    coverData(c.Cover),
		Kicker:   "Crowns · " + c.Scope,
		Title:    name,
		Subtitle: fmt.Sprintf("%s · at least %d plays each", plural(len(c.Crowns), "crown"), crownMinPlays),
		Empty:    fmt.Sprintf("No crowns yet: play an artist more than anyone else here, at least %d times.", crownMinPlays),
	}
	if c.Private {
		bd.Empty = "Private profiles hold no crowns."
	}
	pages := max(1, (len(c.Crowns)+crownsPerPage-1)/crownsPerPage)
	page := min(c.Page, pages)
	from := (page - 1) * crownsPerPage
	var largest int64
	if len(c.Crowns) > 0 {
		largest = c.Crowns[0].Plays
	}
	for i, cr := range c.Crowns[from:min(from+crownsPerPage, len(c.Crowns))] {
		note := "unchallenged"
		if cr.Next != "" {
			note = fmt.Sprintf("ahead of %s by %s", cr.Next, num(cr.Plays-cr.NextPlays))
		}
		bd.Rows = append(bd.Rows, canvas.Row{Rank: from + i + 1, Name: cr.Artist, Note: note, Value: num(cr.Plays), Share: share(cr.Plays, largest)})
	}
	if len(c.Holders) > 0 {
		var top []string
		for _, h := range c.Holders[:min(3, len(c.Holders))] {
			top = append(top, fmt.Sprintf("%s %s", h.Name, num(h.Crowns)))
		}
		bd.Footer = "Most crowns: " + strings.Join(top, " · ")
	}
	return bd
}

func tasteBoard(t tasteView) canvas.Board {
	title := "No taste score yet"
	if t.Score != nil {
		title = fmt.Sprintf("%.0f%% taste in common", *t.Score)
	}
	stats := fmt.Sprintf("%s of your top %d artists shared", num(len(t.Shared)), t.Compared)
	if t.GenresCounted > 0 {
		stats += fmt.Sprintf(" · %d of your top %d genres", len(t.SharedGenres), t.GenresCounted)
	}
	bd := canvas.Board{
		Cover:    coverData(t.Cover),
		Kicker:   "Taste · " + strings.ToLower(t.Period.Label),
		Title:    title,
		Subtitle: t.Me + " & " + t.Them,
		Stats:    stats,
		Empty:    "None of your top artists are the same.",
		Legend:   []canvas.Legend{{Label: t.Me}, {Label: t.Them, Second: true}},
	}
	shown := t.Shared[:min(tasteShown, len(t.Shared))]
	largest := 0
	for _, a := range shown {
		largest = max(largest, a.Mine, a.Their)
	}
	for i, a := range shown {
		bd.Rows = append(bd.Rows, canvas.Row{Rank: i + 1, Name: a.Name, Value: num(a.Mine), Value2: num(a.Their),
			Share: share(a.Mine, largest), Share2: share(a.Their, largest)})
	}
	if len(t.SharedGenres) > 0 {
		bd.Footer = "Shared genres: " + strings.Join(t.SharedGenres[:min(4, len(t.SharedGenres))], " · ")
	}
	return bd
}

func neighboursBoard(user string, list []neighbour) canvas.Board {
	bd := canvas.Board{
		Kicker:   "Neighbours · over the last year",
		Title:    "Closest taste on FmTracker",
		Subtitle: "for " + user,
		Empty:    "Nobody close yet. Keep listening.",
	}
	for i, n := range list {
		row := canvas.Row{Rank: i + 1, Name: n.Username, Value: fmt.Sprintf("%.0f%%", n.SharedTaste), Share: n.SharedTaste / 100}
		if n.OnAhorn {
			row.Sub = "on ahorn"
		}
		if len(n.SharedArtists) > 0 {
			row.Note = "both play " + strings.Join(n.SharedArtists[:min(2, len(n.SharedArtists))], ", ")
		}
		bd.Rows = append(bd.Rows, row)
	}
	return bd
}
