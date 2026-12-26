package bot

import (
	"bytes"
	"context"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"strconv"
	"time"

	fmtracker "github.com/fmtracker/libgo"
	_ "golang.org/x/image/webp"
)

const (
	artCacheSize  = 256 // covers are up to a few hundred KB each
	artCacheTTL   = time.Hour
	missingArtTTL = 5 * time.Minute
)

// Discord shows these as thumbnails; femme's SVG placeholder it cannot.
var artExt = map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/webp": ".webp"}

// cover is the album art, or the artist image when there is no album. Best effort: nil when
// the API has none or cannot be reached. Covers are cached, decoded colour included; missing art
// is cached too, as nil, but only briefly: femme also draws its placeholder when its sources do
// not answer.
func (b *Bot) cover(ctx context.Context, artist fmtracker.Named, album *fmtracker.Titled) *cover {
	key, alt := "artists/"+strconv.FormatInt(artist.ID, 10), artist.Name
	fetch := func() (*fmtracker.Art, error) { return b.API.ArtistArt(ctx, artist.ID, fmtracker.ArtMedium) }
	if album != nil {
		key, alt = "albums/"+strconv.FormatInt(album.ID, 10), album.Title+" by "+artist.Name
		fetch = func() (*fmtracker.Art, error) { return b.API.AlbumArt(ctx, album.ID, fmtracker.ArtMedium) }
	}
	cv, err := b.art.Do(key, func() (*cover, time.Duration, error) {
		art, err := fetch()
		if err != nil {
			return nil, 0, err
		}
		ext, ok := artExt[art.ContentType]
		if art.IsPlaceholder() || !ok {
			return nil, missingArtTTL, nil
		}
		return &cover{Ext: ext, Data: art.Data, Color: accentColor(art.Data)}, artCacheTTL, nil
	})
	if err != nil {
		b.Log.Debug("cover art unavailable", "art", key, "err", err)
		return nil
	}
	return withAlt(cv, alt)
}

// maxAltText is Discord's limit for media descriptions; femme allows longer names.
const maxAltText = 1024

func withAlt(cv *cover, alt string) *cover {
	if cv == nil {
		return nil
	}
	copied := *cv
	copied.Alt = clip(alt, maxAltText)
	return &copied
}

// accentColor is a vivid average of the image, or the brand color when it cannot be decoded.
// Pixels are weighted by saturation so a colorful cover does not average out to grey.
func accentColor(data []byte) int {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return colorBrand
	}
	bounds := img.Bounds()
	step := max(1, max(bounds.Dx(), bounds.Dy())/64)
	var r, g, bl, weight float64
	for y := bounds.Min.Y; y < bounds.Max.Y; y += step {
		for x := bounds.Min.X; x < bounds.Max.X; x += step {
			pr, pg, pb, _ := img.At(x, y).RGBA()
			fr, fg, fb := float64(pr>>8), float64(pg>>8), float64(pb>>8)
			hi, lo := max(fr, fg, fb), min(fr, fg, fb)
			w := 1 + 8*(hi-lo)/255
			r, g, bl, weight = r+fr*w, g+fg*w, bl+fb*w, weight+w
		}
	}
	if weight == 0 {
		return colorBrand
	}
	return int(r/weight)<<16 | int(g/weight)<<8 | int(bl/weight)
}
