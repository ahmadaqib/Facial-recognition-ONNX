# Face Attendance — v6 vertical slice

Go API (`internal/face` + `cmd/server`), Python reference/golden/calibration (`python/`), Svelte test UI (`web/`).
Spec: [spec.md](spec.md) · Product: [prd.md](prd.md)

**Windows:** lihat [docs/WINDOWS.md](docs/WINDOWS.md). Langkah di bawah untuk macOS (Homebrew); di Linux sama, kecuali ONNX Runtime diambil dari rilis GitHub dan `ORT_LIB` diarahkan ke `libonnxruntime.so`.

## Prasyarat (macOS)
```bash
brew install onnxruntime postgresql@17
pip3 install -r python/requirements.txt
createdb -h /tmp facerecog
```
Model ONNX tidak di-commit. Download dan verifikasi checksum:
```bash
./scripts/download_models.sh
```
Sumber: YuNet & SFace dari OpenCV Zoo; MiniFASNetV2 hasil konversi ONNX komunitas dari bobot Silent-Face-Anti-Spoofing (minivision-ai). Cek lisensi masing-masing upstream.

## Jalankan
```bash
(cd web && npm install && npm run build)
go build -o bin/server ./cmd/server
DEBUG_RESPONSE=1 CALIBRATION_MODE=log_only SAVE_FRAMES_DIR=data/frames ./bin/server
```
Buka http://localhost:8080. Migrasi SQL jalan otomatis saat start.

| Env | Default | Arti |
|---|---|---|
| `DATABASE_URL` | `postgres:///facerecog?host=/tmp` | |
| `CALIBRATION_MODE` | `enforce` | `log_only` = gate CHECK_* hanya dicatat (`would_reject_code`), tidak menolak. Enroll selalu enforce |
| `DEBUG_RESPONSE` | `0` | `1` = skor mentah di respons + kode 403 asli (wajib untuk UI uji) |
| `SAVE_FRAMES_DIR` | – | simpan setiap percobaan sebagai `<log_id>_{prev,main}.png` |
| `FACE_WORKERS` | `GOMAXPROCS` (sadar limit CPU container) | ukuran worker pool. Tiap worker memuat semua model |
| `MODELS_DIR`, `WEB_DIR`, `PORT` | `models`, `web/dist`, `8080` | |
| `ORT_LIB` | macOS: `/opt/homebrew/lib/libonnxruntime.dylib`, Linux: `libonnxruntime.so`, Windows: wajib path lengkap | shared library ONNX Runtime |
| `TLS_CERT`, `TLS_KEY` | – | HTTPS untuk uji dari HP (kamera & GPS butuh HTTPS) |
| `OFFICE_TZ` | `UTC` | batas hari untuk alert multi-account |
| `ROLLOUT_POST_AUDIT` | `1` | enrollment baru ditandai `requires_post_audit` |
| `MAX_INFLIGHT` | `4 × FACE_WORKERS` | batas verify yang diproses/antre sekaligus; sisanya langsung `503 BUSY` (melindungi RAM saat overload) |
| `API_TOKEN` | – | jika diisi, semua `/api/*` wajib `Authorization: Bearer <token>`. UI menanyakan token sekali. **Wajib saat deploy** |
| `EMBEDDING_RETENTION_DAYS` | `8` (minimal 8) | embedding biometrik di log dihapus setelah N hari (skor tetap disimpan); frame di `SAVE_FRAMES_DIR` juga |
| `DUPLICATE_FACE_MIN` | `0.40` | enroll ditolak `409 DUPLICATE_FACE` jika wajah cocok dengan ANCHOR karyawan lain. Nilai > 1 mematikan cek ini |
| semua threshold | spec.md §1 | mis. `LIVENESS_MIN=0.9` |

### Uji dari HP (wajib untuk Hari 3–4)
```bash
brew install mkcert && mkcert -install && mkcert 192.168.1.10   # ganti IP LAN laptop
TLS_CERT=192.168.1.10.pem TLS_KEY=192.168.1.10-key.pem DEBUG_RESPONSE=1 CALIBRATION_MODE=log_only ./bin/server
```
Buka `https://192.168.1.10:8080` di HP. HP perlu mempercayai root CA mkcert (`mkcert -CAROOT`), atau terima peringatan sertifikat.

## Docker
```bash
docker build -t face-verify .
docker run -p 8080:8080 \
  -e DATABASE_URL=postgres://user:pass@db-host:5432/facerecog \
  -e API_TOKEN=ganti-dengan-token-acak \
  face-verify
```
- Image multi-arch (amd64/arm64). ONNX Runtime dan model diunduh saat build lalu diverifikasi SHA-256.
- Jalan sebagai user non-root. `HEALTHCHECK` memakai `GET /healthz` (cek koneksi DB).
- SIGTERM ditangani: request yang sedang berjalan diselesaikan dulu (maks 30 detik).
- Untuk `SAVE_FRAMES_DIR`, mount volume ke `/app/data` lalu set `SAVE_FRAMES_DIR=/app/data/frames`.
- TLS sebaiknya diterminasi di reverse proxy/load balancer. `TLS_CERT`/`TLS_KEY` hanya untuk uji lokal.
- RAM (terukur, 8 worker, 25 RPS): stabil 650–850 MB, tanpa tren naik selama soak 5 menit. Patokan kasar: ~100 MB × `FACE_WORKERS`. `MAX_INFLIGHT` menahan lonjakan saat overload.

## Tes
Golden fixture tidak di-commit. Buat dari foto wajah milikmu sendiri (sekali saja):
```bash
python3 python/golden.py internal/face/testdata/golden --add-image foto-saya.jpg --name smoke --variants
```
```bash
go test ./...                 # Gate G1: parity Go vs Python (internal/face/testdata/golden)
./scripts/e2e.sh              # Gate G4: kontrak /verify (server harus jalan dengan DEBUG_RESPONSE=1, mode enforce, DB baru)
```
Load test (Gate G3), di DB terpisah:
```bash
DUPLICATE_FACE_MIN=2 ./bin/server &
go run ./cmd/loadtest -rps 25 -duration 10m -pid $(pgrep -f bin/server)
```
Jalankan di mesin yang sama spesifikasinya dengan produksi dan tidak sedang dipakai aplikasi lain. Di laptop yang sibuk, p95 ikut naik turun mengikuti beban CPU dari aplikasi lain.

## Alur kalibrasi (prd.md §6.1)
1. Server `CALIBRATION_MODE=log_only DEBUG_RESPONSE=1 SAVE_FRAMES_DIR=data/frames`.
2. Per peserta: **Enroll** (1–3×), lalu Check-in berulang dengan label **Asli**; serangan layar/foto dengan label **Spoof**. Label bisa dikoreksi di tabel log.
3. Panel atas menampilkan FRR (target ≤ 3%) dan Spoof lolos (target 0%) secara langsung.
4. Export & analisis:
   ```bash
   psql -h /tmp facerecog -c "\copy (SELECT * FROM calibration_export) TO 'logs.csv' CSV HEADER"
   python3 python/calibrate.py csv logs.csv --hist
   ```
   Hasilnya `thresholds.suggested.env`: review dulu, baru salin ke env server.
5. Mode offline tanpa server: `python3 python/calibrate.py images DIR` (`DIR/genuine/<orang>/*.jpg`, `DIR/spoof/<orang>/*.jpg`).

## Menambah golden fixture
Frame dari `SAVE_FRAMES_DIR` sudah berupa pasangan PNG; salin ke `internal/face/testdata/golden/` lalu:
```bash
python3 python/golden.py internal/face/testdata/golden && go test ./internal/face
```
Foto biasa: `python3 python/golden.py internal/face/testdata/golden --add-image foto.jpg --name nama`.

## Batasan harness ini
- Auth hanya satu shared token (`API_TOKEN`); `employee_id` dikirim client. Auth per-user dan geofence (v5) belum ada.
- Liveness hanya MiniFASNetV2 (2.7×), belum ensemble dengan V1SE (4.0×).

## Lisensi
Kode di repo ini: [MIT](LICENSE). Model ONNX (diunduh terpisah lewat `scripts/download_models.*`) mengikuti lisensi upstream masing-masing dan tidak termasuk lisensi ini.
