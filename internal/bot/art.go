package bot

import (
	"bytes"
	"container/list"
	"context"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"strconv"
	"sync"
	"time"

	fmtracker "github.com/fmtracker/libgo"
	_ "golang.org/x/image/webp"
)

const (
	artCacheSize  = 256
	artCacheTTL   = time.Hour
	missingArtTTL = 5 * time.Minute
)

// artCache keeps recent covers so popular albums are not fetched and decoded on every /fm.
// Missing art (the API placeholder) is cached too, as a nil cover.
type artCache struct {
	mu    sync.Mutex
	order *list.List
	items map[string]*list.Element
}

type artEntry struct {
	key     string
	cover   *cover
	expires time.Time
}

func newArtCache() *artCache {
	return &artCache{order: list.New(), items: make(map[string]*list.Element)}
}

func (c *artCache) get(key string) (*cover, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return nil, false
	}
	entry := el.Value.(*artEntry)
	if time.Now().After(entry.expires) {
		c.order.Remove(el)
		delete(c.items, key)
		return nil, false
	}
	c.order.MoveToFront(el)
	return entry.cover, true
}

func (c *artCache) put(key string, cv *cover, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.order.Remove(el)
	}
	c.items[key] = c.order.PushFront(&artEntry{key: key, cover: cv, expires: time.Now().Add(ttl)})
	for c.order.Len() > artCacheSize {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		delete(c.items, oldest.Value.(*artEntry).key)
	}
}

// Discord shows these as thumbnails; femme's SVG placeholder it cannot.
var artExt = map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/webp": ".webp"}

// cover is the album art, or the artist image when there is no album. Best effort: nil when
// the API has none or cannot be reached.
func (b *Bot) cover(ctx context.Context, artist fmtracker.Named, album *fmtracker.Titled) *cover {
	key, alt := "artists/"+strconv.FormatInt(artist.ID, 10), artist.Name
	fetch := func() (*fmtracker.Art, error) { return b.API.ArtistArt(ctx, artist.ID, fmtracker.ArtMedium) }
	if album != nil {
		key, alt = "albums/"+strconv.FormatInt(album.ID, 10), album.Title+" by "+artist.Name
		fetch = func() (*fmtracker.Art, error) { return b.API.AlbumArt(ctx, album.ID, fmtracker.ArtMedium) }
	}
	if cv, ok := b.art.get(key); ok {
		return withAlt(cv, alt)
	}
	art, err := fetch()
	if err != nil {
		b.Log.Debug("cover art unavailable", "art", key, "err", err)
		return nil
	}
	ext, ok := artExt[art.ContentType]
	if art.IsPlaceholder() || !ok {
		// femme also draws a placeholder when its sources do not answer; ask again soon.
		b.art.put(key, nil, missingArtTTL)
		return nil
	}
	cv := &cover{Ext: ext, Data: art.Data, Color: accentColor(art.Data)}
	b.art.put(key, cv, artCacheTTL)
	return withAlt(cv, alt)
}

func withAlt(cv *cover, alt string) *cover {
	if cv == nil {
		return nil
	}
	copied := *cv
	copied.Alt = alt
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
