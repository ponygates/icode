package cmd

import (
	"encoding/binary"
	"image"
	"testing"
)

// The icon assets are generated from desktop/assets/icon.svg by
// scripts/generate-icons.ps1. A silently broken embed (wrong file, truncated
// PNG, an ICO whose directory points past the buffer) would only show up as a
// blank tray icon at runtime, so validate the bytes here instead.

func TestEmbeddedIconPNG(t *testing.T) {
	if len(appIconPNG) == 0 {
		t.Fatal("appIconPNG is empty — cmd/assets/icode-icon-256.png is missing from the embed")
	}
	img, err := appIconImage()
	if err != nil {
		t.Fatalf("decode embedded icon: %v", err)
	}
	b := img.Bounds()
	if b.Dx() != appIconSize || b.Dy() != appIconSize {
		t.Fatalf("icon size = %dx%d, want %dx%d", b.Dx(), b.Dy(), appIconSize, appIconSize)
	}

	// The tray renders on whatever is behind it, so the icon must keep a
	// transparent surround. A fully opaque bitmap shows as a black square.
	transparent := 0
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a == 0 {
				transparent++
			}
		}
	}
	if transparent == 0 {
		t.Error("embedded icon has no transparent pixels; the tray would show a solid square")
	}
}

func TestEmbeddedIconICO(t *testing.T) {
	if len(appIconICO) < 6 {
		t.Fatalf("appIconICO too short (%d bytes) — cmd/assets/icode.ico missing from the embed", len(appIconICO))
	}
	if got := binary.LittleEndian.Uint16(appIconICO[0:2]); got != 0 {
		t.Errorf("ICONDIR reserved = %d, want 0", got)
	}
	if got := binary.LittleEndian.Uint16(appIconICO[2:4]); got != 1 {
		t.Errorf("ICONDIR type = %d, want 1 (icon)", got)
	}
	count := int(binary.LittleEndian.Uint16(appIconICO[4:6]))
	if count < 1 {
		t.Fatalf("ICONDIR count = %d, want at least 1 entry", count)
	}
	if want := 6 + count*16; len(appIconICO) < want {
		t.Fatalf("ICONDIR declares %d entries but file is %d bytes (need >= %d)", count, len(appIconICO), want)
	}
	for i := 0; i < count; i++ {
		e := appIconICO[6+i*16 : 6+(i+1)*16]
		size := binary.LittleEndian.Uint32(e[8:12])
		off := binary.LittleEndian.Uint32(e[12:16])
		if uint64(off)+uint64(size) > uint64(len(appIconICO)) {
			t.Errorf("entry %d (w=%d h=%d) spans [%d,%d) beyond the %d-byte file",
				i, e[0], e[1], off, uint64(off)+uint64(size), len(appIconICO))
		}
		if size == 0 {
			t.Errorf("entry %d has a zero-length image", i)
		}
	}
}

// appIconImage must stay a plain decode helper — guard the type assertion the
// rest of the code would rely on if a resize path is ever added.
var _ func() (image.Image, error) = appIconImage
