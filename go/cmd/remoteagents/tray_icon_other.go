//go:build !windows

package main

import (
	"bytes"
	"image"
	"image/png"
)

// icon — значок в PNG (Linux/macOS).
func icon(c rgb, alert bool) []byte {
	img := &image.NRGBA{Pix: iconRGBA(c, alert), Stride: iconSize * 4, Rect: image.Rect(0, 0, iconSize, iconSize)}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}
