package cmd

import (
	"bytes"
	_ "embed"
	"image"
	"image/png"
)

// The desktop app icon is generated from desktop/assets/icon.svg by
// scripts/generate-icons.ps1, which also copies the two payloads below into
// cmd/assets. Embedding the rendered bytes (instead of drawing a glyph at
// runtime) keeps the tray icon, the .exe resource icon and the web favicon
// visually identical — the old programmatic 64×64 "i" had already drifted
// away from the desktop UI's branding.

// appIconICO is the multi-size (256/128/64/48/32/24/16) Windows icon used by
// the systray backend, which writes it to a temp file and LoadImage()s it.
//
//go:embed assets/icode.ico
var appIconICO []byte

// appIconPNG is the 256×256 PNG used by the macOS / Linux systray backends,
// which expect PNG rather than ICO.
//
//go:embed assets/icode-icon-256.png
var appIconPNG []byte

// appIconSize is the pixel size of appIconPNG. The ICO stores 256 as 0 in its
// bWidth/bHeight fields, so callers building a container by hand need this.
const appIconSize = 256

// appIconImage decodes the embedded PNG. Callers that only need bytes (the
// systray backends) use appIconPNG / appIconICO directly; this helper exists
// for validation and for any future resize path.
func appIconImage() (image.Image, error) {
	return png.Decode(bytes.NewReader(appIconPNG))
}
