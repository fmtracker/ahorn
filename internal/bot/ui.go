package bot

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

const (
	colorBrand = 0x8b5cf6
	colorOK    = 0x22c55e
	colorWarn  = 0xf59e0b
	colorError = 0xef4444
	colorMuted = 0x64748b
)

var markdownEscaper = strings.NewReplacer(
	`\`, `\\`, `*`, `\*`, `_`, `\_`, "`", "\\`", `~`, `\~`, `|`, `\|`,
	`>`, `\>`, `<`, `\<`, `#`, `\#`, `[`, `\[`, `]`, `\]`,
)

// md escapes user-controlled text for Discord markdown and caps it at max runes.
func md(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > max {
		r := []rune(s)
		s = strings.TrimSpace(string(r[:max-1])) + "…"
	}
	return markdownEscaper.Replace(s)
}

// noMentions stops a track title like "@everyone" from pinging anyone.
func noMentions() *discord.AllowedMentions {
	return &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}, Roles: []snowflake.ID{}, Users: []snowflake.ID{}}
}

// view is a rendered Components V2 message: layout plus the files it references.
type view struct {
	Components []discord.LayoutComponent
	Files      []*discord.File
}

func (v view) create(ephemeral bool) discord.MessageCreate {
	msg := discord.NewMessageCreateV2(v.Components...).WithEphemeral(ephemeral)
	msg.Files = v.Files
	msg.AllowedMentions = noMentions()
	return msg
}

func (v view) update() discord.MessageUpdate {
	msg := discord.NewMessageUpdateV2(v.Components...)
	msg.AllowedMentions = noMentions()
	if len(v.Files) > 0 {
		msg.Files = v.Files
	} else {
		// Drop attachments of the previous page or card.
		msg.Attachments = &[]discord.AttachmentUpdate{}
	}
	return msg
}

func card(accent int, parts ...discord.ContainerSubComponent) view {
	return view{Components: []discord.LayoutComponent{discord.NewContainer(parts...).WithAccentColor(accent)}}
}

// notice is a one-off status card: a title, a body and an optional footnote.
func notice(accent int, title, body, foot string) view {
	text := "### " + title
	if body != "" {
		text += "\n" + body
	}
	if foot != "" {
		text += "\n-# " + foot
	}
	return card(accent, discord.NewTextDisplay(text))
}

func errorCard(title, body string) view { return notice(colorError, title, body, "") }

// cover is album or artist art ready to attach.
type cover struct {
	Ext   string
	Data  []byte
	Color int
	Alt   string
}

func (c *cover) file() *discord.File {
	return discord.NewFile("cover"+c.Ext, c.Alt, bytes.NewReader(c.Data))
}

func (c *cover) thumbnail() discord.ThumbnailComponent {
	return discord.NewThumbnail("attachment://cover" + c.Ext).WithDescription(c.Alt)
}

// section puts texts next to the cover, or stacks them when there is none.
func section(c *cover, texts ...string) []discord.ContainerSubComponent {
	// Discord rejects empty text displays.
	texts = slices.DeleteFunc(slices.Clone(texts), func(t string) bool { return strings.TrimSpace(t) == "" })
	if c == nil {
		return []discord.ContainerSubComponent{discord.NewTextDisplay(strings.Join(texts, "\n"))}
	}
	subs := make([]discord.SectionSubComponent, len(texts))
	for i, t := range texts {
		subs[i] = discord.NewTextDisplay(t)
	}
	return []discord.ContainerSubComponent{discord.NewSection(subs...).WithAccessory(c.thumbnail())}
}

func timestamp(unix int64, style string) string { return fmt.Sprintf("<t:%d:%s>", unix, style) }
