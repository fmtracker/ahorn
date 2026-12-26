package bot

import (
	"fmt"
	"net/url"
	"strings"
	"unicode/utf16"

	"github.com/disgoorg/disgo/discord"
)

// site is the FmTracker website (kirsch) that names link to: profiles at /user/{name}, and
// artists, albums, tracks and genres at /{kind}/{id}. Empty leaves names as plain text.
type site string

// DefaultWebsite is the public FmTracker website.
const DefaultWebsite = "https://fm.elisiei.cc"

// userURL is the profile page of the femme user name.
func (s site) userURL(name string) string {
	if s == "" || name == "" {
		return ""
	}
	return string(s) + "/user/" + pathPart(name)
}

// itemURL is the page of an artist, album, track or genre; countries and years have none.
func (s site) itemURL(k kind, id int64) string {
	if s == "" || id <= 0 || k > kindGenre {
		return ""
	}
	return fmt.Sprintf("%s/%s/%d", s, k.page(), id)
}

// page is the website's path for the kind's pages.
func (k kind) page() string {
	if k == kindGenre {
		return "genres"
	}
	return k.String()
}

// pathPart escapes a path segment, brackets included, so it cannot end a markdown link early.
func pathPart(s string) string {
	return strings.NewReplacer("(", "%28", ")", "%29").Replace(url.PathEscape(s))
}

// linked is text, already escaped for markdown, as a link to address; text alone without one. The
// angle brackets keep Discord from previewing the page.
func linked(text, address string) string {
	if address == "" || text == "" {
		return text
	}
	return "[" + text + "](<" + address + ">)"
}

// user is a femme user name, escaped and linked to their profile.
func (s site) user(name string, max int) string { return linked(md(name, max), s.userURL(name)) }

// item is a name, escaped and linked to its page.
func (s site) item(k kind, id int64, name string, max int) string {
	return linked(md(name, max), s.itemURL(k, id))
}

// websiteOf reads the website's address: an http or https URL, without a trailing slash.
func websiteOf(raw string) (site, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%q is not an http or https address", raw)
	}
	return site(raw), nil
}

// SetWebsite sets the FmTracker website names link to; empty turns the links off.
func (b *Bot) SetWebsite(raw string) error {
	s, err := websiteOf(raw)
	if err != nil {
		return err
	}
	b.site = s
	return nil
}

// maxText is how much text Discord takes in one message's text displays, in UTF-16 units.
const maxText = 4000

// textLength is the text of v as Discord counts it.
func textLength(v view) int {
	n := 0
	var walk func(c discord.Component)
	walk = func(c discord.Component) {
		switch c := c.(type) {
		case discord.ContainerComponent:
			for _, sub := range c.Components {
				walk(sub)
			}
		case discord.SectionComponent:
			for _, sub := range c.Components {
				walk(sub)
			}
		case discord.TextDisplayComponent:
			n += len(utf16.Encode([]rune(c.Content)))
		}
	}
	for _, c := range v.Components {
		walk(c)
	}
	return n
}

// fitted renders a view with links to s, or without them when they would push its text past
// Discord's limit, such as a page of long titles each linked to its page.
func fitted(s site, render func(site) view) view {
	if v := render(s); s == "" || textLength(v) <= maxText {
		return v
	}
	return render("")
}
