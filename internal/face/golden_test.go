package face

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// Gate G1 parity (spec.md §7): Go vs python/ref.py on testdata/golden (regenerate with python/golden.py).
// Needs ONNX Runtime: ORT_LIB (default /opt/homebrew/lib/libonnxruntime.dylib) and ../../models.

type goldenCase struct {
	Prev, Main string
	Error      string
	Face       []float64
	Embedding  []float64
	Liveness   float64
	MADFace    float64 `json:"mad_face"`
	LMShift    float64 `json:"landmark_shift_px"`
	FaceIoU    float64 `json:"face_iou"`
	IODPx      float64 `json:"iod_px"`
	Blur       float64
	LumaMean   float64 `json:"luma_mean"`
	LumaStd    float64 `json:"luma_std"`
	GlareRatio float64 `json:"glare_ratio"`
	LRAsym     float64 `json:"lr_asymmetry"`
}

func ortLib() string {
	if p := os.Getenv("ORT_LIB"); p != "" {
		return p
	}
	return "/opt/homebrew/lib/libonnxruntime.dylib"
}

func loadPNG(t *testing.T, p string) *BGR {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	img, err := Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// within: |a-b| <= abs + rel*|b|
func within(a, b, abs, rel float64) bool { return math.Abs(a-b) <= abs+rel*math.Abs(b) }

func TestGoldenParity(t *testing.T) {
	dir := filepath.Join("testdata", "golden")
	raw, err := os.ReadFile(filepath.Join(dir, "golden_expected.json"))
	if err != nil {
		t.Skip("no golden_expected.json; run python/golden.py first")
	}
	var g struct{ Cases map[string]goldenCase }
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if err := Init(ortLib()); err != nil {
		t.Fatal(err)
	}
	e, err := NewEngine(filepath.Join("..", "..", "models"))
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	for name, c := range g.Cases {
		t.Run(name, func(t *testing.T) {
			m, err := e.Analyze(loadPNG(t, filepath.Join(dir, c.Prev)), loadPNG(t, filepath.Join(dir, c.Main)))
			if c.Error != "" {
				if err == nil || err.Error() != c.Error {
					t.Fatalf("want error %s, got %v", c.Error, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 4; i++ {
				if !within(m.Face[i], c.Face[i], 1.0, 0) {
					t.Errorf("bbox[%d] go=%.3f py=%.3f", i, m.Face[i], c.Face[i])
				}
			}
			emb := make([]float32, len(c.Embedding))
			for i, v := range c.Embedding {
				emb[i] = float32(v)
			}
			cos := Cosine(m.Embedding, emb)
			t.Logf("cos=%.5f live go=%.4f py=%.4f mad go=%.3f py=%.3f blur go=%.1f py=%.1f",
				cos, m.Liveness, c.Liveness, m.MADFace, c.MADFace, m.Blur, c.Blur)
			if cos < 0.999 {
				t.Errorf("embedding cosine %.5f < 0.999", cos)
			}
			if math.Abs(m.Liveness-c.Liveness) > 0.01 {
				t.Errorf("liveness go=%.4f py=%.4f", m.Liveness, c.Liveness)
			}
			// spec G1: Tahap 1–2 metrics within 1% (plus small absolute floor for near-zero values)
			for _, x := range []struct {
				n        string
				got, exp float64
				abs      float64
			}{
				{"face_iou", m.FaceIoU, c.FaceIoU, 0.005},
				{"mad_face", m.MADFace, c.MADFace, 0.05},
				{"landmark_shift_px", m.LandmarkShiftPx, c.LMShift, 0.05},
				{"iod_px", m.IODPx, c.IODPx, 0.05},
				{"blur", m.Blur, c.Blur, 0.5},
				{"luma_mean", m.LumaMean, c.LumaMean, 0.05},
				{"luma_std", m.LumaStd, c.LumaStd, 0.05},
				{"glare_ratio", m.GlareRatio, c.GlareRatio, 0.001},
				{"lr_asymmetry", m.LRAsymmetry, c.LRAsym, 0.05},
			} {
				if !within(x.got, x.exp, x.abs, 0.01) {
					t.Errorf("%s go=%.4f py=%.4f", x.n, x.got, x.exp)
				}
			}
		})
	}
}

func TestSimilarityTransformIdentity(t *testing.T) {
	// landmarks already on the template → transform must be ~identity
	f := Face{0, 0, 112, 112, 38.2946, 51.6963, 73.5318, 51.5014, 56.0252, 71.7366, 41.5493, 92.3655, 70.7299, 92.2041}
	M := similarityTransform(f)
	want := [6]float64{1, 0, 0, 0, 1, 0}
	for i := range M {
		if math.Abs(M[i]-want[i]) > 0.01 {
			t.Fatalf("M=%v", M)
		}
	}
}
