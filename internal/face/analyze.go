package face

import (
	"context"
	"math"
)

// Metrics = all raw scores of spec.md §4 Tahap 1–4 (logged on every attempt for calibration).
type Metrics struct {
	Face            Face      `json:"-"`
	DetScore        float64   `json:"det_score"`
	FaceIoU         float64   `json:"face_iou"`
	MADFace         float64   `json:"mad_face"`
	LandmarkShiftPx float64   `json:"landmark_shift_px"`
	IODPx           float64   `json:"iod_px"`
	Blur            float64   `json:"blur"`
	LumaMean        float64   `json:"luma_mean"`
	LumaStd         float64   `json:"luma_std"`
	GlareRatio      float64   `json:"glare_ratio"`
	LRAsymmetry     float64   `json:"lr_asymmetry"`
	Liveness        float64   `json:"liveness"`
	Embedding       []float32 `json:"-"`
}

func roiGray(img *BGR, f Face, size int) *Gray {
	x0 := clampi(rnd(f[0]), 0, img.W-1)
	y0 := clampi(rnd(f[1]), 0, img.H-1)
	x1 := clampi(rnd(f[0]+f[2]), x0+1, img.W)
	y1 := clampi(rnd(f[1]+f[3]), y0+1, img.H)
	return img.Crop(x0, y0, x1, y1).ToGray().Resize(size, size)
}

func iou(a, b Face) float64 {
	iw := math.Max(0, math.Min(a[0]+a[2], b[0]+b[2])-math.Max(a[0], b[0]))
	ih := math.Max(0, math.Min(a[1]+a[3], b[1]+b[3])-math.Max(a[1], b[1]))
	in := iw * ih
	u := a[2]*a[3] + b[2]*b[3] - in
	if u <= 0 {
		return 0
	}
	return in / u
}

// Analyze computes every raw metric for a (prev, main) pair. It does NOT apply thresholds.
// Detection errors (no face / multiple / too large) are returned as errors.
func (e *Engine) Analyze(prev, main *BGR) (*Metrics, error) {
	fp, err := e.Detect(prev)
	if err != nil {
		return nil, err
	}
	fm, err := e.Detect(main)
	if err != nil {
		return nil, err
	}
	m := &Metrics{Face: fm, DetScore: fm[14], FaceIoU: iou(fp, fm)}

	// Tahap 1: Face-ROI MAD (64×64) + landmark micro-shift
	a, b := roiGray(prev, fp, 64), roiGray(main, fm, 64)
	var s float64
	for i := range a.Pix {
		s += math.Abs(float64(b.Pix[i]) - float64(a.Pix[i]))
	}
	m.MADFace = s / 4096
	for k := 0; k < 5; k++ {
		m.LandmarkShiftPx += math.Hypot(fm[4+2*k]-fp[4+2*k], fm[5+2*k]-fp[5+2*k]) / 5
	}
	m.IODPx = math.Hypot(fm[6]-fm[4], fm[7]-fm[5])

	// Tahap 2: quality on 112×112 gray ROI
	y := roiGray(main, fm, 112)
	m.Blur = y.laplacianVar()
	var sum, sum2, left, right float64
	glare := 0
	for i, p := range y.Pix {
		v := float64(p)
		sum += v
		sum2 += v * v
		if p > 245 {
			glare++
		}
		if i%112 < 56 {
			left += v
		} else {
			right += v
		}
	}
	m.LumaMean = sum / 12544
	m.LumaStd = math.Sqrt(math.Max(0, sum2/12544-m.LumaMean*m.LumaMean))
	m.GlareRatio = float64(glare) / 12544
	m.LRAsymmetry = math.Abs(left/6272 - right/6272)

	// Tahap 3 + 4 raw scores
	if m.Liveness, err = e.Liveness(main, fm); err != nil {
		return nil, err
	}
	if m.Embedding, err = e.Embedding(main, fm); err != nil {
		return nil, err
	}
	return m, nil
}

// Pool is the worker pool: N engines, each used by one request at a time.
type Pool struct{ ch chan *Engine }

func NewPool(modelsDir string, n int) (*Pool, error) {
	p := &Pool{ch: make(chan *Engine, n)}
	for i := 0; i < n; i++ {
		e, err := NewEngine(modelsDir)
		if err != nil {
			return nil, err
		}
		p.ch <- e
	}
	return p, nil
}

func (p *Pool) Analyze(ctx context.Context, prev, main *BGR) (*Metrics, error) {
	select {
	case e := <-p.ch:
		defer func() { p.ch <- e }()
		return e.Analyze(prev, main)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func Cosine(a, b []float32) float64 {
	var s float64
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}
