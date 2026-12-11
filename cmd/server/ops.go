package main

import (
	"context"
	"crypto/subtle"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

// withToken requires "Authorization: Bearer <API_TOKEN>" on /api/* when a token is configured.
// Static UI and /healthz stay open so the UI can load and ask for the token.
func withToken(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") &&
			subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			errJSON(w, 401, "UNAUTHORIZED")
			return
		}
		next.ServeHTTP(w, r)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// accessLog: one line per API request (method, path, status, latency). Static files are not logged.
func accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		t := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(sw, r)
		log.Printf("%s %s %d %dms", r.Method, r.URL.Path, sw.status, time.Since(t).Milliseconds())
	})
}

func (s *server) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.db.Ping(ctx); err != nil {
		errJSON(w, 503, "DB_UNAVAILABLE")
		return
	}
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

func healthcheck() int {
	c := http.Client{Timeout: 3 * time.Second}
	r, err := c.Get("http://127.0.0.1:" + env("PORT", "8080") + "/healthz")
	if err != nil || r.StatusCode != 200 {
		return 1
	}
	return 0
}

// retentionLoop drops biometric embeddings from old logs (they are only needed for the 7-day replay check).
// Scores stay for calibration; saved frames (SAVE_FRAMES_DIR) older than the same window are deleted too.
func (s *server) retentionLoop(ctx context.Context, days int) {
	for {
		tag, err := s.db.Exec(ctx, `UPDATE face_verification_logs SET embedding=NULL
			WHERE embedding IS NOT NULL AND created_at < NOW() - make_interval(days => $1)`, days)
		if err != nil {
			log.Print("retention: ", err)
		} else if tag.RowsAffected() > 0 {
			log.Printf("retention: cleared %d embeddings older than %d days", tag.RowsAffected(), days)
		}
		if s.framesDir != "" {
			cutoff := time.Now().AddDate(0, 0, -days)
			if entries, err := os.ReadDir(s.framesDir); err == nil {
				for _, e := range entries {
					if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
						_ = os.Remove(s.framesDir + string(os.PathSeparator) + e.Name())
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Hour):
		}
	}
}

// isUUID validates the canonical 8-4-4-4-12 hex form; IDs are lower-cased by the caller so the
// per-employee advisory-lock key is stable.
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f'):
			return false
		}
	}
	return true
}
