package face

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"runtime"
	"sort"

	ort "github.com/yalue/onnxruntime_go"
)

const (
	MaxSide  = 640 // client sends frames <=640 px per side; YuNet runs on a fixed 640×640 zero-padded tensor
	detScore = 0.6
	detNMS   = 0.3
	fasScale = 2.7
)

var (
	ErrNoFace        = errors.New("NO_FACE")
	ErrMultipleFaces = errors.New("MULTIPLE_FACES")
	ErrFrameTooLarge = errors.New("FRAME_TOO_LARGE")
)

// Face = one YuNet detection: x, y, w, h, 5 landmarks (x,y), score — same layout as cv2.FaceDetectorYN rows.
type Face [15]float64

// DefaultORTLib is the ONNX Runtime library path used when ORT_LIB is not set.
// On Windows always set ORT_LIB to a full path: a bare "onnxruntime.dll" can resolve to the older copy in System32.
func DefaultORTLib() string {
	switch runtime.GOOS {
	case "windows":
		return "onnxruntime.dll"
	case "linux":
		return "libonnxruntime.so"
	}
	return "/opt/homebrew/lib/libonnxruntime.dylib"
}

// Init loads the ONNX Runtime shared library once per process.
func Init(libPath string) error {
	ort.SetSharedLibraryPath(libPath)
	return ort.InitializeEnvironment()
}

type session struct {
	s    *ort.AdvancedSession
	in   *ort.Tensor[float32]
	outs []*ort.Tensor[float32]
}

func newSession(path, inName string, inShape ort.Shape, outNames []string, outShapes []ort.Shape) (*session, error) {
	in, err := ort.NewEmptyTensor[float32](inShape)
	if err != nil {
		return nil, err
	}
	s := &session{in: in}
	vals := make([]ort.Value, len(outNames))
	for i, sh := range outShapes {
		t, err := ort.NewEmptyTensor[float32](sh)
		if err != nil {
			return nil, err
		}
		s.outs = append(s.outs, t)
		vals[i] = t
	}
	opts, err := ort.NewSessionOptions()
	if err != nil {
		return nil, err
	}
	defer opts.Destroy()
	// one engine per worker; parallelism comes from the worker pool, not intra-op threads
	if err := opts.SetIntraOpNumThreads(1); err != nil {
		return nil, err
	}
	if err := opts.SetInterOpNumThreads(1); err != nil {
		return nil, err
	}
	s.s, err = ort.NewAdvancedSession(path, []string{inName}, outNames, []ort.Value{in}, vals, opts)
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", filepath.Base(path), err)
	}
	return s, nil
}

func (s *session) destroy() {
	s.s.Destroy()
	s.in.Destroy()
	for _, o := range s.outs {
		o.Destroy()
	}
}

// Engine owns one set of model sessions. Not safe for concurrent use: use Pool.
type Engine struct {
	det, rec, fas *session
}

func NewEngine(modelsDir string) (*Engine, error) {
	var outs []string
	var shapes []ort.Shape
	for _, kind := range []string{"cls", "obj", "bbox", "kps"} {
		for _, st := range []int64{8, 16, 32} {
			n := (640 / st) * (640 / st)
			outs = append(outs, fmt.Sprintf("%s_%d", kind, st))
			shapes = append(shapes, ort.NewShape(1, n, map[string]int64{"cls": 1, "obj": 1, "bbox": 4, "kps": 10}[kind]))
		}
	}
	det, err := newSession(filepath.Join(modelsDir, "face_detection_yunet_2023mar.onnx"), "input",
		ort.NewShape(1, 3, 640, 640), outs, shapes)
	if err != nil {
		return nil, err
	}
	rec, err := newSession(filepath.Join(modelsDir, "face_recognition_sface_2021dec.onnx"), "data",
		ort.NewShape(1, 3, 112, 112), []string{"fc1"}, []ort.Shape{ort.NewShape(1, 128)})
	if err != nil {
		return nil, err
	}
	fas, err := newSession(filepath.Join(modelsDir, "MiniFASNetV2.onnx"), "input",
		ort.NewShape(1, 3, 80, 80), []string{"output"}, []ort.Shape{ort.NewShape(1, 3)})
	if err != nil {
		return nil, err
	}
	return &Engine{det: det, rec: rec, fas: fas}, nil
}

func (e *Engine) Close() {
	e.det.destroy()
	e.rec.destroy()
	e.fas.destroy()
}

// Detect mirrors cv2.FaceDetectorYN (2023mar): decode per stride, score=sqrt(cls*obj), NMS on int rects.
// Returns the dominant (largest) face; a second face >=50% of its area is MULTIPLE_FACES.
func (e *Engine) Detect(img *BGR) (Face, error) {
	if img.W > MaxSide || img.H > MaxSide {
		return Face{}, ErrFrameTooLarge
	}
	in := e.det.in.GetData()
	clear(in)
	const plane = 640 * 640
	for y := 0; y < img.H; y++ {
		for x := 0; x < img.W; x++ {
			o := (y*img.W + x) * 3
			in[y*640+x] = float32(img.Pix[o])
			in[plane+y*640+x] = float32(img.Pix[o+1])
			in[2*plane+y*640+x] = float32(img.Pix[o+2])
		}
	}
	if err := e.det.s.Run(); err != nil {
		return Face{}, err
	}
	padW, padH := ((img.W-1)/32+1)*32, ((img.H-1)/32+1)*32
	var cands []Face
	for si, st := range []int{8, 16, 32} {
		cls, obj := e.det.outs[si].GetData(), e.det.outs[3+si].GetData()
		bbox, kps := e.det.outs[6+si].GetData(), e.det.outs[9+si].GetData()
		gridW := 640 / st
		for r := 0; r < padH/st; r++ {
			for c := 0; c < padW/st; c++ {
				i := r*gridW + c
				cs := math.Min(math.Max(float64(cls[i]), 0), 1)
				os := math.Min(math.Max(float64(obj[i]), 0), 1)
				score := float32(math.Sqrt(cs * os))
				if float64(score) < detScore {
					continue
				}
				var f Face
				cx := (float32(c) + bbox[i*4]) * float32(st)
				cy := (float32(r) + bbox[i*4+1]) * float32(st)
				w := float32(math.Exp(float64(bbox[i*4+2]))) * float32(st)
				h := float32(math.Exp(float64(bbox[i*4+3]))) * float32(st)
				f[0], f[1], f[2], f[3] = float64(cx-w/2), float64(cy-h/2), float64(w), float64(h)
				for n := 0; n < 5; n++ {
					f[4+2*n] = float64((kps[i*10+2*n] + float32(c)) * float32(st))
					f[5+2*n] = float64((kps[i*10+2*n+1] + float32(r)) * float32(st))
				}
				f[14] = float64(score)
				cands = append(cands, f)
			}
		}
	}
	faces := nms(cands)
	if len(faces) == 0 {
		return Face{}, ErrNoFace
	}
	sort.SliceStable(faces, func(a, b int) bool { return faces[a][2]*faces[a][3] > faces[b][2]*faces[b][3] })
	if len(faces) > 1 && faces[1][2]*faces[1][3] >= 0.5*faces[0][2]*faces[0][3] {
		return Face{}, ErrMultipleFaces
	}
	return faces[0], nil
}

// nms mirrors cv2.dnn.NMSBoxes on Rect2i(int(x),int(y),int(w),int(h)).
func nms(c []Face) []Face {
	sort.SliceStable(c, func(a, b int) bool { return c[a][14] > c[b][14] })
	type rect struct{ x, y, w, h int }
	r := make([]rect, len(c))
	for i, f := range c {
		r[i] = rect{int(f[0]), int(f[1]), int(f[2]), int(f[3])}
	}
	var keep []int
	for i := range c {
		ok := true
		for _, k := range keep {
			a, b := r[i], r[k]
			iw := min(a.x+a.w, b.x+b.w) - max(a.x, b.x)
			ih := min(a.y+a.h, b.y+b.h) - max(a.y, b.y)
			if iw <= 0 || ih <= 0 {
				continue
			}
			inter := float64(iw * ih)
			if inter/(float64(a.w*a.h+b.w*b.h)-inter) > detNMS {
				ok = false
				break
			}
		}
		if ok {
			keep = append(keep, i)
		}
	}
	out := make([]Face, len(keep))
	for i, k := range keep {
		out[i] = c[k]
	}
	return out
}

// Liveness: MiniFASNetV2 on the 2.7× shift-crop, raw BGR 0..255, softmax, index 1 = real.
func (e *Engine) Liveness(img *BGR, f Face) (float64, error) {
	lx, ly, rx, ry := fasBox(img.W, img.H, f)
	crop := img.Crop(lx, ly, rx+1, ry+1).Resize(80, 80)
	in := e.fas.in.GetData()
	for i := 0; i < 80*80; i++ {
		for c := 0; c < 3; c++ {
			in[c*6400+i] = float32(crop.Pix[i*3+c])
		}
	}
	if err := e.fas.s.Run(); err != nil {
		return 0, err
	}
	o := e.fas.outs[0].GetData()
	m := math.Max(float64(o[0]), math.Max(float64(o[1]), float64(o[2])))
	var s float64
	for _, v := range o {
		s += math.Exp(float64(v) - m)
	}
	return math.Exp(float64(o[1])-m) / s, nil
}

func fasBox(srcW, srcH int, f Face) (int, int, int, int) {
	x, y, bw, bh := f[0], f[1], f[2], f[3]
	scale := math.Min(math.Min(float64(srcH-1)/bh, float64(srcW-1)/bw), fasScale)
	nw, nh := bw*scale, bh*scale
	cx, cy := bw/2+x, bh/2+y
	lx, ly, rx, ry := cx-nw/2, cy-nh/2, cx+nw/2, cy+nh/2
	if lx < 0 {
		rx -= lx
		lx = 0
	}
	if ly < 0 {
		ry -= ly
		ly = 0
	}
	if rx > float64(srcW-1) {
		lx -= rx - float64(srcW) + 1
		rx = float64(srcW - 1)
	}
	if ry > float64(srcH-1) {
		ly -= ry - float64(srcH) + 1
		ry = float64(srcH - 1)
	}
	return int(lx), int(ly), int(rx), int(ry)
}

// Embedding: alignCrop (similarity transform to ArcFace 112 template) → SFace (RGB, unscaled) → L2-normalized.
func (e *Engine) Embedding(img *BGR, f Face) ([]float32, error) {
	aligned := img.WarpAffine(similarityTransform(f), 112, 112)
	in := e.rec.in.GetData()
	for i := 0; i < 112*112; i++ {
		in[i] = float32(aligned.Pix[i*3+2])
		in[12544+i] = float32(aligned.Pix[i*3+1])
		in[2*12544+i] = float32(aligned.Pix[i*3])
	}
	if err := e.rec.s.Run(); err != nil {
		return nil, err
	}
	o := e.rec.outs[0].GetData()
	var n float64
	for _, v := range o {
		n += float64(v) * float64(v)
	}
	n = math.Sqrt(n)
	out := make([]float32, len(o))
	for i, v := range o {
		out[i] = float32(float64(v) / n)
	}
	return out, nil
}

// similarityTransform mirrors OpenCV FaceRecognizerSF getSimilarityTransformMatrix (2D Umeyama, closed form).
func similarityTransform(f Face) [6]float64 {
	dst := [5][2]float64{{38.2946, 51.6963}, {73.5318, 51.5014}, {56.0252, 71.7366}, {41.5493, 92.3655}, {70.7299, 92.2041}}
	dm := [2]float64{56.0262, 71.9008}
	var src [5][2]float64
	var sm [2]float64
	for i := 0; i < 5; i++ {
		src[i] = [2]float64{float64(float32(f[4+2*i])), float64(float32(f[5+2*i]))}
		sm[0] += src[i][0] / 5
		sm[1] += src[i][1] / 5
	}
	var a00, a01, a10, a11, v float64
	for i := 0; i < 5; i++ {
		sx, sy := src[i][0]-sm[0], src[i][1]-sm[1]
		dx, dy := dst[i][0]-dm[0], dst[i][1]-dm[1]
		a00 += dx * sx
		a01 += dx * sy
		a10 += dy * sx
		a11 += dy * sy
		v += sx*sx + sy*sy
	}
	a00, a01, a10, a11, v = a00/5, a01/5, a10/5, a11/5, v/5
	var r00, r01, r10, r11, sv float64
	if a00*a11-a01*a10 >= 0 { // rotation: R maximizing tr(RᵀA); s0+s1
		th := math.Atan2(a10-a01, a00+a11)
		r00, r01, r10, r11 = math.Cos(th), -math.Sin(th), math.Sin(th), math.Cos(th)
		sv = math.Hypot(a00+a11, a10-a01)
	} else { // reflection: s0-s1
		ph := math.Atan2(a01+a10, a00-a11)
		r00, r01, r10, r11 = math.Cos(ph), math.Sin(ph), math.Sin(ph), -math.Cos(ph)
		sv = math.Hypot(a00-a11, a01+a10)
	}
	s := sv / v
	return [6]float64{
		s * r00, s * r01, dm[0] - s*(r00*sm[0]+r01*sm[1]),
		s * r10, s * r11, dm[1] - s*(r10*sm[0]+r11*sm[1]),
	}
}
