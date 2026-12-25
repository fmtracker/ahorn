package bot

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	fmtracker "github.com/fmtracker/libgo"
)

// num writes n with thousands separators: 12,345.
func num[T ~int | ~int64](n T) string {
	s := strconv.FormatInt(int64(n), 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// plural is "1 play" or "12,345 plays".
func plural[T ~int | ~int64](n T, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return num(n) + " " + word + "s"
}

// clock is a track length: 3:40, or 1:02:03.
func clock(d time.Duration) string {
	s := int(d.Round(time.Second).Seconds())
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// span is a listening time: 3d 4h, 5h 12m or 42m.
func span(d time.Duration) string {
	h := int64(d.Hours())
	switch {
	case h >= 24:
		return fmt.Sprintf("%sd %dh", num(h/24), h%24)
	case h >= 1:
		return fmt.Sprintf("%dh %dm", h, int64(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dm", int64(d.Minutes()))
	}
}

// flag is the emoji of an ISO 3166 country code, or empty.
func flag(code string) string {
	if len(code) != 2 {
		return ""
	}
	var b strings.Builder
	for _, r := range strings.ToUpper(code) {
		if r < 'A' || r > 'Z' {
			return ""
		}
		b.WriteRune(0x1F1E6 + r - 'A')
	}
	return b.String()
}

// genres names the most voted genres.
func genres(g []fmtracker.GenreVotes, max int) string {
	g = slices.Clone(g)
	slices.SortStableFunc(g, func(a, b fmtracker.GenreVotes) int { return b.Votes - a.Votes })
	names := make([]string, 0, max)
	for _, v := range g {
		if len(names) == max {
			break
		}
		names = append(names, md(v.Name, 30))
	}
	return strings.Join(names, " · ")
}

var bars = []rune("▁▂▃▄▅▆▇█")

// sparkline draws values as block characters scaled to the largest.
func sparkline(values []int) string {
	peak := slices.Max(append([]int{1}, values...))
	out := make([]rune, len(values))
	for i, v := range values {
		out[i] = bars[min(len(bars)-1, v*(len(bars)-1)/peak)]
		if v == 0 {
			out[i] = '·'
		}
	}
	return string(out)
}

// rankMark is the crown for first place, medals for second and third, and the number after.
func rankMark(rank int) string {
	switch rank {
	case 1:
		return "👑"
	case 2:
		return "🥈"
	case 3:
		return "🥉"
	default:
		return fmt.Sprintf("`%d`", rank)
	}
}

// ordinal is 1st, 2nd, 3rd, 4th.
func ordinal(n int64) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return num(n) + suffix
}
