package main

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ahmadaqib/Facial-recognition-ONNX/internal/face"

	"github.com/jackc/pgx/v5"
)

const maxFrameBytes = 2 << 20

// verify implements spec.md §3.2. Order is mandatory: lock → idempotency → atomic claim → pipeline → log.
func (s *server) verify(w http.ResponseWriter, r *http.Request) {
	select { // shed load before reading the body: overload must not turn into unbounded memory
	case s.inflight <- struct{}{}:
		defer func() { <-s.inflight }()
	default:
		w.Header().Set("Retry-After", "1")
		errJSON(w, 503, "BUSY")
		return
	}
	ctx := r.Context()
	key := r.Header.Get("Idempotency-Key")
	deviceID := r.Header.Get("X-Device-Id")
	if key == "" || len(key) > 128 || len(deviceID) > 128 {
		errJSON(w, 400, "IDEMPOTENCY_KEY_REQUIRED")
		return
	}
	// cap the whole body: ParseMultipartForm alone spills oversized parts to temp files without limit
	r.Body = http.MaxBytesReader(w, r.Body, 2*maxFrameBytes+1<<16)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		errJSON(w, 400, "INVALID_MULTIPART")
		return
	}
	defer r.MultipartForm.RemoveAll()
	empID, chID := strings.ToLower(r.FormValue("employee_id")), strings.ToLower(r.FormValue("challenge_id"))
	if !isUUID(empID) || !isUUID(chID) {
		errJSON(w, 400, "INVALID_ID")
		return
	}
	gapMs, _ := strconv.Atoi(r.FormValue("frame_gap_ms"))
	var label *string
	if l := r.FormValue("label"); l == "genuine" || l == "spoof" {
		label = &l
	}
	// decode before taking the lock: bad input never consumes a challenge
	prev, err := readFrame(r, "frame_prev")
	if err != nil {
		errJSON(w, 400, err.Error())
		return
	}
	main, err := readFrame(r, "frame_main")
	if err != nil {
		errJSON(w, 400, err.Error())
		return
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		s.internal(w, err)
		return
	}
	defer tx.Rollback(context.Background())

	// 1) per-employee concurrency lock (transaction-scoped: released on commit/rollback/crash)
	var locked bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1, 0))`, empID).Scan(&locked); err != nil {
		s.internal(w, err)
		return
	}
	if !locked {
		errJSON(w, 429, "CONCURRENT_REQUEST")
		return
	}

	// 2) idempotency: replay stored response, never touch face_challenges
	var stStatus int
	var stBody json.RawMessage
	err = tx.QueryRow(ctx, `SELECT response_status, response_body FROM face_verification_logs
		WHERE employee_id=$1::uuid AND idempotency_key=$2`, empID, key).Scan(&stStatus, &stBody)
	if err == nil {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Idempotent-Replay", "true")
		w.WriteHeader(stStatus)
		_, _ = w.Write(stBody)
		return
	} else if !errors.Is(err, pgx.ErrNoRows) {
		s.internal(w, err)
		return
	}

	// 3) atomic claim
	var chCreated time.Time
	var purpose string
	err = tx.QueryRow(ctx, `UPDATE face_challenges SET consumed_at=NOW()
		WHERE id=$1::uuid AND employee_id=$2::uuid AND consumed_at IS NULL AND expires_at > clock_timestamp()
		RETURNING created_at, purpose`, chID, empID).Scan(&chCreated, &purpose)
	if errors.Is(err, pgx.ErrNoRows) {
		errJSON(w, 410, "CHALLENGE_EXPIRED_OR_USED")
		return
	} else if err != nil {
		s.internal(w, err)
		return
	}

	// 4) pipeline
	t0 := time.Now()
	qctx, qcancel := context.WithTimeout(ctx, s.queueWait)
	m, aerr := s.pool.Analyze(qctx, prev, main)
	qcancel()
	if errors.Is(aerr, context.DeadlineExceeded) { // all workers busy: rollback keeps the challenge usable
		w.Header().Set("Retry-After", "1")
		errJSON(w, 503, "BUSY")
		return
	}
	if aerr != nil && !errors.Is(aerr, face.ErrNoFace) && !errors.Is(aerr, face.ErrMultipleFaces) && !errors.Is(aerr, face.ErrFrameTooLarge) {
		s.internal(w, aerr) // rollback: challenge stays unclaimed, client may retry
		return
	}
	d, err := s.decide(ctx, tx, empID, purpose, m, aerr)
	if err != nil {
		s.internal(w, err)
		return
	}
	procMs := int(time.Since(t0).Milliseconds())

	// side effects on success
	var alert bool
	if d.pass {
		if purpose == "ENROLL" {
			_, err = tx.Exec(ctx, `INSERT INTO face_profiles(employee_id, requires_post_audit) VALUES ($1,$2)
				ON CONFLICT (employee_id) DO UPDATE SET updated_at=NOW()`, empID, s.postAudit)
			if err == nil {
				_, err = tx.Exec(ctx, `INSERT INTO face_templates(employee_id, slot, embedding) VALUES ($1,'ANCHOR',$2)`, empID, m.Embedding)
			}
		} else if d.rejectWould == nil && d.anchorMax >= s.th.RollingAnchorMin {
			// anti-drift: score vs ANCHORS only; max 1 update / 14 days
			_, err = tx.Exec(ctx, `INSERT INTO face_templates(employee_id, slot, embedding) VALUES ($1,'ADAPTIVE_ROLLING',$2)
				ON CONFLICT (employee_id) WHERE slot='ADAPTIVE_ROLLING' DO UPDATE
				SET embedding=EXCLUDED.embedding, updated_at=NOW()
				WHERE face_templates.updated_at < NOW() - INTERVAL '14 days'`, empID, m.Embedding)
		}
		if err != nil {
			s.internal(w, err)
			return
		}
		if purpose != "ENROLL" && deviceID != "" {
			err = tx.QueryRow(ctx, `SELECT EXISTS(
				SELECT 1 FROM face_verification_logs
				WHERE device_id=$1 AND employee_id<>$2::uuid AND status='VERIFIED'
				  AND created_at >= (date_trunc('day', NOW() AT TIME ZONE $3) AT TIME ZONE $3))
				AND NOT EXISTS(SELECT 1 FROM face_registered_kiosks WHERE device_id=$1 AND is_active)`,
				deviceID, empID, s.tz).Scan(&alert)
			if err != nil {
				s.internal(w, err)
				return
			}
		}
	}

	// 5) log + stored response (verified_at = PG clock_timestamp)
	var logID string
	var verifiedAt time.Time
	if err := tx.QueryRow(ctx, `SELECT gen_random_uuid()::text, clock_timestamp()`).Scan(&logID, &verifiedAt); err != nil {
		s.internal(w, err)
		return
	}
	status, body := s.response(d, purpose, logID, chCreated, verifiedAt, m)
	bodyJSON, _ := json.Marshal(body)
	logStatus := "REJECTED"
	if d.pass {
		logStatus = map[bool]string{true: "ENROLLED", false: "VERIFIED"}[purpose == "ENROLL"]
	}
	var errCode, wouldCode *string
	if d.reject != nil {
		errCode = &d.reject.Code
	}
	if d.rejectWould != nil {
		wouldCode = &d.rejectWould.Code
	}
	var mp *face.Metrics
	if m != nil {
		mp = m
	} else {
		mp = &face.Metrics{}
	}
	nz := func(v float64) *float64 { // NULL when the metric was never computed
		if m == nil {
			return nil
		}
		return &v
	}
	var emb []float32
	if m != nil {
		emb = m.Embedding
	}
	var sim *float64
	if d.simOK {
		sim = &d.similarity
	}
	_, err = tx.Exec(ctx, `INSERT INTO face_verification_logs(
			id, employee_id, challenge_id, idempotency_key, purpose, status, error_code, would_reject_code,
			response_status, response_body, liveness_score, similarity_score, blur_score, embedding,
			device_id, multi_account_device_alert, challenge_created_at, glare_ratio, landmark_shift_px,
			mad_face, face_iou, iod_px, frame_gap_ms, luma_mean, luma_std, lr_asymmetry,
			client_user_agent, label, processing_ms, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,NULLIF($15,''),$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29,$30)`,
		logID, empID, chID, key, purpose, logStatus, errCode, wouldCode,
		status, bodyJSON, nz(mp.Liveness), sim, nz(mp.Blur), emb,
		deviceID, alert, chCreated, nz(mp.GlareRatio), nz(mp.LandmarkShiftPx),
		nz(mp.MADFace), nz(mp.FaceIoU), nz(mp.IODPx), gapMs, nz(mp.LumaMean), nz(mp.LumaStd), nz(mp.LRAsymmetry),
		r.UserAgent(), label, procMs, verifiedAt)
	if err != nil {
		s.internal(w, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.internal(w, err)
		return
	}
	if s.framesDir != "" {
		savePNG(filepath.Join(s.framesDir, logID+"_prev.png"), prev)
		savePNG(filepath.Join(s.framesDir, logID+"_main.png"), main)
	}
	writeJSON(w, status, body)
}

type decision struct {
	pass        bool
	reject      *face.Reject // enforced rejection
	rejectWould *face.Reject // gate failure (enforced or, in log_only, only recorded)
	similarity  float64
	simOK       bool
	anchorMax   float64
	replayMax   float64
}

// decide applies Tahap 1–5. All scores are computed even after the first failing gate (calibration data).
func (s *server) decide(ctx context.Context, tx pgx.Tx, empID, purpose string, m *face.Metrics, aerr error) (decision, error) {
	var d decision
	if aerr != nil { // no usable face: never overridable by log_only
		code := aerr.Error()
		d.reject = &face.Reject{Status: 422, Code: code}
		if errors.Is(aerr, face.ErrFrameTooLarge) {
			d.reject.Status = 400
		}
		d.rejectWould = d.reject
		return d, nil
	}
	gate := face.EvaluateLocal(m, s.th)

	if purpose == "ENROLL" {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM face_templates WHERE employee_id=$1::uuid AND slot='ANCHOR'`, empID).Scan(&n); err != nil {
			return d, err
		}
		if gate == nil && n >= 3 {
			gate = &face.Reject{Status: 409, Code: "ENROLL_LIMIT"}
		}
		if gate == nil && s.th.DuplicateFaceMin <= 1 {
			// one face must not be enrolled under two employees (buddy punching via a second account)
			var other float64
			if err := tx.QueryRow(ctx, `SELECT COALESCE(max(
					(SELECT sum(a*b) FROM unnest(embedding, $2::real[]) AS t(a, b))), 0)
				FROM face_templates WHERE slot='ANCHOR' AND employee_id<>$1::uuid`, empID, m.Embedding).Scan(&other); err != nil {
				return d, err
			}
			if other >= s.th.DuplicateFaceMin {
				gate = &face.Reject{Status: 409, Code: "DUPLICATE_FACE"}
			}
		}
		d.reject, d.rejectWould, d.pass = gate, gate, gate == nil // enrollment always enforced
		return d, nil
	}

	// Tahap 4: match vs all templates; anchorMax separately (anti-drift rule)
	rows, err := tx.Query(ctx, `SELECT slot, embedding FROM face_templates WHERE employee_id=$1::uuid`, empID)
	if err != nil {
		return d, err
	}
	var slot string
	var e []float32
	_, err = pgx.ForEachRow(rows, []any{&slot, &e}, func() error {
		c := face.Cosine(m.Embedding, e)
		if !d.simOK || c > d.similarity {
			d.similarity = c
		}
		d.simOK = true
		if slot == "ANCHOR" && c > d.anchorMax {
			d.anchorMax = c
		}
		return nil
	})
	if err != nil {
		return d, err
	}
	// Tahap 5: near-identity replay vs last 20 VERIFIED in 7 days
	rows, err = tx.Query(ctx, `SELECT embedding FROM face_verification_logs
		WHERE employee_id=$1::uuid AND status='VERIFIED' AND embedding IS NOT NULL AND created_at > NOW() - INTERVAL '7 days'
		ORDER BY created_at DESC LIMIT 20`, empID)
	if err != nil {
		return d, err
	}
	_, err = pgx.ForEachRow(rows, []any{&e}, func() error {
		d.replayMax = max(d.replayMax, face.Cosine(m.Embedding, e))
		return nil
	})
	if err != nil {
		return d, err
	}

	switch {
	case !d.simOK:
		d.reject = &face.Reject{Status: 409, Code: "NOT_ENROLLED"} // not a gate: always enforced
		d.rejectWould = d.reject
		return d, nil
	case gate != nil:
	case d.similarity < s.th.SimilarityMin:
		gate = &face.Reject{Status: 403, Code: "FACE_MISMATCH"}
	case d.replayMax >= s.th.ReplayCosMax:
		gate = &face.Reject{Status: 403, Code: "REPLAY_DETECTED"}
	}
	d.rejectWould = gate
	if !s.logOnly {
		d.reject = gate
	}
	d.pass = d.reject == nil
	return d, nil
}

func (s *server) response(d decision, purpose, logID string, chCreated, verifiedAt time.Time, m *face.Metrics) (int, map[string]any) {
	body := map[string]any{"log_id": logID, "challenge_created_at": chCreated, "verified_at": verifiedAt}
	status := 200
	if d.reject != nil {
		status = d.reject.Status
		code := d.reject.Code
		if status == 403 && !s.debug {
			code = "VERIFICATION_FAILED" // spec §6: 403 is generic to the user; detail is in the log
		}
		body["error"] = code
	} else {
		body["status"] = map[bool]string{true: "ENROLLED", false: "VERIFIED"}[purpose == "ENROLL"]
		if d.simOK {
			body["similarity"] = d.similarity
		}
	}
	if d.rejectWould != nil && d.reject == nil {
		body["would_reject"] = d.rejectWould // log_only mode
	}
	if s.debug && m != nil {
		body["metrics"] = m
		body["anchor_max"] = d.anchorMax
		body["replay_max"] = d.replayMax
		if d.simOK {
			body["similarity"] = d.similarity
		}
		if d.rejectWould != nil {
			body["gate"] = d.rejectWould
		}
	}
	return status, body
}

func readFrame(r *http.Request, field string) (*face.BGR, error) {
	f, _, err := r.FormFile(field)
	if err != nil {
		return nil, errors.New("MISSING_" + field)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFrameBytes+1))
	if err != nil || len(b) > maxFrameBytes {
		return nil, errors.New("FRAME_TOO_LARGE")
	}
	img, err := face.Decode(b)
	if errors.Is(err, face.ErrFrameTooLarge) {
		return nil, err
	} else if err != nil {
		return nil, errors.New("BAD_FRAME")
	}
	return img, nil
}

func savePNG(path string, m *face.BGR) {
	img := image.NewRGBA(image.Rect(0, 0, m.W, m.H))
	for i := 0; i < m.W*m.H; i++ {
		img.Pix[i*4], img.Pix[i*4+1], img.Pix[i*4+2], img.Pix[i*4+3] = m.Pix[i*3+2], m.Pix[i*3+1], m.Pix[i*3], 255
	}
	f, err := os.Create(path)
	if err != nil {
		return
	}
	defer f.Close()
	_ = png.Encode(f, img)
}
