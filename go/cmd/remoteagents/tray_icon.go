package main

type rgb struct{ r, g, b uint8 }

var (
	colGray   = rgb{140, 140, 140}
	colGreen  = rgb{46, 160, 67}
	colRed    = rgb{220, 53, 69}
	colYellow = rgb{230, 170, 20}
)

const iconSize = 32

// trayColor — цвет значка по имени из core.TrayStatus.
func trayColor(name string) rgb {
	switch name {
	case "green":
		return colGreen
	case "yellow":
		return colYellow
	case "red":
		return colRed
	}
	return colGray
}

// iconRGBA рисует значок 32x32 (RGBA, сверху вниз): цветной круг с тёмным ободком; при тревоге — белая метка в правом нижнем углу.
func iconRGBA(c rgb, alert bool) []byte {
	const n = iconSize
	pix := make([]byte, n*n*4)
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			dx, dy := float64(x)+0.5-n/2, float64(y)+0.5-n/2
			d := dx*dx + dy*dy
			var r, g, b, a uint8
			switch {
			case d <= 12*12:
				r, g, b, a = c.r, c.g, c.b, 255
			case d <= 15*15:
				r, g, b, a = 40, 40, 40, 255
			}
			if alert {
				bx, by := float64(x)+0.5-25, float64(y)+0.5-25
				switch bd := bx*bx + by*by; {
				case bd <= 4*4:
					r, g, b, a = 255, 255, 255, 255
				case bd <= 6*6:
					r, g, b, a = 40, 40, 40, 255
				}
			}
			o := (y*n + x) * 4
			pix[o], pix[o+1], pix[o+2], pix[o+3] = r, g, b, a
		}
	}
	return pix
}
