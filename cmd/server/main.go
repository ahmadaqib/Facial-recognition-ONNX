// Command server: face attendance API (spec.md v6) + static test UI (web/dist).
//
// Test-harness note: employee_id comes from the request body (no auth). Real auth/session handling
// and geofence checks are [v5] and out of scope for this calibration build.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"runtime"
	"sort"
	"strconv"
	"time"

	"github.com/ahmadaqib/Facial-recognition-ONNX/internal/face"
	"github.com/ahmadaqib/Facial-recognition-ONNX/migrations"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type server struct {
	db        *pgxpool.Pool
	pool      *face.Pool
	th        face.Thresholds
	logOnly   bool   // CALIBRATION_MODE=log_only: CHECK_* gates are computed+logged, not enforced
	debug     bool   // DEBUG_RESPONSE=1: include raw metrics in responses
	framesDir string // SAVE_FRAMES_DIR: save every attempt as PNG pair (golden fixtures / review)
	tz        string
	postAudit bool
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	workers, _ := strconv.Atoi(env("FACE_WORKERS", strconv.Itoa(runtime.NumCPU())))
	th, err := face.LoadThresholds()
	if err != nil {
		log.Fatal(err)
	}
	if err := face.Init(env("ORT_LIB", "/opt/homebrew/lib/libonnxruntime.dylib")); err != nil {
		log.Fatal("onnxruntime: ", err)
	}
	pool, err := face.NewPool(env("MODELS_DIR", "models"), workers)
	if err != nil {
		log.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(env("DATABASE_URL", "postgres:///facerecog?host=/tmp"))
	if err != nil {
		log.Fatal(err)
	}
	cfg.MaxConns = int32(workers*2 + 4) // verify holds a conn (advisory xact lock) while analyzing
	ctx := context.Background()
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		log.Fatal(err)
	}
	if err := migrate(ctx, db); err != nil {
		log.Fatal("migrate: ", err)
	}
	s := &server{
		db: db, pool: pool, th: th,
		logOnly:   env("CALIBRATION_MODE", "enforce") == "log_only",
		debug:     env("DEBUG_RESPONSE", "0") == "1",
		framesDir: os.Getenv("SAVE_FRAMES_DIR"),
		tz:        env("OFFICE_TZ", "UTC"),
		postAudit: env("ROLLOUT_POST_AUDIT", "1") == "1",
	}
	if s.framesDir != "" {
		if err := os.MkdirAll(s.framesDir, 0o755); err != nil {
			log.Fatal(err)
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/config", s.getConfig)
	mux.HandleFunc("GET /api/v1/employees", s.listEmployees)
	mux.HandleFunc("POST /api/v1/employees", s.createEmployee)
	mux.HandleFunc("POST /api/v1/kiosks", s.createKiosk)
	mux.HandleFunc("POST /api/v1/face/challenges", s.createChallenge)
	mux.HandleFunc("POST /api/v1/face/verify", s.verify)
	mux.HandleFunc("GET /api/v1/logs", s.listLogs)
	mux.HandleFunc("PATCH /api/v1/logs/{id}", s.labelLog)
	mux.HandleFunc("GET /api/v1/stats", s.stats)
	mux.Handle("/", http.FileServer(http.Dir(env("WEB_DIR", "web/dist"))))

	addr := ":" + env("PORT", "8080")
	log.Printf("listening %s workers=%d mode=%s", addr, workers, map[bool]string{true: "log_only", false: "enforce"}[s.logOnly])
	if cert, key := os.Getenv("TLS_CERT"), os.Getenv("TLS_KEY"); cert != "" {
		// phones need HTTPS for getUserMedia/geolocation (e.g. mkcert certs for the LAN IP)
		log.Fatal(http.ListenAndServeTLS(addr, cert, key, mux))
	}
	log.Fatal(http.ListenAndServe(addr, mux))
}

func migrate(ctx context.Context, db *pgxpool.Pool) error {
	if _, err := db.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW())`); err != nil {
		return err
	}
	names, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, n := range names {
		var done bool
		if err := db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE name=$1)`, n).Scan(&done); err != nil {
			return err
		}
		if done {
			continue
		}
		sql, _ := migrations.FS.ReadFile(n)
		err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_migrations(name) VALUES ($1)`, n)
			return err
		})
		if err != nil {
			return fmt.Errorf("%s: %w", n, err)
		}
		log.Printf("migrated %s", n)
	}
	return nil
}

// ---- helpers -------------------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func errJSON(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

func readJSON(r *http.Request, v any) error {
	return json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<16)).Decode(v)
}

// ---- simple handlers -------------------------------------------------------------

func (s *server) getConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"thresholds": s.th, "log_only": s.logOnly, "debug": s.debug, "max_side": face.MaxSide})
}

func (s *server) createEmployee(w http.ResponseWriter, r *http.Request) {
	var in struct{ Name string }
	if err := readJSON(r, &in); err != nil || in.Name == "" || len(in.Name) > 100 {
		errJSON(w, 400, "INVALID_NAME")
		return
	}
	var id string
	if err := s.db.QueryRow(r.Context(), `INSERT INTO employees(name) VALUES ($1) RETURNING id`, in.Name).Scan(&id); err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, 201, map[string]string{"id": id, "name": in.Name})
}

func (s *server) listEmployees(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(), `
		SELECT e.id, e.name,
		       (SELECT count(*) FROM face_templates t WHERE t.employee_id=e.id AND t.slot='ANCHOR'),
		       EXISTS(SELECT 1 FROM face_templates t WHERE t.employee_id=e.id AND t.slot='ADAPTIVE_ROLLING'),
		       COALESCE(p.requires_post_audit, false)
		FROM employees e LEFT JOIN face_profiles p ON p.employee_id=e.id ORDER BY e.created_at`)
	if err != nil {
		s.internal(w, err)
		return
	}
	type emp struct {
		ID                string `json:"id"`
		Name              string `json:"name"`
		Anchors           int    `json:"anchors"`
		HasRolling        bool   `json:"has_rolling"`
		RequiresPostAudit bool   `json:"requires_post_audit"`
	}
	out := []emp{}
	for rows.Next() {
		var e emp
		if err := rows.Scan(&e.ID, &e.Name, &e.Anchors, &e.HasRolling, &e.RequiresPostAudit); err != nil {
			s.internal(w, err)
			return
		}
		out = append(out, e)
	}
	writeJSON(w, 200, out)
}

func (s *server) createKiosk(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DeviceID     string `json:"device_id"`
		LocationName string `json:"location_name"`
	}
	if err := readJSON(r, &in); err != nil || in.DeviceID == "" || len(in.DeviceID) > 128 || in.LocationName == "" || len(in.LocationName) > 100 {
		errJSON(w, 400, "INVALID_KIOSK")
		return
	}
	_, err := s.db.Exec(r.Context(), `INSERT INTO face_registered_kiosks(device_id, location_name) VALUES ($1,$2)
		ON CONFLICT (device_id) DO UPDATE SET location_name=EXCLUDED.location_name, is_active=TRUE`, in.DeviceID, in.LocationName)
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, 201, in)
}

func (s *server) createChallenge(w http.ResponseWriter, r *http.Request) {
	var in struct {
		EmployeeID string   `json:"employee_id"`
		Purpose    string   `json:"purpose"`
		Lat        *float64 `json:"lat"`
		Lng        *float64 `json:"lng"`
		AccuracyM  *float64 `json:"accuracy_m"`
	}
	if err := readJSON(r, &in); err != nil {
		errJSON(w, 400, "INVALID_BODY")
		return
	}
	ttl := map[string]int{"ENROLL": 45, "CHECK_IN": 30, "CHECK_OUT": 30}[in.Purpose]
	if ttl == 0 {
		errJSON(w, 400, "INVALID_PURPOSE")
		return
	}
	// GPS-first (spec §2.1): check-in/out challenges require a locked location
	if in.Purpose != "ENROLL" && (in.Lat == nil || in.Lng == nil || *in.Lat < -90 || *in.Lat > 90 || *in.Lng < -180 || *in.Lng > 180) {
		errJSON(w, 400, "GPS_REQUIRED")
		return
	}
	var id string
	var created, expires time.Time
	err := s.db.QueryRow(r.Context(), `
		INSERT INTO face_challenges(employee_id, purpose, lat, lng, accuracy_m, expires_at)
		VALUES ($1,$2,$3,$4,$5, NOW() + make_interval(secs => $6))
		RETURNING id, created_at, expires_at`, in.EmployeeID, in.Purpose, in.Lat, in.Lng, in.AccuracyM, ttl).
		Scan(&id, &created, &expires)
	if err != nil {
		errJSON(w, 404, "EMPLOYEE_NOT_FOUND")
		return
	}
	writeJSON(w, 201, map[string]any{"challenge_id": id, "created_at": created, "expires_at": expires})
}

func (s *server) listLogs(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.Query(r.Context(), `
		SELECT l.id, e.name, l.purpose, l.status, l.error_code, l.would_reject_code, l.label,
		       l.liveness_score, l.similarity_score, l.blur_score, l.mad_face, l.landmark_shift_px,
		       l.luma_mean, l.luma_std, l.glare_ratio, l.lr_asymmetry, l.processing_ms,
		       l.multi_account_device_alert, l.challenge_created_at, l.created_at
		FROM face_verification_logs l JOIN employees e ON e.id=l.employee_id
		ORDER BY l.created_at DESC LIMIT $1`, limit)
	if err != nil {
		s.internal(w, err)
		return
	}
	out, err := pgx.CollectRows(rows, pgx.RowToMap)
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *server) labelLog(w http.ResponseWriter, r *http.Request) {
	var in struct{ Label *string }
	if err := readJSON(r, &in); err != nil || (in.Label != nil && *in.Label != "genuine" && *in.Label != "spoof") {
		errJSON(w, 400, "INVALID_LABEL")
		return
	}
	tag, err := s.db.Exec(r.Context(), `UPDATE face_verification_logs SET label=$2 WHERE id=$1`, r.PathValue("id"), in.Label)
	if err != nil || tag.RowsAffected() == 0 {
		errJSON(w, 404, "LOG_NOT_FOUND")
		return
	}
	w.WriteHeader(204)
}

// stats: accuracy on labelled CHECK_* attempts. "rejected" = enforced error or log-only would_reject.
func (s *server) stats(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(), `
		SELECT label, COALESCE(error_code, would_reject_code, 'PASS') AS outcome, count(*),
		       COALESCE(avg(processing_ms),0)::float8
		FROM face_verification_logs
		WHERE label IS NOT NULL AND purpose <> 'ENROLL'
		GROUP BY 1, 2 ORDER BY 1, 3 DESC`)
	if err != nil {
		s.internal(w, err)
		return
	}
	type agg struct {
		Total    int            `json:"total"`
		Passed   int            `json:"passed"`
		ByCode   map[string]int `json:"by_outcome"`
		AvgMs    float64        `json:"avg_processing_ms"`
		RateName string         `json:"rate_name"`
		Rate     float64        `json:"rate"`
	}
	res := map[string]*agg{
		"genuine": {ByCode: map[string]int{}, RateName: "FRR (genuine ditolak)"},
		"spoof":   {ByCode: map[string]int{}, RateName: "Spoof lolos"},
	}
	for rows.Next() {
		var label, outcome string
		var n int
		var ms float64
		if err := rows.Scan(&label, &outcome, &n, &ms); err != nil {
			s.internal(w, err)
			return
		}
		a := res[label]
		a.Total += n
		a.ByCode[outcome] = n
		a.AvgMs += ms * float64(n)
		if outcome == "PASS" {
			a.Passed += n
		}
	}
	for label, a := range res {
		if a.Total > 0 {
			a.AvgMs /= float64(a.Total)
			if label == "genuine" {
				a.Rate = float64(a.Total-a.Passed) / float64(a.Total)
			} else {
				a.Rate = float64(a.Passed) / float64(a.Total)
			}
		}
	}
	writeJSON(w, 200, res)
}

func (s *server) internal(w http.ResponseWriter, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	log.Printf("internal error: %v", err)
	errJSON(w, 500, "INTERNAL")
}
