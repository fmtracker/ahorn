// Package fonts is the typeface of every image ahorn draws: Manrope, in three weights (medium for
// body text, semibold for names and small capitals, bold for titles and figures), with fallbacks
// for what Manrope lacks, character by character:
//
//   - Noto Sans, for the rest of Latin, Greek and Cyrillic, such as Kazakh, Tatar or Bashkir
//     letters;
//   - Noto Sans JP, SC and KR, for Japanese, Chinese and Korean.
//
// Han characters are drawn differently in Japan, China and Korea, so each text takes the forms of
// its language: see Lang. All fonts are under the SIL Open Font License (Manrope-OFL.txt,
// NotoSans-OFL.txt, NotoSansCJK-OFL.txt).
package fonts

import (
	_ "embed"
	"image"
	"strings"
	"unicode"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

var (
	//go:embed Manrope-Medium.ttf
	mediumTTF []byte
	//go:embed Manrope-SemiBold.ttf
	semiboldTTF []byte
	//go:embed Manrope-Bold.ttf
	boldTTF []byte

	//go:embed NotoSans-Medium.ttf
	notoMediumTTF []byte
	//go:embed NotoSans-SemiBold.ttf
	notoSemiBoldTTF []byte
	//go:embed NotoSans-Bold.ttf
	notoBoldTTF []byte
	//go:embed NotoSansJP-Medium.otf
	jpMediumOTF []byte
	//go:embed NotoSansJP-Bold.otf
	jpBoldOTF []byte
	//go:embed NotoSansSC-Medium.otf
	scMediumOTF []byte
	//go:embed NotoSansSC-Bold.otf
	scBoldOTF []byte
	//go:embed NotoSansKR-Medium.otf
	krMediumOTF []byte
	//go:embed NotoSansKR-Bold.otf
	krBoldOTF []byte

	// Manrope, the typeface: pass these to Face.
	Medium, SemiBold, Bold = parse(mediumTTF), parse(semiboldTTF), parse(boldTTF)

	cjkMedium = cjk{jp: parse(jpMediumOTF), sc: parse(scMediumOTF), kr: parse(krMediumOTF)}

	// What fills in for each weight of Manrope. CJK has no semibold: medium keeps small names
	// light enough to read, as dense characters look heavier than Latin at one weight.
	fallbacks = map[*opentype.Font]fallback{
		Medium:   {noto: parse(notoMediumTTF), cjk: cjkMedium},
		SemiBold: {noto: parse(notoSemiBoldTTF), cjk: cjkMedium},
		Bold:     {noto: parse(notoBoldTTF), cjk: cjk{jp: parse(jpBoldOTF), sc: parse(scBoldOTF), kr: parse(krBoldOTF)}},
	}
)

type (
	cjk      struct{ jp, sc, kr *opentype.Font }
	fallback struct {
		noto *opentype.Font
		cjk
	}
)

func parse(data []byte) *opentype.Font {
	f, err := opentype.Parse(data)
	if err != nil {
		panic(err) // embedded, so a broken font is a build mistake
	}
	return f
}

func newFace(f *opentype.Font, size float64) font.Face {
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		panic(err) // the embedded fonts always make faces
	}
	return face
}

// Lang is the language whose forms Han characters take.
type Lang int

const (
	// Unknown text has nothing that tells: pure Han shared by the languages, or no Han at all.
	Unknown Lang = iota
	Japanese
	Chinese
	Korean
)

// LangOfCountry is the language of an ISO 3166 country's Han characters, Unknown elsewhere: the
// hint for an artist's names.
func LangOfCountry(code string) Lang {
	switch strings.ToUpper(code) {
	case "JP":
		return Japanese
	case "CN", "TW", "HK", "MO", "SG":
		return Chinese
	case "KR", "KP":
		return Korean
	}
	return Unknown
}

// Face is f, one of Manrope's weights, at size pixels, with its fallbacks. Text whose own
// characters do not tell its language takes the Japanese forms: Simplified Chinese nearly always
// has a character of its own. FaceIn takes another default. Faces are not safe for concurrent
// use: each image needs its own.
func Face(f *opentype.Font, size float64) font.Face { return FaceIn(f, size, Japanese) }

// FaceIn is Face with the language of text whose own characters do not tell, such as an artist's
// country gives.
func FaceIn(f *opentype.Font, size float64, hint Lang) font.Face {
	fb, ok := fallbacks[f]
	if !ok {
		return newFace(f, size)
	}
	main, noto := newFace(f, size), newFace(fb.noto, size)
	jp, sc, kr := newFace(fb.jp, size), newFace(fb.sc, size), newFace(fb.kr, size)
	langs := &stacks{}
	langs.of[Japanese] = &Stack{faces: []font.Face{main, noto, jp, sc, kr}, langs: langs}
	langs.of[Chinese] = &Stack{faces: []font.Face{main, noto, sc, jp, kr}, langs: langs}
	langs.of[Korean] = &Stack{faces: []font.Face{main, noto, kr, jp, sc}, langs: langs}
	if hint == Unknown {
		hint = Japanese
	}
	langs.of[Unknown] = langs.of[hint]
	return langs.of[hint]
}

// For is face for drawing text: Han characters take the forms of the language text's own
// characters tell (see Detect), else of the face's default. Faces other than Face's are returned
// as they are.
func For(face font.Face, text string) font.Face {
	s, ok := face.(*Stack)
	if !ok {
		return face
	}
	if lang := Detect(text); lang != Unknown {
		return s.langs.of[lang]
	}
	return face
}

// In is face with lang as the language of text whose own characters do not tell, such as one
// name of several that belong together; face itself for Unknown or faces other than Face's.
func In(face font.Face, lang Lang) font.Face {
	if s, ok := face.(*Stack); ok && lang != Unknown {
		return s.langs.of[lang]
	}
	return face
}

// Detect is the language text's own characters tell: Hangul is Korean, kana Japanese, and Han
// characters only Chinese uses, which the Japanese font lacks (such as 们, 这 or 东), Chinese.
// Pure Han shared by the languages, like 米津玄師, tells nothing.
func Detect(text string) Lang {
	han := false
	for _, r := range text {
		switch {
		case unicode.Is(unicode.Hangul, r):
			return Korean
		case unicode.In(r, unicode.Hiragana, unicode.Katakana):
			return Japanese
		case unicode.Is(unicode.Han, r):
			han = true
		}
	}
	if !han {
		return Unknown
	}
	var buf sfnt.Buffer
	for _, r := range text {
		if unicode.Is(unicode.Han, r) {
			if i, err := cjkMedium.jp.GlyphIndex(&buf, r); err == nil && i == 0 {
				return Chinese
			}
		}
	}
	return Unknown
}

// Hint is the language of the first of texts that tells one: for the text of one image, such as a
// card's title, artist and album, where one tells for the others.
func Hint(texts ...string) Lang {
	for _, t := range texts {
		if lang := Detect(t); lang != Unknown {
			return lang
		}
	}
	return Unknown
}

// stacks are one face's variants, one per language, sharing their faces.
type stacks struct {
	of [Korean + 1]*Stack
}

// Stack is a face that draws each character with the first of its faces that has it, Manrope
// first; one no face has is drawn by Manrope, as its missing glyph. Lines are measured with
// Manrope's metrics.
type Stack struct {
	faces  []font.Face
	langs  *stacks
	picked map[rune]int // which face draws each character seen so far
}

func (s *Stack) pick(r rune) font.Face {
	if i, ok := s.picked[r]; ok {
		return s.faces[i]
	}
	i := 0
	for k, f := range s.faces {
		if _, ok := f.GlyphAdvance(r); ok {
			i = k
			break
		}
	}
	if s.picked == nil {
		s.picked = map[rune]int{}
	}
	s.picked[r] = i
	return s.faces[i]
}

// Close implements font.Face. The faces are shared with the other languages' variants, which
// closing one closes too.
func (s *Stack) Close() error {
	for _, f := range s.faces {
		_ = f.Close()
	}
	return nil
}

// Glyph implements font.Face.
func (s *Stack) Glyph(dot fixed.Point26_6, r rune) (dr image.Rectangle, mask image.Image, maskp image.Point, advance fixed.Int26_6, ok bool) {
	return s.pick(r).Glyph(dot, r)
}

// GlyphBounds implements font.Face.
func (s *Stack) GlyphBounds(r rune) (bounds fixed.Rectangle26_6, advance fixed.Int26_6, ok bool) {
	return s.pick(r).GlyphBounds(r)
}

// GlyphAdvance implements font.Face.
func (s *Stack) GlyphAdvance(r rune) (advance fixed.Int26_6, ok bool) {
	return s.pick(r).GlyphAdvance(r)
}

// Kern implements font.Face: pairs drawn by two faces have no kerning between them.
func (s *Stack) Kern(r0, r1 rune) fixed.Int26_6 {
	f := s.pick(r0)
	if f != s.pick(r1) {
		return 0
	}
	return f.Kern(r0, r1)
}

// Metrics implements font.Face: Manrope's, so lines sit as they did.
func (s *Stack) Metrics() font.Metrics { return s.faces[0].Metrics() }
