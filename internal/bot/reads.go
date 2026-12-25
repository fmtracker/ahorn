package bot

import (
	"fmt"
	"strings"
	"time"

	"github.com/elisiei/ahorn/internal/store"
)

// The read cache keeps femme's answers briefly. Answers about a user's plays are keyed by the
// play count femme reported in the same command, so a new, synced or deleted play changes the key
// and is never answered from an older entry. Lifetimes bound what the count cannot see: sliding
// windows moving on, totals over everyone changing.
const (
	readCacheSize = 20000
	catalogTTL    = 5 * time.Minute  // totals over all users
	allTimeTTL    = 10 * time.Minute // a user's all-time figures, keyed by their play count
	windowTTL     = 5 * time.Minute  // figures over the last days, which change as days pass
)

// cached returns the cached answer for key or loads and keeps it for ttl. Concurrent commands
// asking for the same answer share one request. Errors are not kept.
func cached[T any](b *Bot, key string, ttl time.Duration, load func() (T, error)) (T, error) {
	v, err := b.reads.Do(key, func() (any, time.Duration, error) {
		v, err := load()
		return v, ttl, err
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return v.(T), nil
}

// playsVersion names a user's plays as one reader sees them. Only the owner's own token sees a
// private profile, so the owner's answers and everyone else's are kept apart.
type playsVersion struct {
	user, access string
	plays        int
}

func versionOf(rd reader, target store.Link, plays int) playsVersion {
	access := "public"
	if rd.token != "" && rd.token == target.AccessToken {
		access = "owner"
	}
	return playsVersion{user: strings.ToLower(target.FmUsername), access: access, plays: plays}
}

// key is a cache key for one kind of answer at this version.
func (v playsVersion) key(parts ...any) string {
	s := make([]string, len(parts))
	for i, p := range parts {
		s[i] = fmt.Sprint(p)
	}
	return fmt.Sprintf("user/%s/%s/%d/%s", v.user, v.access, v.plays, strings.Join(s, "/"))
}
