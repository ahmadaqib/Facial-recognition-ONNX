// Command loadtest: morning-burst load test for Gate G3 (spec.md §7).
//
// Creates N employees, enrolls each with the same fixture face, then fires challenge+verify pairs at a
// fixed rate. The server must run with DUPLICATE_FACE_MIN=2 (one face, many employees) on a throwaway DB.
// Repeated frames end in 403 REPLAY_DETECTED after the first check-in: expected, the full pipeline still runs.
//
//	go run ./cmd/loadtest -rps 25 -duration 10m -pid $(pgrep -f bin/server)
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	api      = flag.String("api", "http://localhost:8080/api/v1", "API base URL")
	token    = flag.String("token", os.Getenv("API_TOKEN"), "API token (if the server uses API_TOKEN)")
	rps      = flag.Float64("rps", 25, "verify requests per second")
	duration = flag.Duration("duration", time.Minute, "test duration")
	nEmp     = flag.Int("employees", 50, "employees (requests rotate over them; keep >= rps*2 to avoid 429)")
	fx       = flag.String("fixtures", "internal/face/testdata/golden", "dir with smoke_prev.png / smoke_main.png")
	pid      = flag.Int("pid", 0, "server PID to sample RSS (Cgo leak check), optional")
	client   = &http.Client{Timeout: 30 * time.Second}
)

func call(method, path string, body io.Reader, ctype string, hdr map[string]string) (int, []byte, error) {
	req, err := http.NewRequest(method, *api+path, body)
	if err != nil {
		return 0, nil, err
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if *token != "" {
		req.Header.Set("Authorization", "Bearer "+*token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	r, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	return r.StatusCode, b, err
}

func postJSON(path string, v any, out any) error {
	b, _ := json.Marshal(v)
	st, body, err := call("POST", path, bytes.NewReader(b), "application/json", nil)
	if err != nil {
		return err
	}
	if st != 201 {
		return fmt.Errorf("%s: %d %s", path, st, body)
	}
	return json.Unmarshal(body, out)
}

func verify(emp, purpose string, prev, main []byte) (int, string, time.Duration, error) {
	var ch struct {
		ChallengeID string `json:"challenge_id"`
	}
	if err := postJSON("/face/challenges", map[string]any{"employee_id": emp, "purpose": purpose, "lat": -6.2, "lng": 106.8}, &ch); err != nil {
		return 0, "", 0, err
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("employee_id", emp)
	_ = mw.WriteField("challenge_id", ch.ChallengeID)
	_ = mw.WriteField("frame_gap_ms", "250")
	for name, data := range map[string][]byte{"frame_prev": prev, "frame_main": main} {
		w, _ := mw.CreateFormFile(name, name+".png")
		_, _ = w.Write(data)
	}
	_ = mw.Close()
	t := time.Now()
	st, body, err := call("POST", "/face/verify", &buf, mw.FormDataContentType(),
		map[string]string{"Idempotency-Key": fmt.Sprintf("lt-%d", time.Now().UnixNano())})
	var res struct{ Error, Status string }
	_ = json.Unmarshal(body, &res)
	return st, res.Error + res.Status, time.Since(t), err
}

func rssMB(pid int) float64 {
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0
	}
	kb, _ := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	return kb / 1024
}

func pct(d []time.Duration, p float64) time.Duration {
	if len(d) == 0 {
		return 0
	}
	return d[min(len(d)-1, int(float64(len(d))*p))]
}

func main() {
	flag.Parse()
	prev, err := os.ReadFile(filepath.Join(*fx, "smoke_prev.png"))
	if err != nil {
		log.Fatal("fixtures: ", err, " (create them with python/golden.py --variants)")
	}
	main_, err := os.ReadFile(filepath.Join(*fx, "smoke_main.png"))
	if err != nil {
		log.Fatal(err)
	}

	log.Printf("setup: %d employees", *nEmp)
	emps := make([]string, *nEmp)
	for i := range emps {
		var e struct{ ID string }
		if err := postJSON("/employees", map[string]string{"name": fmt.Sprintf("loadtest-%d", i)}, &e); err != nil {
			log.Fatal(err)
		}
		if st, code, _, err := verify(e.ID, "ENROLL", prev, main_); err != nil || st != 200 {
			log.Fatalf("enroll %d: %d %s %v (run the server with DUPLICATE_FACE_MIN=2)", i, st, code, err)
		}
		emps[i] = e.ID
	}

	var mu sync.Mutex
	var lat []time.Duration
	codes := map[string]int{}
	var wg sync.WaitGroup
	rss0 := 0.0
	if *pid > 0 {
		rss0 = rssMB(*pid)
	}
	log.Printf("run: %.0f rps for %s", *rps, *duration)
	tick := time.NewTicker(time.Duration(float64(time.Second) / *rps))
	end := time.After(*duration)
	start := time.Now()
	i := 0
loop:
	for {
		select {
		case <-end:
			break loop
		case <-tick.C:
			emp := emps[i%len(emps)]
			i++
			wg.Add(1)
			go func() {
				defer wg.Done()
				st, code, d, err := verify(emp, "CHECK_IN", prev, main_)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					codes["client_error"]++
					return
				}
				lat = append(lat, d)
				codes[fmt.Sprintf("%d %s", st, code)]++
			}()
		}
	}
	tick.Stop()
	wg.Wait()
	el := time.Since(start)

	sort.Slice(lat, func(a, b int) bool { return lat[a] < lat[b] })
	fmt.Printf("\nrequests=%d in %s (%.1f rps)\n", len(lat), el.Round(time.Second), float64(len(lat))/el.Seconds())
	fmt.Printf("verify latency p50=%s p95=%s p99=%s max=%s\n",
		pct(lat, .5).Round(time.Millisecond), pct(lat, .95).Round(time.Millisecond),
		pct(lat, .99).Round(time.Millisecond), pct(lat, 1).Round(time.Millisecond))
	keys := make([]string, 0, len(codes))
	for k := range codes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fivexx := 0
	for _, k := range keys {
		fmt.Printf("  %-40s %d\n", k, codes[k])
		if strings.HasPrefix(k, "5") || k == "client_error" {
			fivexx += codes[k]
		}
	}
	if *pid > 0 {
		fmt.Printf("server RSS: start=%.0f MB end=%.0f MB\n", rss0, rssMB(*pid))
	}
	pass := fivexx == 0 && pct(lat, .95) <= 2500*time.Millisecond
	fmt.Printf("Gate G3 (p95 <= 2.5s, no 5xx): %v\n", map[bool]string{true: "PASS", false: "FAIL"}[pass])
	if !pass {
		os.Exit(1)
	}
}
