package face

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg"
	_ "image/png"
	"math"
)

// BGR is an 8-bit 3-channel image in OpenCV memory order (B,G,R interleaved, row-major).
type BGR struct {
	W, H int
	Pix  []uint8
}

// Gray is an 8-bit single-channel image.
type Gray struct {
	W, H int
	Pix  []uint8
}

// Decode turns JPEG/PNG bytes into BGR. Golden fixtures are PNG so pixels match cv2.imread exactly;
// JPEG decoders (Go vs libjpeg-turbo) may differ by ±1-2 levels.
func Decode(b []byte) (*BGR, error) {
	// check dimensions from the header first: a small compressed file can declare a huge canvas
	cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	if cfg.Width > MaxSide || cfg.Height > MaxSide {
		return nil, ErrFrameTooLarge
	}
	src, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	r := src.Bounds()
	rgba, ok := src.(*image.RGBA)
	if !ok || rgba.Rect.Min != (image.Point{}) {
		rgba = image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
		draw.Draw(rgba, rgba.Rect, src, r.Min, draw.Src)
	}
	w, h := r.Dx(), r.Dy()
	out := &BGR{W: w, H: h, Pix: make([]uint8, w*h*3)}
	for y := 0; y < h; y++ {
		row := rgba.Pix[y*rgba.Stride:]
		for x := 0; x < w; x++ {
			o := (y*w + x) * 3
			out.Pix[o], out.Pix[o+1], out.Pix[o+2] = row[x*4+2], row[x*4+1], row[x*4]
		}
	}
	return out, nil
}

// rnd = floor(v+0.5); same as python/ref.py rnd().
func rnd(v float64) int { return int(math.Floor(v + 0.5)) }

func clampi(v, lo, hi int) int { return max(lo, min(v, hi)) }

// Crop returns a copy of the [x0,x1)×[y0,y1) region.
func (m *BGR) Crop(x0, y0, x1, y1 int) *BGR {
	w, h := x1-x0, y1-y0
	out := &BGR{W: w, H: h, Pix: make([]uint8, w*h*3)}
	for y := 0; y < h; y++ {
		copy(out.Pix[y*w*3:(y+1)*w*3], m.Pix[((y0+y)*m.W+x0)*3:((y0+y)*m.W+x1)*3])
	}
	return out
}

// ToGray = cv2.cvtColor(BGR2GRAY) fixed-point (coeffs ×2^14, rounded).
func (m *BGR) ToGray() *Gray {
	g := &Gray{W: m.W, H: m.H, Pix: make([]uint8, m.W*m.H)}
	for i := range g.Pix {
		b, gg, r := int(m.Pix[i*3]), int(m.Pix[i*3+1]), int(m.Pix[i*3+2])
		g.Pix[i] = uint8((b*1868 + gg*9617 + r*4899 + 8192) >> 14)
	}
	return g
}

// resizeLinear = cv2.resize(INTER_LINEAR) on 8-bit data with ch channels, incl. OpenCV's
// fixed-point weights (11 bits) and its switch to INTER_AREA for exact 2× downscale.
func resizeLinear(src []uint8, sw, sh, ch, dw, dh int) []uint8 {
	dst := make([]uint8, dw*dh*ch)
	if sw == 2*dw && sh == 2*dh {
		for y := 0; y < dh; y++ {
			for x := 0; x < dw; x++ {
				for c := 0; c < ch; c++ {
					p := func(xx, yy int) int { return int(src[(yy*sw+xx)*ch+c]) }
					s := p(2*x, 2*y) + p(2*x+1, 2*y) + p(2*x, 2*y+1) + p(2*x+1, 2*y+1)
					dst[(y*dw+x)*ch+c] = uint8((s + 2) >> 2)
				}
			}
		}
		return dst
	}
	type tap struct {
		i  int
		a0 int
		a1 int
	}
	taps := func(sz, dsz int) []tap {
		scale := float64(sz) / float64(dsz)
		t := make([]tap, dsz)
		for d := 0; d < dsz; d++ {
			f := float32((float64(d)+0.5)*scale - 0.5)
			s := int(math.Floor(float64(f)))
			f -= float32(s)
			if s < 0 {
				f, s = 0, 0
			}
			if s >= sz-1 {
				f, s = 0, sz-1
			}
			a1 := int(math.RoundToEven(float64(f * 2048)))
			t[d] = tap{s, 2048 - a1, a1}
		}
		return t
	}
	xt, yt := taps(sw, dw), taps(sh, dh)
	rowbuf := func(y int) []int {
		r := make([]int, dw*ch)
		for x, t := range xt {
			x1 := min(t.i+1, sw-1)
			for c := 0; c < ch; c++ {
				r[x*ch+c] = int(src[(y*sw+t.i)*ch+c])*t.a0 + int(src[(y*sw+x1)*ch+c])*t.a1
			}
		}
		return r
	}
	for y, t := range yt {
		r0 := rowbuf(t.i)
		r1 := rowbuf(min(t.i+1, sh-1))
		for i := range r0 {
			// VResizeLinear 32s->8u: ((b0*(S0>>4))>>16 + (b1*(S1>>4))>>16 + 2) >> 2
			v := ((t.a0*(r0[i]>>4))>>16 + (t.a1*(r1[i]>>4))>>16 + 2) >> 2
			dst[y*dw*ch+i] = uint8(clampi(v, 0, 255))
		}
	}
	return dst
}

func (m *BGR) Resize(w, h int) *BGR {
	return &BGR{W: w, H: h, Pix: resizeLinear(m.Pix, m.W, m.H, 3, w, h)}
}

func (g *Gray) Resize(w, h int) *Gray {
	return &Gray{W: w, H: h, Pix: resizeLinear(g.Pix, g.W, g.H, 1, w, h)}
}

// WarpAffine = cv2.warpAffine(INTER_LINEAR, BORDER_CONSTANT 0) incl. its fixed-point remap
// (1/32 px sub-pixel grid, 15-bit weights).
func (m *BGR) WarpAffine(M [6]float64, w, h int) *BGR {
	// invert forward matrix
	d := M[0]*M[4] - M[1]*M[3]
	if d != 0 {
		d = 1 / d
	}
	a11, a22 := M[4]*d, M[0]*d
	a12, a21 := -M[1]*d, -M[3]*d
	b1 := -a11*M[2] - a12*M[5]
	b2 := -a21*M[2] - a22*M[5]
	iv := [6]float64{a11, a12, b1, a21, a22, b2}

	out := &BGR{W: w, H: h, Pix: make([]uint8, w*h*3)}
	for y := 0; y < h; y++ {
		x0 := int(math.RoundToEven((iv[1]*float64(y)+iv[2])*1024)) + 16
		y0 := int(math.RoundToEven((iv[4]*float64(y)+iv[5])*1024)) + 16
		for x := 0; x < w; x++ {
			X := (x0 + int(math.RoundToEven(iv[0]*float64(x)*1024))) >> 5
			Y := (y0 + int(math.RoundToEven(iv[3]*float64(x)*1024))) >> 5
			sx, sy := X>>5, Y>>5
			ax, ay := float32(X&31)/32, float32(Y&31)/32
			wt := bilinearWeights(ax, ay)
			for c := 0; c < 3; c++ {
				s := 0
				for k, off := range [4][2]int{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
					xx, yy := sx+off[0], sy+off[1]
					if xx >= 0 && xx < m.W && yy >= 0 && yy < m.H {
						s += int(m.Pix[(yy*m.W+xx)*3+c]) * wt[k]
					}
				}
				out.Pix[(y*w+x)*3+c] = uint8(clampi((s+(1<<14))>>15, 0, 255))
			}
		}
	}
	return out
}

// bilinearWeights mirrors OpenCV initInterTab2D for INTER_LINEAR: 15-bit weights summing to 32768.
func bilinearWeights(ax, ay float32) [4]int {
	f := [4]float32{(1 - ax) * (1 - ay), ax * (1 - ay), (1 - ax) * ay, ax * ay}
	var w [4]int
	sum, mi, mv := 0, 0, -1<<31
	for i, v := range f {
		w[i] = int(math.RoundToEven(float64(v * 32768)))
		sum += w[i]
	}
	if sum != 32768 {
		mi, mv = 0, w[0]
		for i := 1; i < 4; i++ {
			if w[i] > mv {
				mi, mv = i, w[i]
			}
		}
		w[mi] += 32768 - sum
	}
	return w
}

// laplacianVar = cv2.Laplacian(ksize=1, CV_64F, BORDER_REFLECT_101).var()
func (g *Gray) laplacianVar() float64 {
	refl := func(i, n int) int {
		if i < 0 {
			return -i
		}
		if i >= n {
			return 2*n - 2 - i
		}
		return i
	}
	p := func(x, y int) float64 { return float64(g.Pix[refl(y, g.H)*g.W+refl(x, g.W)]) }
	var s, s2 float64
	n := float64(g.W * g.H)
	for y := 0; y < g.H; y++ {
		for x := 0; x < g.W; x++ {
			v := p(x-1, y) + p(x+1, y) + p(x, y-1) + p(x, y+1) - 4*p(x, y)
			s += v
			s2 += v * v
		}
	}
	m := s / n
	return s2/n - m*m
}
