// Command genicon draws the Keepload icon in every size the project needs.
package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/image/draw"
)

// sdf helpers: negative inside.
func roundRect(x, y, cx, cy, hw, hh, r float64) float64 {
	dx := math.Abs(x-cx) - (hw - r)
	dy := math.Abs(y-cy) - (hh - r)
	ox, oy := math.Max(dx, 0), math.Max(dy, 0)
	return math.Hypot(ox, oy) + math.Min(math.Max(dx, dy), 0) - r
}

func segment(x, y, ax, ay, bx, by float64) float64 {
	px, py := x-ax, y-ay
	vx, vy := bx-ax, by-ay
	t := math.Max(0, math.Min(1, (px*vx+py*vy)/(vx*vx+vy*vy)))
	return math.Hypot(px-vx*t, py-vy*t)
}

func cover(d, aa float64) float64 { return math.Max(0, math.Min(1, 0.5-d/aa)) }

func blend(dst color.NRGBA, c color.NRGBA, a float64) color.NRGBA {
	if a <= 0 {
		return dst
	}
	sa := a * float64(c.A) / 255
	da := float64(dst.A) / 255
	oa := sa + da*(1-sa)
	if oa == 0 {
		return color.NRGBA{}
	}
	mix := func(s, d uint8) uint8 {
		return uint8((float64(s)*sa + float64(d)*da*(1-sa)) / oa)
	}
	return color.NRGBA{mix(c.R, dst.R), mix(c.G, dst.G), mix(c.B, dst.B), uint8(oa * 255)}
}

// draw renders the icon at size n (unit coordinates 0..1).
func render(n int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, n, n))
	s := float64(n)
	aa := 1.0 / s * 1.2
	white := color.NRGBA{255, 255, 255, 255}
	for py := range n {
		for px := range n {
			x, y := (float64(px)+0.5)/s, (float64(py)+0.5)/s
			var c color.NRGBA
			// background: rounded square, blue gradient
			bg := roundRect(x, y, 0.5, 0.5, 0.47, 0.47, 0.22)
			t := (x + y) / 2
			blue := color.NRGBA{uint8(59 - 30*t), uint8(130 - 60*t), uint8(246 - 20*t), 255}
			c = blend(c, blue, cover(bg, aa))
			// arrow shaft and head (thick strokes, round caps)
			w := 0.055
			if n <= 24 {
				w = 0.075
			}
			arrow := math.Min(segment(x, y, 0.5, 0.20, 0.5, 0.60), math.Min(
				segment(x, y, 0.5, 0.62, 0.31, 0.43), segment(x, y, 0.5, 0.62, 0.69, 0.43)))
			c = blend(c, white, cover(arrow-w, aa))
			// tray line under the arrow
			tray := segment(x, y, 0.27, 0.78, 0.73, 0.78)
			c = blend(c, white, cover(tray-w, aa))
			img.SetNRGBA(px, py, c)
		}
	}
	return img
}

func pngBytes(img image.Image) []byte {
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

// dib encodes a 32-bit icon image (BITMAPINFOHEADER + bottom-up BGRA + AND mask).
func dib(img *image.NRGBA) []byte {
	n := img.Bounds().Dx()
	var b bytes.Buffer
	maskRow := ((n + 31) / 32) * 4
	hdr := struct {
		Size                   uint32
		Width, Height          int32
		Planes, BitCount       uint16
		Compression, SizeImage uint32
		XPels, YPels           int32
		ClrUsed, ClrImportant  uint32
	}{40, int32(n), int32(n * 2), 1, 32, 0, uint32(n*n*4 + maskRow*n), 0, 0, 0, 0}
	_ = binary.Write(&b, binary.LittleEndian, hdr)
	for y := n - 1; y >= 0; y-- {
		for x := range n {
			c := img.NRGBAAt(x, y)
			b.Write([]byte{c.B, c.G, c.R, c.A})
		}
	}
	b.Write(make([]byte, maskRow*n))
	return b.Bytes()
}

// main writes every icon the project uses. Run it from the repository root:
//
//	go run ./tools/genicon
func main() {
	big := render(1024)
	scaled := func(sz int) *image.NRGBA {
		if sz <= 32 {
			return render(sz) // draw small sizes directly so strokes stay crisp
		}
		img := image.NewNRGBA(image.Rect(0, 0, sz, sz))
		draw.CatmullRom.Scale(img, img.Bounds(), big, big.Bounds(), draw.Src, nil)
		return img
	}
	root := "."
	if len(os.Args) > 1 {
		root = os.Args[1] // write under another folder, then copy
	}
	write := func(path string, data []byte) {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			panic(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			panic(err)
		}
	}

	// Windows icon: small sizes as bitmaps, 256 as PNG.
	sizes := []int{16, 20, 24, 32, 40, 48, 64, 256}
	var images [][]byte
	for _, sz := range sizes {
		if sz == 256 {
			images = append(images, pngBytes(scaled(sz)))
		} else {
			images = append(images, dib(scaled(sz)))
		}
	}
	var ico bytes.Buffer
	_ = binary.Write(&ico, binary.LittleEndian, []uint16{0, 1, uint16(len(sizes))})
	offset := 6 + 16*len(sizes)
	for i, sz := range sizes {
		dim := byte(sz)
		if sz >= 256 {
			dim = 0
		}
		ico.Write([]byte{dim, dim, 0, 0})
		_ = binary.Write(&ico, binary.LittleEndian, []uint16{1, 32})
		_ = binary.Write(&ico, binary.LittleEndian, []uint32{uint32(len(images[i])), uint32(offset)})
		offset += len(images[i])
	}
	for _, im := range images {
		ico.Write(im)
	}
	write(filepath.Join("internal", "desktop", "keepload.ico"), ico.Bytes())
	write(filepath.Join("internal", "server", "web", "icon.png"), pngBytes(scaled(256)))
	write(filepath.Join("docs", "icon.png"), pngBytes(scaled(512)))
	for _, sz := range []int{16, 32, 48, 128} {
		write(filepath.Join("extension", "icons", "icon"+strconv.Itoa(sz)+".png"), pngBytes(scaled(sz)))
	}
}
