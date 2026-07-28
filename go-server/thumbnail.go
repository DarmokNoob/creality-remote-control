package main

import (
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const (
	thumbOffset = 27009 // Thumbnail1 (290x290)
	thumbWidth  = 290
	thumbHeight = 290
)

func decodeThumbnail(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	rawSize := thumbWidth * thumbHeight * 2
	raw := make([]byte, rawSize)

	_, err = f.Seek(int64(thumbOffset), 0)
	if err != nil {
		return nil, err
	}
	_, err = io.ReadFull(f, raw)
	if err != nil {
		return nil, err
	}

	// Tint color target (light blue, #4697bd)
	const tintR, tintG, tintB = 0x46, 0x97, 0xbd

	// First pass: decode RGB565 and extract blue channel intensities
	blueVals := make([]uint8, thumbWidth*thumbHeight)
	idx := 0
	minBlue, maxBlue := uint8(255), uint8(0)
	for i := 0; i < thumbWidth*thumbHeight; i++ {
		hi := raw[idx]
		lo := raw[idx+1]
		val := uint16(hi)<<8 | uint16(lo)
		b := uint8(val&0x1F) << 3
		blueVals[i] = b
		if b < minBlue {
			minBlue = b
		}
		if b > maxBlue {
			maxBlue = b
		}
		idx += 2
	}

	// Avoid divide-by-zero if the image is a flat color
	rangeVal := float64(maxBlue) - float64(minBlue)
	if rangeVal < 1 {
		rangeVal = 1
	}

	img := image.NewRGBA(image.Rect(0, 0, thumbWidth, thumbHeight))
	i := 0
	for y := 0; y < thumbHeight; y++ {
		for x := 0; x < thumbWidth; x++ {
			// Normalize blue value to 0.0-1.0 range
			norm := (float64(blueVals[i]) - float64(minBlue)) / rangeVal
			if norm < 0 {
				norm = 0
			}
			if norm > 1 {
				norm = 1
			}

			// Map normalized intensity onto tint color (black -> tint)
			r := uint8(norm * tintR)
			g := uint8(norm * tintG)
			bl := uint8(norm * tintB)

			img.Set(x, y, color.RGBA{r, g, bl, 255})
			i++
		}
	}

	return img, nil
}

func handleThumbnail(w http.ResponseWriter, r *http.Request) {
	filename := r.URL.Query().Get("filename")
	if filename == "" || strings.Contains(filename, "/") || strings.Contains(filename, "..") {
		writeJSONError(w, 400, "invalid filename")
		return
	}

	fullPath := filepath.Join(internalPath, filename)
	img, err := decodeThumbnail(fullPath)
	if err != nil {
		writeJSONError(w, 500, "failed to decode thumbnail: "+err.Error())
		return
	}

	w.Header().Set("Content-Type", "image/png")
	png.Encode(w, img)
}
