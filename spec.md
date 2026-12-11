# spec.md — Face Attendance Verification (v6, FROZEN)

> **Status: FROZEN @ v6 (2026-12-11).** Tidak ada v7 di atas kertas. Perubahan berikutnya hanya boleh datang dari
> (a) bug saat implementasi, atau (b) data empiris kalibrasi (lihat `prd.md` §6). Setiap perubahan angka threshold
> = perubahan **config**, bukan revisi dokumen.
>
> Catatan: file v5 tidak ada di repo ini. Bagian bertanda **[v5]** adalah perilaku yang diwarisi dari v5 dan
> harus dicocokkan dengan dokumen v5 asli sebelum coding. Bagian tanpa tanda = baru/diubah di v6.

---

## 1. Ringkasan Arsitektur

| Komponen | Teknologi |
|---|---|
| Client | Web (mobile browser: Android Chrome, iOS Safari) + kiosk tablet |
| Backend | Go, package `internal/face` (Cgo ke ONNX Runtime/OpenCV), worker pool |
| Model | YuNet (deteksi + 5 landmark), MiniFASNet (liveness, shift-crop), SFace (embedding 128-d, Umeyama alignment) |
| DB | PostgreSQL (semua timestamp dari clock server PG: `NOW()`) |
| Runtime | Container Linux mana pun + shared library ONNX Runtime |

Semua threshold di dokumen ini adalah **nilai awal (tebakan terdidik)** dan dibaca dari config/env, **tidak di-hardcode**:

| Key config | Default v6 | Asal |
|---|---|---|
| `LIVENESS_MIN` | 0.85 | [v5] |
| `SIMILARITY_MIN` | 0.40 | [v5] |
| `BLUR_MIN` (variance of Laplacian) | 80.0 | [v5] |
| `MAD_FACE_MIN` / `MAD_FACE_MAX` | 0.4 / 35.0 | v6 |
| `LM_SHIFT_MIN_PX` | 0.15 | v6 |
| `LUMA_MIN` / `LUMA_MAX` / `LUMA_STD_MIN` | 30 / 225 / 18.0 | v6 |
| `GLARE_PIXEL` / `GLARE_RATIO_MAX` | 245 / 0.12 | v6 |
| `LR_ASYM_MAX` | 65.0 | v6 |
| `REPLAY_COS_MAX` | 0.996 | v6 |
| `ROLLING_ANCHOR_MIN` | 0.65 | v6 |
| `FACE_IOU_MIN` | 0.50 | v6 |

---

## 2. Alur Client

### 2.1 Check-In / Check-Out (GPS-first)
1. Ambil GPS dan **kunci** koordinat (timeout & akurasi minimum: [v5]). Jika GPS gagal → tampilkan error, **jangan** buat challenge.
2. Setelah GPS terkunci, panggil `POST /api/v1/face/challenges` → dapat `challenge_id`, `expires_at`.
   - TTL: `ENROLL` = **45 s**, `CHECK_IN` / `CHECK_OUT` = **30 s**.
   - Alasan: GPS lambat (indoor bisa >10 s) tidak boleh memakan TTL challenge.
3. Ambil `frame_prev` lalu `frame_main` (jeda **150–400 ms**; client kirim `frame_gap_ms`). Kedua frame di-downscale
   client ke **≤ 640 px per sisi** (JPEG); server menolak yang lebih besar dengan `400 FRAME_TOO_LARGE`.
4. `POST /api/v1/face/verify` dengan header `Idempotency-Key` (UUIDv4, dibuat sekali per percobaan, dipakai ulang saat retry jaringan) dan `X-Device-Id`.

### 2.2 Low-Light UI Assist
- Hitung rata-rata luminance (Rec. 601) preview video yang di-downscale, tiap ~500 ms.
- Jika `< 45` → tampilkan ring pencahayaan warna **`#FFF3E0`** (warm-white) di pinggir layar, **maks 70% area pinggir**.
- **Dilarang `#FFFFFF`** penuh (memicu pantulan/false spoof di MiniFASNet).
- Ring hanya membantu kamera depan; tidak mengubah logika server.

### 2.3 Retry di client
| Respons | Aksi client |
|---|---|
| Timeout jaringan / 5xx | Retry `/verify` dengan **Idempotency-Key yang sama** (backoff 1s, 2s; maks 2x) |
| `429 CONCURRENT_REQUEST` | Tunggu 1 s, retry dengan key yang sama |
| `422 *` (kualitas) | Tampilkan instruksi spesifik (§6), minta challenge **baru** + key **baru** |
| `403 *` | Tampilkan pesan generik "Verifikasi gagal", challenge baru |

---

## 3. API

### 3.1 `POST /api/v1/face/challenges`
Body: `{ "purpose": "ENROLL" | "CHECK_IN" | "CHECK_OUT", "lat", "lng", "accuracy_m" }`
Respons `201`: `{ "challenge_id", "created_at", "expires_at" }` (semua dari clock PG).

### 3.2 `POST /api/v1/face/verify` — urutan backend (WAJIB, tidak boleh ditukar)

```
1. Concurrency lock per employee
     SELECT pg_try_advisory_xact_lock(hashtextextended(employee_id::text, 0))
     gagal → 429 CONCURRENT_REQUEST
2. Idempotency check
     SELECT response_status, response_body FROM face_verification_logs
       WHERE employee_id = $1 AND idempotency_key = $2
     ada → kembalikan respons tersimpan apa adanya; JANGAN sentuh face_challenges
3. Atomic claim challenge
     UPDATE face_challenges SET consumed_at = NOW()
       WHERE id = $1 AND employee_id = $2 AND consumed_at IS NULL AND expires_at > NOW()
       RETURNING created_at
     0 row → 410 CHALLENGE_EXPIRED_OR_USED
4. Pipeline Tahap 1–5 (§4)
5. INSERT face_verification_logs (termasuk response_status/body) → COMMIT (lock lepas otomatis)
```

Aturan:
- Advisory lock berbasis transaksi → aman untuk deployment multi-replica, otomatis lepas saat commit/rollback/crash.
- Challenge yang sudah di-claim **selalu habis**, apa pun hasilnya (200/403/422). Tidak ada "refund" challenge.
- Semua hasil terminal (200, 403, 422) disimpan beserta respons → retry dengan key sama mendapat respons identik.
- `Idempotency-Key` unik per `(employee_id, idempotency_key)`.
- `employee_id` dan `challenge_id` divalidasi sebagai UUID di boundary, lalu dibandingkan sebagai `uuid`
  (bukan `::text`) agar index unik `(employee_id, idempotency_key)` terpakai.
- Body request dibatasi total 4 MB+; dimensi frame dicek dari header gambar sebelum decode penuh (cegah decompression bomb).
- Privasi: embedding di log hanya disimpan `EMBEDDING_RETENTION_DAYS` (default 8, minimal 8 = jendela replay 7 hari + 1).

### 3.3 Respons `200 OK`
```json
{
  "status": "VERIFIED",
  "challenge_created_at": "2026-12-11T00:59:41.120Z",
  "verified_at": "2026-12-11T00:59:58.874Z",
  "similarity": 0.71
}
```
- `challenge_created_at` dan `verified_at` **keduanya dari clock PostgreSQL** (bukan clock HP/app server).
- `verified_at` = `face_verification_logs.created_at`.
- Waktu yang dipakai untuk menghitung keterlambatan: lihat `prd.md` §4.3.

---

## 4. Pipeline Verifikasi

Urutan tahap: gagal di tahap mana pun = berhenti, log, kembalikan error. Semua skor mentah yang sudah terhitung
**tetap ditulis ke log** (wajib untuk kalibrasi).

### Tahap 1 — Deteksi & Temporal Liveness (menggantikan Global MAD v5)
1. YuNet pada `frame_prev` dan `frame_main`, selalu di atas **kanvas 640×640 zero-padded (rata kiri-atas)**.
   Ukuran kanvas ikut menentukan output YuNet, sehingga Go dan referensi Python wajib memakai kanvas yang sama (terbukti saat parity test).
   Wajah dominan = bbox terbesar dengan skor ≥ 0.6. Jika wajah kedua ≥ 50% luas wajah dominan → `422 MULTIPLE_FACES`; tanpa wajah → `422 NO_FACE`.
2. IoU bounding box `frame_prev` vs `frame_main` ≥ `FACE_IOU_MIN` (0.50), jika tidak → `422 UNSTABLE_CAPTURE`.
3. **Face-ROI MAD:** crop bbox wajah dari kedua frame → grayscale → resize `64×64`:

   $$\text{MAD}_{\text{face}} = \frac{1}{4096}\sum_{x,y} \left|I^{\text{face}}_{\text{main}}(x,y) - I^{\text{face}}_{\text{prev}}(x,y)\right|$$

4. **Landmark micro-shift** (piksel `origImg`, 5 landmark YuNet):

   $$\Delta_{\text{lm}} = \frac{1}{5}\sum_{k=0}^{4}\sqrt{(x^{\text{main}}_k - x^{\text{prev}}_k)^2 + (y^{\text{main}}_k - y^{\text{prev}}_k)^2}$$

5. Aturan:
   - $\text{MAD}_{\text{face}} < 0.4$ **ATAU** $\Delta_{\text{lm}} < 0.15$ px → `403 STATIC_FEED_DETECTED`
   - $\text{MAD}_{\text{face}} > 35.0$ → `422 UNSTABLE_CAPTURE`
   - Juga log `iod_px` (jarak antar-mata) agar $\Delta_{\text{lm}}$ bisa dinormalisasi saat kalibrasi jika resolusi kamera antar-HP terlalu beda.
   - Temuan implementasi: landmark YuNet ber-*jitter* beberapa piksel (geser gambar 1,5 px → $\Delta_{\text{lm}}$ ≈ 6,7 px).
     Artinya $\Delta_{\text{lm}} < 0.15$ praktis hanya menangkap frame yang identik bit-per-bit (injeksi/virtual camera),
     bukan foto yang dipegang di depan kamera. Perlindungan dari foto/layar sepenuhnya mengandalkan liveness (Tahap 3).

### Tahap 2 — Quality Gate (ROI wajah 112×112, grayscale Rec. 601: Y = 0.299R + 0.587G + 0.114B)
Dijalankan berurutan, error pertama yang kena dikembalikan:

| # | Cek | Rumus | Gagal |
|---|---|---|---|
| 2a | Blur [v5] | Var(Laplacian) ≥ `BLUR_MIN` | `422 BLURRY_IMAGE` [v5] |
| 2b | Low-light & kontras | $\bar{Y} \in [30, 225]$ **dan** $\sigma_Y \ge 18.0$ | `422 POOR_LIGHTING` |
| 2c | Glare | $R_{\text{glare}} = \frac{1}{12544}\sum \mathbb{I}(Y > 245) \le 0.12$ | `422 GLARE_DETECTED` |
| 2d | Asimetri bayangan | $\lvert\bar{Y}_{x\in[0..55]} - \bar{Y}_{x\in[56..111]}\rvert \le 65.0$ | `422 UNEVEN_LIGHTING` |

Tujuan 2c/2d: menolak dengan pesan yang **bisa diperbaiki user** sebelum MiniFASNet salah memvonis `SPOOF_REJECTED`.

### Tahap 3 — Liveness MiniFASNet [v5]
Shift-crop sesuai v5. Skor < `LIVENESS_MIN` → `403 SPOOF_REJECTED`.

### Tahap 4 — Alignment & Matching [v5]
Umeyama alignment ke template 5 titik → SFace → $\hat{e}$ (L2-normalized).
Skor = $\max_j(\hat{e}\cdot\hat{r}_j)$ atas semua slot template aktif. < `SIMILARITY_MIN` → `403 FACE_MISMATCH` [v5].

### Tahap 5 — Replay & Anti-Drift
1. **Near-identity replay:** ambil maks **20** log `VERIFIED` terakhir milik karyawan dalam **7 hari** (exclude request ini).
   $\max(\hat{e}\cdot\hat{e}_{\text{hist}}) \ge 0.996$ → `403 REPLAY_DETECTED`.
   (Dua capture asli orang yang sama praktis tidak pernah ≥ 0.996; angka ini menandakan frame yang sama dikirim ulang.)
2. **Anti-drift rolling update:** slot `ADAPTIVE_ROLLING` (maks 1×/14 hari) hanya boleh diganti jika
   $\max_{j \in \text{ANCHORS}}(\hat{e}\cdot\hat{r}_j) \ge 0.65$.
   **Dilarang** memakai skor terhadap slot `ADAPTIVE_ROLLING` lama untuk keputusan ini (mencegah drift berantai).
   Update rolling dilakukan di transaksi yang sama, setelah semua tahap lolos.

### Tahap 6 — Sinyal Perangkat (tidak memblokir)
- `device_id` = UUID yang dibuat client sekali dan disimpan lokal (bisa di-reset user → **sinyal, bukan kontrol keamanan**).
- Set `multi_account_device_alert = TRUE` jika `device_id` yang sama sudah dipakai `VERIFIED` oleh **≥ 1 karyawan lain di hari kalender yang sama** (zona waktu kantor) **dan** `device_id` tidak ada di `face_registered_kiosks` (aktif).
- Alert hanya masuk dashboard HR; request tetap diproses normal.

---

## 5. Skema Database — Delta v6

Base schema (`employees`, `face_profiles`, `face_templates`, `face_challenges`, `face_verification_logs`) = [v5].
Delta di bawah dijalankan sebagai satu migrasi `0006_v6_operational_hardening.sql`.

```sql
BEGIN;

-- Tablet/kiosk resmi (dikecualikan dari alert multi-account)
CREATE TABLE face_registered_kiosks (
    device_id     VARCHAR(128) PRIMARY KEY,
    location_name VARCHAR(100) NOT NULL,
    is_active     BOOLEAN NOT NULL DEFAULT TRUE,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Post-audit enrollment selama rollout
ALTER TABLE face_profiles
    ADD COLUMN requires_post_audit BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN post_audited_by     UUID NULL REFERENCES employees(id),
    ADD COLUMN post_audited_at     TIMESTAMPTZ NULL;

-- Audit perangkat, sengketa jam telat, dan skor mentah untuk kalibrasi
ALTER TABLE face_verification_logs
    ADD COLUMN device_id                  VARCHAR(128) NULL,
    ADD COLUMN multi_account_device_alert BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN challenge_created_at       TIMESTAMPTZ NULL,
    ADD COLUMN glare_ratio                REAL NULL,
    ADD COLUMN landmark_shift_px          REAL NULL,
    -- tambahan v6 (tidak ada di patch awal): semua gate baru harus ter-log agar bisa dikalibrasi
    ADD COLUMN mad_face                   REAL NULL,
    ADD COLUMN face_iou                   REAL NULL,
    ADD COLUMN iod_px                     REAL NULL,
    ADD COLUMN frame_gap_ms               INTEGER NULL,
    ADD COLUMN luma_mean                  REAL NULL,
    ADD COLUMN luma_std                   REAL NULL,
    ADD COLUMN lr_asymmetry               REAL NULL,
    ADD COLUMN client_user_agent          TEXT NULL;

CREATE INDEX idx_face_logs_device_daily
    ON face_verification_logs (device_id, created_at DESC)
    WHERE device_id IS NOT NULL;

COMMIT;
```

Prasyarat dari v5 yang **harus sudah ada** (cek sebelum migrasi; tambahkan jika belum):
- `face_verification_logs.idempotency_key` + `UNIQUE (employee_id, idempotency_key)`
- `face_verification_logs.response_status`, `response_body JSONB` (untuk replay idempotent)
- `face_verification_logs.embedding` (untuk replay check Tahap 5) + index `(employee_id, created_at DESC) WHERE status = 'VERIFIED'`
- `face_verification_logs.liveness_score`, `similarity_score`, `blur_score`
- `face_challenges.consumed_at`, `expires_at`, `purpose`

---

## 6. Katalog Error

| HTTP | Code | Penyebab | Pesan ke user (ID) |
|---|---|---|---|
| 429 | `CONCURRENT_REQUEST` | Request lain untuk karyawan sama sedang diproses | (silent retry) |
| 410 | `CHALLENGE_EXPIRED_OR_USED` | Challenge kadaluarsa/terpakai | "Waktu habis, coba lagi" |
| 422 | `UNSTABLE_CAPTURE` | Gerak terlalu besar / IoU < 0.5 | "Tahan HP tetap stabil" |
| 422 | `BLURRY_IMAGE` | Blur | "Gambar buram, bersihkan kamera" |
| 422 | `POOR_LIGHTING` | Terlalu gelap/terang/kontras rendah | "Cari tempat lebih terang" |
| 422 | `GLARE_DETECTED` | Pantulan kacamata/lampu | "Miringkan kepala sedikit / hindari pantulan" |
| 422 | `UNEVEN_LIGHTING` | Cahaya samping ekstrem | "Hadapkan wajah ke sumber cahaya" |
| 403 | `STATIC_FEED_DETECTED` | Frame statis / virtual camera | "Verifikasi gagal" |
| 403 | `SPOOF_REJECTED` | Liveness rendah | "Verifikasi gagal" |
| 403 | `FACE_MISMATCH` | Similarity rendah | "Verifikasi gagal" |
| 403 | `REPLAY_DETECTED` | Embedding identik dengan histori | "Verifikasi gagal" |
| 422 | `NO_FACE` / `MULTIPLE_FACES` | Deteksi gagal | "Wajah tidak terdeteksi" / "Pastikan hanya satu wajah" |
| 409 | `NOT_ENROLLED` | Check-in tanpa template | "Lakukan enrollment dulu" |
| 409 | `ENROLL_LIMIT` | Sudah 3 ANCHOR | (admin) |
| 400 | `FRAME_TOO_LARGE` / `BAD_FRAME` / `GPS_REQUIRED` / `INVALID_ID` | Input tidak valid (challenge tidak dikonsumsi) | – |
| 409 | `DUPLICATE_FACE` | Wajah enroll cocok (≥ `DUPLICATE_FACE_MIN`) dengan ANCHOR karyawan lain | (admin) |
| 503 | `BUSY` | Antrean verify penuh (`MAX_INFLIGHT`, default 4×worker) atau tidak ada worker bebas dalam 5 s; transaksi di-rollback, challenge tetap bisa dipakai | (silent retry, key sama) |
| 401 | `UNAUTHORIZED` | `API_TOKEN` aktif dan header salah/kosong | – |

403 ke user selalu `VERIFICATION_FAILED` (jangan bocorkan gate mana yang kena); kode asli ada di `error_code` log.
Kode asli hanya tampil di respons jika `DEBUG_RESPONSE=1` (harness kalibrasi).

Mode kalibrasi `CALIBRATION_MODE=log_only` (prd.md §6.1): semua gate CHECK_* tetap dihitung, kegagalan pertama
dicatat di `would_reject_code`, tapi request diterima. ENROLL, NO_FACE, dan NOT_ENROLLED selalu ditegakkan.

---

## 7. Acceptance Gates (teknis)

| Gate | Kriteria lulus |
|---|---|
| G1 Parity | Embedding Go vs Python referensi: cosine ≥ **0.999** pada set golden (`golden_expected.json`); skor liveness selisih ≤ 0.01; semua metrik Tahap 1–2 selisih ≤ 1% |
| G2 Kalibrasi | Lihat `prd.md` §6 — threshold dikunci dari data 10–15 orang × 10 HP nyata |
| G3 Load | `cmd/loadtest` morning burst **25 RPS** selama 10 menit pada hardware target: p95 `/verify` ≤ 2.5 s, error 5xx = 0, RSS stabil (tidak naik > 10% setelah 30 menit soak → tidak ada Cgo leak) |
| G4 Konkurensi | Test: 2 request paralel karyawan sama → tepat 1 diproses, 1 dapat 429; retry key sama → respons identik, `face_challenges` tidak disentuh |
