// Package icon draws the app icon with no external tools or artwork: a rounded dark square with a
// gradient ring and a bright dot (a "beacon"), and encodes it as PNG, .icns and .ico.
package icon

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"

	xdraw "golang.org/x/image/draw"
)

func lerp(a, b, t float64) float64 { return a + (b-a)*t }

func sstep(e0, e1, x float64) float64 {
	t := math.Min(1, math.Max(0, (x-e0)/(e1-e0)))
	return t * t * (3 - 2*t)
}

// Draw returns the 1024 px icon.
func Draw() *image.NRGBA {
	const n = 1024
	img := image.NewNRGBA(image.Rect(0, 0, n, n))
	c := float64(n-1) / 2
	a := [3]float64{124, 140, 255}
	b := [3]float64{180, 140, 255}
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			dx, dy := math.Abs(float64(x)-c)/(n*0.46), math.Abs(float64(y)-c)/(n*0.46)
			sq := math.Pow(math.Pow(dx, 5)+math.Pow(dy, 5), 1.0/5)
			mask := 1 - sstep(0.985, 1.0, sq)
			d := math.Hypot(float64(x)-c, float64(y)-c)
			ring := 1 - math.Min(1, math.Abs(d-n*0.27)/(n*0.045))
			dot := 1 - sstep(n*0.085, n*0.095, d)
			glow := math.Exp(-math.Pow((d-n*0.27)/(n*0.12), 2)) * 0.35
			t := float64(x+y) / (2 * n)
			bg := [3]float64{lerp(26, 38, t), lerp(28, 32, t), lerp(40, 66, t)}
			k := math.Min(1, math.Max(0, ring)*0.95+glow)
			var px [3]float64
			for i := range px {
				px[i] = lerp(lerp(bg[i], lerp(a[i], b[i], t), k), 255, dot)
			}
			img.SetNRGBA(x, y, color.NRGBA{uint8(px[0]), uint8(px[1]), uint8(px[2]), uint8(math.Round(255 * mask))})
		}
	}
	return img
}

// PNG encodes src scaled to size × size.
func PNG(src image.Image, size int) []byte {
	dst := image.NewNRGBA(image.Rect(0, 0, size, size))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
	var buf bytes.Buffer
	png.Encode(&buf, dst)
	return buf.Bytes()
}

// ICNS builds an .icns from PNG entries (every modern macOS reads PNG-in-icns).
func ICNS(src image.Image) []byte {
	types := []struct {
		t    string
		size int
	}{{"icp4", 16}, {"icp5", 32}, {"icp6", 64}, {"ic07", 128}, {"ic08", 256}, {"ic09", 512}, {"ic10", 1024}}
	var body bytes.Buffer
	for _, e := range types {
		p := PNG(src, e.size)
		body.WriteString(e.t)
		binary.Write(&body, binary.BigEndian, uint32(len(p)+8))
		body.Write(p)
	}
	var out bytes.Buffer
	out.WriteString("icns")
	binary.Write(&out, binary.BigEndian, uint32(body.Len()+8))
	out.Write(body.Bytes())
	return out.Bytes()
}

// ICO builds a Windows .ico from PNG entries (Vista and later read PNG-in-ico).
func ICO(src image.Image) []byte {
	sizes := []int{16, 24, 32, 48, 64, 128, 256}
	var dir, data bytes.Buffer
	binary.Write(&dir, binary.LittleEndian, [3]uint16{0, 1, uint16(len(sizes))})
	off := 6 + 16*len(sizes)
	for _, s := range sizes {
		p := PNG(src, s)
		w := byte(s)
		if s == 256 {
			w = 0
		}
		dir.Write([]byte{w, w, 0, 0})
		binary.Write(&dir, binary.LittleEndian, [2]uint16{1, 32})
		binary.Write(&dir, binary.LittleEndian, [2]uint32{uint32(len(p)), uint32(off)})
		off += len(p)
		data.Write(p)
	}
	return append(dir.Bytes(), data.Bytes()...)
}
