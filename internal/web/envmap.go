package web

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"sync"
)

// The model viewer is lit by an equirectangular environment image. A flat
// "neutral" environment lights every face about equally, which hides the shape
// of a plain-coloured part; this one is a dim sky with one bright lamp to the
// upper left of the default view, so faces differ in brightness by direction.
var envPNG = sync.OnceValue(func() []byte {
	const w, h = 256, 128
	// light direction: upper left, in front of the model (three.js equirect:
	// u = atan2(z,x)/2π + .5, so +z is u=.75 and -x is u=1)
	az, el := 0.875, 45.0*math.Pi/180
	phi := (az - 0.5) * 2 * math.Pi
	lx, ly, lz := math.Cos(el)*math.Cos(phi), math.Sin(el), math.Cos(el)*math.Sin(phi)
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		theta := (0.5 - (float64(y)+0.5)/h) * math.Pi // +90° up
		for x := 0; x < w; x++ {
			p := ((float64(x)+0.5)/w - 0.5) * 2 * math.Pi
			dx, dy, dz := math.Cos(theta)*math.Cos(p), math.Sin(theta), math.Cos(theta)*math.Sin(p)
			dot := dx*lx + dy*ly + dz*lz
			v := 0.45 + 0.12*dy + 2.8*math.Exp((dot-1)/0.12)
			c := uint8(255 * math.Min(1, math.Max(0, v)))
			img.Set(x, y, color.RGBA{c, c, c, 255})
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
})

func (s *Server) modelEnvPNG(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(envPNG())
}
