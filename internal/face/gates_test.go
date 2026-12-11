package face

import (
	"bytes"
	"errors"
	"image"
	"image/png"
	"testing"
)

func good() *Metrics {
	return &Metrics{FaceIoU: 0.9, MADFace: 5, LandmarkShiftPx: 2, Blur: 300, LumaMean: 120, LumaStd: 40,
		GlareRatio: 0.01, LRAsymmetry: 10, Liveness: 0.99}
}

// spec.md §4: first failing gate in pipeline order wins.
func TestEvaluateLocalOrder(t *testing.T) {
	th := DefaultThresholds()
	cases := []struct {
		name string
		mut  func(*Metrics)
		want string
	}{
		{"pass", func(*Metrics) {}, ""},
		{"iou before static", func(m *Metrics) { m.FaceIoU = 0.1; m.MADFace = 0 }, "UNSTABLE_CAPTURE"},
		{"static mad", func(m *Metrics) { m.MADFace = 0.1 }, "STATIC_FEED_DETECTED"},
		{"static landmarks", func(m *Metrics) { m.LandmarkShiftPx = 0 }, "STATIC_FEED_DETECTED"},
		{"too much motion", func(m *Metrics) { m.MADFace = 50 }, "UNSTABLE_CAPTURE"},
		{"blur before lighting", func(m *Metrics) { m.Blur = 10; m.LumaMean = 5 }, "BLURRY_IMAGE"},
		{"dark", func(m *Metrics) { m.LumaMean = 20 }, "POOR_LIGHTING"},
		{"low contrast", func(m *Metrics) { m.LumaStd = 5 }, "POOR_LIGHTING"},
		{"glare", func(m *Metrics) { m.GlareRatio = 0.2 }, "GLARE_DETECTED"},
		{"uneven", func(m *Metrics) { m.LRAsymmetry = 80 }, "UNEVEN_LIGHTING"},
		{"quality before liveness", func(m *Metrics) { m.GlareRatio = 0.2; m.Liveness = 0.1 }, "GLARE_DETECTED"},
		{"spoof", func(m *Metrics) { m.Liveness = 0.5 }, "SPOOF_REJECTED"},
	}
	for _, c := range cases {
		m := good()
		c.mut(m)
		got := ""
		if r := EvaluateLocal(m, th); r != nil {
			got = r.Code
		}
		if got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

func TestLoadThresholdsEnv(t *testing.T) {
	t.Setenv("LIVENESS_MIN", "0.9")
	th, err := LoadThresholds()
	if err != nil || th.LivenessMin != 0.9 || th.SimilarityMin != 0.40 {
		t.Fatalf("th=%+v err=%v", th, err)
	}
	t.Setenv("BLUR_MIN", "abc")
	if _, err := LoadThresholds(); err == nil {
		t.Fatal("want parse error")
	}
}

// A tiny PNG declaring a huge canvas must be rejected from the header, before full decode.
func TestDecodeRejectsLargeFrame(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 641, 10))); err != nil {
		t.Fatal(err)
	}
	if _, err := Decode(buf.Bytes()); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("got %v", err)
	}
	buf.Reset()
	_ = png.Encode(&buf, image.NewGray(image.Rect(0, 0, 640, 480)))
	if m, err := Decode(buf.Bytes()); err != nil || m.W != 640 || m.H != 480 {
		t.Fatalf("640x480: %v", err)
	}
}

func TestResizeLinearConstant(t *testing.T) {
	src := make([]uint8, 100*80)
	for i := range src {
		src[i] = 77
	}
	for _, d := range []int{64, 50, 33, 120} { // incl. exact 2x (area path) and upscale
		for _, v := range resizeLinear(src, 100, 80, 1, d, d) {
			if v != 77 {
				t.Fatalf("size %d: got %d", d, v)
			}
		}
	}
}
