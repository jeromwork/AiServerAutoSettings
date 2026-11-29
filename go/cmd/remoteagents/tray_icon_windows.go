//go:build windows

package main

import "encoding/binary"

// icon строит ICO 32x32 (32 бита BGRA, без PNG — LoadImage понимает всегда).
func icon(c rgb, alert bool) []byte {
	const n = iconSize
	rgba := iconRGBA(c, alert)
	pix := make([]byte, n*n*4)
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			s := (y*n + x) * 4
			o := ((n-1-y)*n + x) * 4 // BMP хранится снизу вверх
			pix[o], pix[o+1], pix[o+2], pix[o+3] = rgba[s+2], rgba[s+1], rgba[s], rgba[s+3]
		}
	}
	mask := make([]byte, n*4) // AND-маска: нули (альфа из пикселей)
	var out []byte
	le := binary.LittleEndian
	out = le.AppendUint16(out, 0) // reserved
	out = le.AppendUint16(out, 1) // ICO
	out = le.AppendUint16(out, 1) // images
	out = append(out, n, n, 0, 0)
	out = le.AppendUint16(out, 1)  // planes
	out = le.AppendUint16(out, 32) // bpp
	out = le.AppendUint32(out, uint32(40+len(pix)+len(mask)))
	out = le.AppendUint32(out, 22)
	out = le.AppendUint32(out, 40) // BITMAPINFOHEADER
	out = le.AppendUint32(out, n)
	out = le.AppendUint32(out, 2*n)
	out = le.AppendUint16(out, 1)
	out = le.AppendUint16(out, 32)
	out = append(out, make([]byte, 24)...)
	out = append(out, pix...)
	return append(out, mask...)
}
