package main

// Свои экраны: картинка или анимация 25x16 под часами. Картинку рисует панель Bridge
// (редактор на вкладке «Экран») и кладёт в screen.json вместе с часами:
//
//	"picture":{"frames":[{"ms":100,"px":"<base64 400 байт яркости, строки сверху вниз>"}]}
//
// Часы рисуются поверх: из двух точек горит та, что ярче, поэтому время всегда читается.
// Часы можно сдвинуть (clock.dx, clock.dy) или спрятать (clock.hide).

import (
	"encoding/base64"
	"fmt"
)

const (
	pictureFramesMax = 400
	pictureMinMS     = 20
	pictureMaxMS     = 60000
)

type pictureFrameFile struct {
	MS int    `json:"ms"`
	Px string `json:"px"`
}

type pictureFile struct {
	Frames []pictureFrameFile `json:"frames"`
}

// Picture — кадры картинки и сколько каждый держится на экране.
type Picture struct {
	frames []Frame
	ms     []int
	total  int // мс на весь круг
}

// picture разбирает картинку из файла. Битая картинка не применяется: экран будет без неё.
func (pf *pictureFile) picture() (*Picture, error) {
	if pf == nil || len(pf.Frames) == 0 {
		return nil, nil
	}
	if len(pf.Frames) > pictureFramesMax {
		return nil, fmt.Errorf("картинка: %d кадров, можно до %d", len(pf.Frames), pictureFramesMax)
	}
	p := &Picture{}
	for i, f := range pf.Frames {
		px, err := base64.StdEncoding.DecodeString(f.Px)
		if err != nil || len(px) != screenW*screenH {
			return nil, fmt.Errorf("картинка: кадр %d не 25x16", i+1)
		}
		ms := max(pictureMinMS, min(pictureMaxMS, f.MS))
		if f.MS == 0 {
			ms = 100
		}
		var fr Frame
		for y := 0; y < screenH; y++ {
			copy(fr[y][:], px[y*screenW:(y+1)*screenW])
		}
		p.frames = append(p.frames, fr)
		p.ms = append(p.ms, ms)
		p.total += ms
	}
	return p, nil
}

// layer — кадр экрана: картинка pic (может не быть), поверх неё кадр часов clockFr,
// сдвинутый на DX/DY; горит то, что ярче. Спрятанные часы не рисуются.
func layer(pic *Frame, clk Clock, clockFr Frame) Frame {
	var out Frame
	if pic != nil {
		out = *pic
	}
	if clk.Hide {
		return out
	}
	for y := 0; y < screenH; y++ {
		sy := y - clk.DY
		if sy < 0 || sy >= screenH {
			continue
		}
		for x := 0; x < screenW; x++ {
			sx := x - clk.DX
			if sx < 0 || sx >= screenW {
				continue
			}
			if v := clockFr[sy][sx]; v > out[y][x] {
				out[y][x] = v
			}
		}
	}
	return out
}
