package fonts

import (
	"bytes"
	"image"
	"testing"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// Every weight has a glyph for the text of the scripts ahorn meets.
func TestScriptsAreCovered(t *testing.T) {
	samples := map[string]string{
		"latin":                       "Ça ira, über Straße, ñandú",
		"russian, ukrainian, serbian": "Живая ёЁ ЇїІіЄєҐґ ЂђЉљ",
		"kazakh, tatar, bashkir":      "ӘәҒғҚқҢңӨөҰұҮүҺһ ҘҙҪҫӐӑ",
		"greek, vietnamese":           "Ωμέγα ệữỹ",
		"japanese":                    "うっせぇわ 残酷な天使のテーゼ 米津玄師",
		"chinese":                     "周杰倫 七里香 我们的歌 东方",
		"korean":                      "방탄소년단 아이유 한국어",
	}
	for name, f := range map[string]*opentype.Font{"medium": Medium, "semibold": SemiBold, "bold": Bold} {
		face := Face(f, 20)
		for script, s := range samples {
			for _, r := range s {
				if r == ' ' || r == ',' {
					continue
				}
				if _, ok := face.GlyphAdvance(r); !ok {
					t.Errorf("%s has no glyph for %q (%s)", name, r, script)
				}
			}
		}
	}
}

func TestStack(t *testing.T) {
	face := Face(Medium, 20).(*Stack)
	manrope := newFace(Medium, 20)
	// Latin is Manrope's, kerning included.
	for _, r := range "AVa" {
		want, _ := manrope.GlyphAdvance(r)
		if got, _ := face.GlyphAdvance(r); got != want {
			t.Errorf("%q advance %v, Manrope's %v", r, got, want)
		}
	}
	if face.Kern('A', 'V') != manrope.Kern('A', 'V') {
		t.Error("Manrope's kerning is lost")
	}
	if face.Kern('A', 'あ') != 0 {
		t.Error("a pair drawn by two fonts is kerned")
	}
	if face.Metrics() != manrope.Metrics() {
		t.Error("lines are not measured with Manrope's metrics")
	}
	if font.MeasureString(face, "Ado — うっせぇわ") <= font.MeasureString(face, "Ado — ") {
		t.Error("Japanese text takes no room")
	}
	// A character no font has is Manrope's missing glyph, not a panic.
	if _, ok := face.GlyphAdvance('\U0001F6F8'); ok {
		t.Error("a flying saucer has a glyph")
	}
}

func TestDetect(t *testing.T) {
	for text, want := range map[string]Lang{
		"Ado":                 Unknown,
		"米津玄師":                Unknown, // pure Han the languages share: the hint decides
		"周杰倫":                 Unknown,
		"うっせぇわ":               Japanese,
		"宇多田ヒカル":              Japanese,
		"我们的歌":                Chinese, // 们 is only Chinese
		"东方红":                 Chinese,
		"방탄소년단":               Korean,
		"BTS (방탄소년단) 直":       Korean,
		"Кино — Группа крови": Unknown,
	} {
		if got := Detect(text); got != want {
			t.Errorf("Detect(%q) = %v, want %v", text, got, want)
		}
	}
	if Hint("Ado", "米津玄師", "感電 (でんき)", "我们") != Japanese {
		t.Error("Hint did not take the first text that tells")
	}
	if Hint("Ado", "米津玄師") != Unknown {
		t.Error("Hint told a language nothing tells")
	}
	for code, want := range map[string]Lang{"JP": Japanese, "jp": Japanese, "CN": Chinese, "TW": Chinese, "HK": Chinese, "KR": Korean, "FR": Unknown, "": Unknown} {
		if got := LangOfCountry(code); got != want {
			t.Errorf("LangOfCountry(%q) = %v, want %v", code, got, want)
		}
	}
}

// glyph is how face draws r, for telling Japanese, Chinese and Korean forms apart.
func glyph(t *testing.T, face font.Face, r rune) []byte {
	t.Helper()
	_, mask, mp, _, ok := face.Glyph(fixed.P(0, 48), r)
	if !ok {
		t.Fatalf("no glyph for %q", r)
	}
	a := mask.(*image.Alpha)
	return bytes.Clone(a.Pix[a.PixOffset(mp.X, mp.Y):])
}

// Han characters take the forms of the language the text tells, else of the face's hint, else
// Japanese ones.
func TestHanForms(t *testing.T) {
	ja, zh := FaceIn(Medium, 48, Japanese), FaceIn(Medium, 48, Chinese)
	// 直 is drawn differently in Japan and China.
	if bytes.Equal(glyph(t, ja, '直'), glyph(t, zh, '直')) {
		t.Fatal("直 looks the same in Japanese and Chinese")
	}
	// A pure-kanji name follows the hint: Japanese by default, Chinese for a Chinese artist.
	if !bytes.Equal(glyph(t, For(Face(Medium, 48), "直人"), '直'), glyph(t, ja, '直')) {
		t.Error("pure Han without a hint did not take the Japanese forms")
	}
	if !bytes.Equal(glyph(t, For(zh, "直人"), '直'), glyph(t, zh, '直')) {
		t.Error("pure Han with a Chinese hint did not take the Chinese forms")
	}
	// What the text tells wins over the hint.
	if !bytes.Equal(glyph(t, For(zh, "直すこと"), '直'), glyph(t, ja, '直')) {
		t.Error("Japanese text under a Chinese hint did not take the Japanese forms")
	}
	if !bytes.Equal(glyph(t, For(ja, "我们直"), '直'), glyph(t, zh, '直')) {
		t.Error("Chinese text under a Japanese hint did not take the Chinese forms")
	}
	ko := For(ja, "직 直")
	if ko == ja || ko == For(ja, "直すこと") || ko == For(ja, "我们直") {
		t.Error("Korean text did not take the Korean fonts first")
	}
	if For(newFace(Medium, 20), "直すこと") == nil {
		t.Error("a plain face was lost")
	}
}
