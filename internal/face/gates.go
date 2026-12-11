package face

import (
	"os"
	"reflect"
	"strconv"
)

// Thresholds (spec.md §1). Field tag `env` = config key; values come from env, defaults = spec v6.
type Thresholds struct {
	FaceIoUMin       float64 `env:"FACE_IOU_MIN" json:"FACE_IOU_MIN"`
	MADFaceMin       float64 `env:"MAD_FACE_MIN" json:"MAD_FACE_MIN"`
	MADFaceMax       float64 `env:"MAD_FACE_MAX" json:"MAD_FACE_MAX"`
	LMShiftMinPx     float64 `env:"LM_SHIFT_MIN_PX" json:"LM_SHIFT_MIN_PX"`
	BlurMin          float64 `env:"BLUR_MIN" json:"BLUR_MIN"`
	LumaMin          float64 `env:"LUMA_MIN" json:"LUMA_MIN"`
	LumaMax          float64 `env:"LUMA_MAX" json:"LUMA_MAX"`
	LumaStdMin       float64 `env:"LUMA_STD_MIN" json:"LUMA_STD_MIN"`
	GlareRatioMax    float64 `env:"GLARE_RATIO_MAX" json:"GLARE_RATIO_MAX"`
	LRAsymMax        float64 `env:"LR_ASYM_MAX" json:"LR_ASYM_MAX"`
	LivenessMin      float64 `env:"LIVENESS_MIN" json:"LIVENESS_MIN"`
	SimilarityMin    float64 `env:"SIMILARITY_MIN" json:"SIMILARITY_MIN"`
	ReplayCosMax     float64 `env:"REPLAY_COS_MAX" json:"REPLAY_COS_MAX"`
	RollingAnchorMin float64 `env:"ROLLING_ANCHOR_MIN" json:"ROLLING_ANCHOR_MIN"`
	DuplicateFaceMin float64 `env:"DUPLICATE_FACE_MIN" json:"DUPLICATE_FACE_MIN"` // > 1 disables the check
}

func DefaultThresholds() Thresholds {
	return Thresholds{
		FaceIoUMin: 0.50, MADFaceMin: 0.4, MADFaceMax: 35.0, LMShiftMinPx: 0.15,
		BlurMin: 80.0, LumaMin: 30, LumaMax: 225, LumaStdMin: 18.0,
		GlareRatioMax: 0.12, LRAsymMax: 65.0, LivenessMin: 0.85,
		SimilarityMin: 0.40, ReplayCosMax: 0.996, RollingAnchorMin: 0.65, DuplicateFaceMin: 0.40,
	}
}

// LoadThresholds = defaults overridden by env vars (e.g. from thresholds.env after calibration).
func LoadThresholds() (Thresholds, error) {
	t := DefaultThresholds()
	v := reflect.ValueOf(&t).Elem()
	for i := 0; i < v.NumField(); i++ {
		key := v.Type().Field(i).Tag.Get("env")
		if s := os.Getenv(key); s != "" {
			f, err := strconv.ParseFloat(s, 64)
			if err != nil {
				return t, &strconv.NumError{Func: key, Num: s, Err: err}
			}
			v.Field(i).SetFloat(f)
		}
	}
	return t, nil
}

// Reject is a gate failure: HTTP status + error code (spec.md §6).
type Reject struct {
	Status int    `json:"status"`
	Code   string `json:"code"`
}

// EvaluateLocal applies Tahap 1–3 gates in spec order; nil = all passed.
// Tahap 4–5 (match/replay) need the DB and live in the server.
func EvaluateLocal(m *Metrics, t Thresholds) *Reject {
	switch {
	case m.FaceIoU < t.FaceIoUMin:
		return &Reject{422, "UNSTABLE_CAPTURE"}
	case m.MADFace < t.MADFaceMin || m.LandmarkShiftPx < t.LMShiftMinPx:
		return &Reject{403, "STATIC_FEED_DETECTED"}
	case m.MADFace > t.MADFaceMax:
		return &Reject{422, "UNSTABLE_CAPTURE"}
	case m.Blur < t.BlurMin:
		return &Reject{422, "BLURRY_IMAGE"}
	case m.LumaMean < t.LumaMin || m.LumaMean > t.LumaMax || m.LumaStd < t.LumaStdMin:
		return &Reject{422, "POOR_LIGHTING"}
	case m.GlareRatio > t.GlareRatioMax:
		return &Reject{422, "GLARE_DETECTED"}
	case m.LRAsymmetry > t.LRAsymMax:
		return &Reject{422, "UNEVEN_LIGHTING"}
	case m.Liveness < t.LivenessMin:
		return &Reject{403, "SPOOF_REJECTED"}
	}
	return nil
}
