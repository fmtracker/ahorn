// Package fonts is Manrope, the one typeface of every image ahorn draws, under the SIL Open Font
// License (OFL.txt), in three weights: medium for body text, semibold for names and small
// capitals, bold for titles and figures.
package fonts

import (
	_ "embed"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
)

var (
	//go:embed Manrope-Medium.ttf
	mediumTTF []byte
	//go:embed Manrope-SemiBold.ttf
	semiboldTTF []byte
	//go:embed Manrope-Bold.ttf
	boldTTF []byte

	Medium, SemiBold, Bold = parse(mediumTTF), parse(semiboldTTF), parse(boldTTF)
)

func parse(ttf []byte) *opentype.Font {
	f, err := opentype.Parse(ttf)
	if err != nil {
		panic(err) // embedded, so a broken font is a build mistake
	}
	return f
}

// Face is f at size pixels. Faces are not safe for concurrent use: each image needs its own.
func Face(f *opentype.Font, size float64) font.Face {
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		panic(err) // the embedded fonts always make faces
	}
	return face
}
