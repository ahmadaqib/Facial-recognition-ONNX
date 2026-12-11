# prd.md — Absensi Wajah (v6)

> Spesifikasi teknis: `spec.md` (FROZEN @ v6). Dokumen ini menjawab **apa & kenapa**, plus rencana eksekusi.

## 1. Masalah
Absensi saat ini bisa dititipkan (buddy punching) dan sengketa jam telat sulit dibuktikan. Kita butuh absensi
berbasis wajah + lokasi dari HP karyawan dan kiosk kantor, yang tahan spoof dasar (foto/layar/replay) tanpa
membuat karyawan jujur sering ditolak.

## 2. Tujuan & Metrik Sukses

| Metrik | Target pilot |
|---|---|
| False Reject Rate (karyawan asli ditolak, per percobaan) | ≤ 3% |
| Sukses dalam ≤ 2 percobaan | ≥ 97% karyawan per hari |
| Spoof lolos (uji layar OLED/foto cetak/replay) | 0 dari set uji internal |
| Waktu tap → hasil (p95, termasuk GPS) | ≤ 8 s |
| Sengketa jam telat yang bisa diselesaikan dari log | 100% |

**Prioritas saat konflik:** keamanan dasar > tidak menolak karyawan jujur > kecepatan. Gate kualitas (422) harus
memberi instruksi yang bisa diperbaiki, bukan "gagal" generik.

## 3. Pengguna
- **Karyawan** — check-in/out dari HP sendiri (Android menengah, iPhone Safari) atau kiosk.
- **HR/Admin** — melihat log, alert multi-account, post-audit enrollment, menyelesaikan sengketa.
- **Engineering** — kalibrasi threshold dari data.

## 4. Kebutuhan Fungsional (perubahan v6)

### 4.1 GPS dulu, baru wajah
Karyawan tidak boleh "kehabisan waktu" karena GPS lambat. Lokasi dikunci dulu; timer challenge (30 s check-in/out,
45 s enrollment) baru mulai setelahnya.

### 4.2 Bantuan cahaya rendah
Di tempat gelap (parkiran sore/malam), layar menampilkan ring warm-white sebagai lampu bantu. Bukan putih penuh,
karena itu memicu penolakan spoof palsu.

### 4.3 Keadilan jam telat
- Server mencatat dua waktu dari clock database: **saat challenge dibuat** dan **saat verifikasi sukses**.
- **Aturan bisnis (perlu persetujuan HR):** jam absensi resmi = `challenge_created_at`.
  Alasannya: karyawan sudah berada di lokasi (GPS terkunci) saat itu; selisih ke `verified_at` dibatasi TTL 30 s
  sehingga tidak bisa dimanfaatkan. Kedua waktu tetap ditampilkan di riwayat karyawan dan dashboard HR.
- Jam HP tidak pernah dipakai.

### 4.4 Pesan error yang bisa ditindaklanjuti
Gelap, silau kacamata, cahaya samping, dan HP goyang masing-masing punya pesan sendiri (lihat `spec.md` §6).
Penolakan keamanan (spoof/replay/mismatch) tetap generik.

### 4.5 Kiosk & perangkat bersama
- HR mendaftarkan tablet kiosk resmi. Kiosk boleh dipakai banyak karyawan tanpa alert.
- HP non-kiosk yang dipakai >1 karyawan di hari yang sama → **alert** ke HR (tidak memblokir). Ini sinyal, bukan bukti.

### 4.6 Post-audit enrollment
Selama rollout, enrollment mandiri ditandai `requires_post_audit`. HR mereview foto enrollment dan menandai
`post_audited_by/at`. Karyawan tetap bisa absen sebelum diaudit. Target: semua enrollment gelombang 1 diaudit
≤ 5 hari kerja.

### 4.7 Anti-replay & anti-drift
- Mengirim ulang frame yang sama (rekaman/virtual camera) ditolak.
- Template wajah boleh menyesuaikan perubahan penampilan pelan-pelan (maks 1×/14 hari), tapi selalu dijangkar ke
  foto enrollment asli agar tidak bisa "digeser" ke wajah orang lain.

## 5. Di Luar Scope v6
- Liveness aktif (kedip/geleng kepala), deteksi deepfake real-time.
- Attestation perangkat (Play Integrity / App Attest) — `device_id` v6 bisa di-reset user.
- Aplikasi native.
- Revisi spec v7 sebelum data kalibrasi ada.

## 6. Rencana Eksekusi (Spec Freeze)

Semua threshold di `spec.md` adalah tebakan terdidik. Kerja berikutnya = kode + data, bukan dokumen.

| Hari | Deliverable | Exit criteria |
|---|---|---|
| 1–2 | Vertical slice: script Python referensi (YuNet + MiniFASNet + SFace) → `golden_expected.json`; `internal/face` Go; migrasi `0006` | Gate G1 Parity lulus (`spec.md` §7) |
| 3–4 | Uji empiris HP nyata | Distribusi skor terkumpul, threshold dikunci (§6.1) |
| 5 | Staging + load test k6 | Gate G3 Load & G4 Konkurensi lulus |
| 6+ | Gelombang 1 (pilot) | Metrik §2 dipantau harian selama 2 minggu |

### 6.1 Protokol Kalibrasi (Hari 3–4)
**Peserta:** 10–15 orang, mencakup: berkacamata, berhijab, kulit gelap & terang, ≥ 1 orang berjenggot.
**Perangkat (≥ 10, bukan emulator):** Xiaomi/Oppo/Samsung kelas bawah–menengah (skin smoothing aktif), ≥ 2 iPhone
Safari, 1 kiosk tablet.
**Kondisi:** lobi siang (dekat pintu kaca, backlight), ruang kantor, parkiran sore/malam.
**Serangan:** ≥ 10 percobaan spoof layar OLED, ≥ 5 foto cetak, ≥ 5 replay (kirim ulang request/frame yang sama).

**Yang dikumpulkan:** semua kolom skor mentah di `face_verification_logs` (liveness, similarity, blur, mad_face,
landmark_shift_px, iod_px, face_iou, luma_mean, luma_std, glare_ratio, lr_asymmetry) + label manual
`genuine` / `spoof` per percobaan.

**Mode kalibrasi:** selama Hari 3–4 server berjalan dengan semua gate **log-only** (skor dihitung & dicatat, tidak
menolak), agar distribusi genuine tidak terpotong oleh threshold tebakan.

**Cara mengunci threshold:**
- Gate keamanan (liveness, STATIC_FEED, replay): pilih nilai yang menolak 100% spoof set uji, lalu cek FRR genuine.
- Gate kualitas (blur, lighting, glare, asimetri): set di sekitar persentil **P1–P2** distribusi genuine.
- Similarity: pilih dari kurva genuine vs impostor (pasangan antar-orang) pada FAR ≤ 0.1%.
- Jika FRR genuine > 3% dan tidak bisa diturunkan tanpa meloloskan spoof → catat sebagai risiko, eskalasi;
  **jangan** menambah gate baru di dokumen.
- Hasil: satu file `thresholds.env` + ringkasan 1 halaman (histogram per metrik). Ini satu-satunya "revisi" yang sah.

## 7. Risiko

| Risiko | Mitigasi |
|---|---|
| Skin smoothing HP Android bikin MAD/landmark shift terlalu kecil → false `STATIC_FEED` | Kalibrasi log-only; `iod_px` dicatat untuk normalisasi |
| Backlight pintu kaca lobi → `POOR_LIGHTING`/`UNEVEN_LIGHTING` massal jam 08:00 | Uji khusus di lokasi itu; pertimbangkan kiosk di posisi lain |
| Cgo memory leak di burst pagi | Soak test G3; restart policy container sebagai jaring pengaman |
| `device_id` mudah di-reset → alert multi-account bisa dihindari | Diterima di v6; attestation di luar scope |
| HR belum setuju aturan §4.3 | Keputusan wajib sebelum gelombang 1 |

## 8. Keputusan Terbuka
1. Jam resmi absensi = `challenge_created_at` atau `verified_at`? (rekomendasi: `challenge_created_at`)
2. Siapa yang melakukan post-audit enrollment dan SLA-nya?
3. Lokasi & jumlah kiosk resmi gelombang 1.
