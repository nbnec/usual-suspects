package theme

import (
	"embed"
	"strings"

	"gioui.org/font"
	"gioui.org/font/opentype"
	"gioui.org/text"
)

//go:embed fonts/*.ttf
var fontFiles embed.FS

// Family is a font family setting.
type Family string

const (
	PlexSans Family = "IBM Plex Sans" // the default
	NotoSans Family = "Noto Sans"
	Roboto   Family = "Roboto"
	System   Family = "System"
)

// Weight is a text weight setting.
type Weight string

const (
	Regular Weight = "Regular"
	Light   Weight = "Light"
)

// families maps each family to its Regular, Light and mono files. System has no Light (Segoe UI Light's digits are
// proportional) and keeps Plex Sans as the fallback for scripts and symbols the system font lacks.
var families = map[Family][3]string{
	PlexSans: {"IBMPlexSans-Regular.ttf", "IBMPlexSans-Light.ttf", "IBMPlexMono-Regular.ttf"},
	NotoSans: {"NotoSans-Regular.ttf", "NotoSans-Light.ttf", "CascadiaMono-Regular.ttf"},
	Roboto:   {"Roboto-Regular.ttf", "Roboto-Light.ttf", "RobotoMono-Regular.ttf"},
	System:   {"IBMPlexSans-Regular.ttf", "", "CascadiaMono-Regular.ttf"},
}

// systemFace is the generic CSS family that resolves to the OS UI font (Segoe UI on Windows). The System shaper loads
// Plex Sans too, and a collection's typefaces become the default for face "" (gioui.org/text/gotext.go:259-262), so
// System names this family; fontscan then tries the system font first and the bundled face only for missing runes.
const systemFace = "system-ui"

// name names a bundled file by its own stem, so it never matches an installed copy of the same family and each
// weight is its own typeface (the files' name tables are not trusted: Roboto-Light.ttf calls itself "Roboto Regular").
func name(file string) string { return "Usual Suspects " + strings.TrimSuffix(file, ".ttf") }

// typeface is the bundled file, then the OS UI font: fontscan offers system substitutes only for a generic family, so
// without it a symbol the file lacks (⚙) finds no system font.
func typeface(file string) font.Typeface { return font.Typeface(name(file) + ", " + systemFace) }

// Shaper builds a text shaper that loads only family f, and returns the typeface to set as th.Face.
// System fonts stay loaded as the fallback for symbols and other scripts, reached through that typeface: always set
// th.Face (or a label's Font.Typeface) to it, since an empty Typeface loses the symbol fallback.
func Shaper(f Family, w Weight) (sh *text.Shaper, face font.Typeface) { return shaper(f, w, nil) }

// shaper is Shaper; tests pass withFaces to replace the system fonts.
func shaper(f Family, w Weight, withFaces []text.FontFace) (*text.Shaper, font.Typeface) {
	files, ok := families[f]
	if !ok { // a hand-edited setting
		f, files = PlexSans, families[PlexSans]
	}
	sans, weight := files[0], font.Normal
	if w == Light && f != System {
		sans, weight = files[1], font.Light
	}
	coll := []text.FontFace{load(sans, weight), load(files[2], font.Normal)}
	opts := []text.ShaperOption{text.WithCollection(coll)}
	if withFaces != nil {
		opts = []text.ShaperOption{text.NoSystemFonts(), text.WithCollection(append(withFaces, coll...))}
	}
	face := typeface(sans)
	if f == System {
		face = systemFace
	}
	return text.NewShaper(opts...), face
}

// MonoTypeface is family f's monospace typeface, for command lines and numbers. It resolves only in a shaper built
// by Shaper for the same family f.
func MonoTypeface(f Family) font.Typeface {
	files, ok := families[f]
	if !ok {
		files = families[PlexSans]
	}
	return typeface(files[2])
}

func load(file string, w font.Weight) text.FontFace {
	b, err := fontFiles.ReadFile("fonts/" + file)
	if err != nil {
		panic(err) // embedded: only a build defect gets here
	}
	face, err := opentype.Parse(b)
	if err != nil {
		panic(err)
	}
	return text.FontFace{Font: font.Font{Typeface: font.Typeface(name(file)), Weight: w}, Face: face}
}
