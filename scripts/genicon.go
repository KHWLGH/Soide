//go:build ignore

package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"log"
	"math"
	"os"
	"path/filepath"
)

const embedIconSize = 256

var winIconSizes = []int{16, 24, 32, 48, 64, 128, 256}

func loadNRGBA(path string) (*image.NRGBA, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	src, _, err := image.Decode(f)
	if err != nil {
		return nil, err
	}
	b := src.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	return dst, nil
}

// resizePremul downsamples img to dstSize x dstSize using premultiplied alpha box averaging
// so transparent rounded edges stay crisp without dark fringes.
func resizePremul(img *image.NRGBA, dstSize int) *image.NRGBA {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w == dstSize && h == dstSize {
		out := image.NewNRGBA(image.Rect(0, 0, dstSize, dstSize))
		copy(out.Pix, img.Pix)
		return out
	}
	dst := image.NewNRGBA(image.Rect(0, 0, dstSize, dstSize))
	sx, sy := float64(w)/float64(dstSize), float64(h)/float64(dstSize)

	for y := 0; y < dstSize; y++ {
		y0 := int(float64(y) * sy)
		y1 := max(int(float64(y+1)*sy), y0+1)
		for x := 0; x < dstSize; x++ {
			x0 := int(float64(x) * sx)
			x1 := max(int(float64(x+1)*sx), x0+1)
			var pr, pg, pb, pa, count float64
			for yy := y0; yy < y1 && yy < h; yy++ {
				for xx := x0; xx < x1 && xx < w; xx++ {
					c := img.NRGBAAt(xx, yy)
					a := float64(c.A)
					pr += float64(c.R) * a
					pg += float64(c.G) * a
					pb += float64(c.B) * a
					pa += a
					count++
				}
			}
			if pa <= 0 || count <= 0 {
				continue
			}
			dst.SetNRGBA(x, y, color.NRGBA{
				R: uint8(math.Min(255, pr/pa+0.5)),
				G: uint8(math.Min(255, pg/pa+0.5)),
				B: uint8(math.Min(255, pb/pa+0.5)),
				A: uint8(math.Min(255, pa/count+0.5)),
			})
		}
	}
	return dst
}

// encodeDIB32 encodes an NRGBA icon frame as a 32-bit bottom-up BGRA BITMAPINFOHEADER + AND mask
// for maximum compatibility across Windows Explorer, Taskbar, and rc.exe at small sizes.
func encodeDIB32(img *image.NRGBA) []byte {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	andStride := ((w + 31) / 32) * 4
	xorSize := w * h * 4
	andSize := andStride * h

	var buf bytes.Buffer
	buf.Grow(40 + xorSize + andSize)
	_ = binary.Write(&buf, binary.LittleEndian, struct {
		Size          uint32
		Width         int32
		Height        int32
		Planes        uint16
		BitCount      uint16
		Compression   uint32
		SizeImage     uint32
		XPelsPerMeter int32
		YPelsPerMeter int32
		ClrUsed       uint32
		ClrImportant  uint32
	}{
		Size:      40,
		Width:     int32(w),
		Height:    int32(h * 2), // ICO DIB height includes both XOR and AND masks
		Planes:    1,
		BitCount:  32,
		SizeImage: uint32(xorSize + andSize),
	})

	// XOR bitmap: bottom-up BGRA
	for y := h - 1; y >= 0; y-- {
		for x := 0; x < w; x++ {
			c := img.NRGBAAt(x, y)
			buf.Write([]byte{c.B, c.G, c.R, c.A})
		}
	}

	// AND mask: bottom-up 1-bit transparency fallback (1 = transparent where alpha == 0)
	row := make([]byte, andStride)
	for y := h - 1; y >= 0; y-- {
		clear(row)
		for x := 0; x < w; x++ {
			if img.NRGBAAt(x, y).A == 0 {
				row[x/8] |= 0x80 >> uint(x%8)
			}
		}
		buf.Write(row)
	}
	return buf.Bytes()
}

func buildICO(master *image.NRGBA) ([]byte, error) {
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	frames := make([][]byte, len(winIconSizes))
	for i, s := range winIconSizes {
		resized := resizePremul(master, s)
		if s <= 64 {
			frames[i] = encodeDIB32(resized)
			continue
		}
		var buf bytes.Buffer
		if err := enc.Encode(&buf, resized); err != nil {
			return nil, err
		}
		frames[i] = buf.Bytes()
	}

	var out bytes.Buffer
	_ = binary.Write(&out, binary.LittleEndian, [3]uint16{0, 1, uint16(len(winIconSizes))})
	offset := 6 + 16*len(winIconSizes)
	for i, s := range winIconSizes {
		dim := byte(s)
		if s >= 256 {
			dim = 0
		}
		out.Write([]byte{dim, dim, 0, 0})
		_ = binary.Write(&out, binary.LittleEndian, [2]uint16{1, 32})
		_ = binary.Write(&out, binary.LittleEndian, [2]uint32{uint32(len(frames[i])), uint32(offset)})
		offset += len(frames[i])
	}
	for _, p := range frames {
		out.Write(p)
	}
	return out.Bytes(), nil
}

func main() {
	srcFlag := flag.String("src", "", "Optional high-resolution PNG source icon; when provided, updates resources/icon.png as well")
	flag.Parse()

	pngPath := filepath.Join("resources", "icon.png")
	srcPath := pngPath
	if *srcFlag != "" {
		srcPath = *srcFlag
	}

	master, err := loadNRGBA(srcPath)
	if err != nil {
		log.Fatalf("load source icon %s: %v", srcPath, err)
	}

	if *srcFlag != "" {
		if err := os.MkdirAll(filepath.Dir(pngPath), 0o755); err != nil {
			log.Fatal(err)
		}
		var pngBuf bytes.Buffer
		enc := png.Encoder{CompressionLevel: png.BestCompression}
		if err := enc.Encode(&pngBuf, resizePremul(master, embedIconSize)); err != nil {
			log.Fatal(err)
		}
		if err := os.WriteFile(pngPath, pngBuf.Bytes(), 0o644); err != nil {
			log.Fatal(err)
		}
		log.Printf("Updated %s (%dx%d, %d bytes)", pngPath, embedIconSize, embedIconSize, pngBuf.Len())
	}

	icoBytes, err := buildICO(master)
	if err != nil {
		log.Fatal(err)
	}
	icoPath := filepath.Join("cmd", "soide", "soide.ico")
	if err := os.WriteFile(icoPath, icoBytes, 0o644); err != nil {
		log.Fatal(err)
	}
	log.Printf("Generated %s (%d sizes, %d bytes)", icoPath, len(winIconSizes), len(icoBytes))
}
