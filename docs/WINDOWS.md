# Tutorial Windows 10/11

Panduan menjalankan server Go, UI Svelte, dan skrip Python di Windows (x64). Semua perintah memakai **PowerShell**,
kecuali yang ditandai **Git Bash**.

> Kenapa butuh `gcc`? Binding ONNX Runtime untuk Go (`onnxruntime_go`) memakai cgo, jadi Go perlu compiler C di Windows.

## Jalur cepat: Docker Desktop

Kalau hanya ingin menjalankan server (tanpa mengubah kode Go), cukup Docker Desktop. Tidak perlu gcc, DLL ONNX Runtime, atau PATH:

```powershell
winget install -e --id Docker.DockerDesktop
git clone https://github.com/ahmadaqib/Facial-recognition-ONNX.git
cd Facial-recognition-ONNX
docker network create facenet
docker run -d --name fv-db --network facenet -e POSTGRES_PASSWORD=test -e POSTGRES_DB=facerecog postgres:17
docker build -t face-verify .
docker run --rm -p 8080:8080 --network facenet -e DATABASE_URL=postgres://postgres:test@fv-db:5432/facerecog -e DEBUG_RESPONSE=1 face-verify
```

Buka http://localhost:8080. Langkah 1–8 di bawah hanya diperlukan untuk development (build dari source, `go test`, skrip Python).

## 1. Install tools

Buka PowerShell, lalu jalankan:

```powershell
winget install -e --id Git.Git
winget install -e --id GoLang.Go
winget install -e --id OpenJS.NodeJS.LTS
winget install -e --id Python.Python.3.13
winget install -e --id BrechtSanders.WinLibs.POSIX.UCRT
winget install -e --id Microsoft.VCRedist.2015+.x64
winget install -e --id PostgreSQL.PostgreSQL.17 --interactive
```

- `WinLibs` = MinGW-w64 `gcc` untuk cgo.
- `VCRedist` = runtime C++ yang dibutuhkan `onnxruntime.dll`.
- `--interactive` pada PostgreSQL membuka installer supaya kamu bisa mengisi **password user `postgres`**. Catat password itu.

**Tutup lalu buka lagi PowerShell** supaya PATH yang baru terbaca, kemudian cek:

```powershell
go version
gcc --version
node -v
py --version
git --version
```

PostgreSQL tidak otomatis masuk PATH. Tambahkan untuk sesi ini:

```powershell
$env:Path += ";C:\Program Files\PostgreSQL\17\bin"
psql --version
```

## 2. Clone repo

```powershell
git clone https://github.com/ahmadaqib/Facial-recognition-ONNX.git
cd Facial-recognition-ONNX
```

## 3. ONNX Runtime (DLL)

```powershell
$v = "1.32.0"
Invoke-WebRequest "https://github.com/microsoft/onnxruntime/releases/download/v$v/onnxruntime-win-x64-$v.zip" -OutFile ort.zip
Expand-Archive ort.zip -DestinationPath third_party
Remove-Item ort.zip
$env:ORT_LIB = (Resolve-Path "third_party\onnxruntime-win-x64-$v\lib\onnxruntime.dll").Path
$env:ORT_LIB
```

- Untuk Windows ARM64, ganti `win-x64` dengan `win-arm64`.
- **Selalu isi `ORT_LIB` dengan path lengkap.** Windows punya `onnxruntime.dll` versi lama di `System32`. Kalau `ORT_LIB` kosong, DLL lama itu yang ter-load dan server gagal start.
- `onnxruntime_providers_shared.dll` harus tetap satu folder dengan `onnxruntime.dll` (sudah begitu dari zip).

Supaya `ORT_LIB` permanen (berlaku di terminal baru):

```powershell
[Environment]::SetEnvironmentVariable("ORT_LIB", $env:ORT_LIB, "User")
```

## 4. Model ONNX

```powershell
powershell -ExecutionPolicy Bypass -File scripts\download_models.ps1
```

Hasil yang diharapkan: tiga baris `...: OK`.

## 5. Dependency Python

```powershell
py -m pip install -r python\requirements.txt
```

Di Windows, pakai `py` (bukan `python3`), karena `python3` sering membuka Microsoft Store.

## 6. Database

```powershell
createdb -U postgres facerecog
$env:DATABASE_URL = "postgres://postgres:PASSWORD_KAMU@localhost:5432/facerecog"
```

Tabel dibuat otomatis saat server pertama kali jalan.

## 7. Build UI dan server

```powershell
cd web; npm install; npm run build; cd ..
$env:CGO_ENABLED = "1"
go build -o bin\server.exe .\cmd\server
```

## 8. Jalankan

```powershell
$env:DEBUG_RESPONSE = "1"
$env:CALIBRATION_MODE = "log_only"
$env:SAVE_FRAMES_DIR = "data\frames"
.\bin\server.exe
```

Buka http://localhost:8080 di Chrome/Edge, lalu izinkan kamera. Di terminal akan muncul `listening :8080 ...`.
Kalau Windows Defender Firewall bertanya, izinkan untuk **Private network**. Langkah ini perlu untuk uji dari HP.

Env yang lain (threshold, `FACE_WORKERS`, `OFFICE_TZ`, dan sebagainya) sama seperti di [README](../README.md).

## 9. Uji dari HP (HTTPS)

Kamera dan GPS di browser HP hanya jalan lewat HTTPS.

```powershell
winget install -e --id FiloSottile.mkcert
mkcert -install
ipconfig      # cari "IPv4 Address", misal 192.168.1.10
mkcert 192.168.1.10
$env:TLS_CERT = "192.168.1.10.pem"
$env:TLS_KEY  = "192.168.1.10-key.pem"
.\bin\server.exe
```

Buka `https://192.168.1.10:8080` dari HP di Wi-Fi yang sama. Terima peringatan sertifikat, atau install root CA
mkcert di HP (lokasinya: `mkcert -CAROOT`).

## 10. Tes

**Golden fixture** dibuat sekali dari foto wajahmu sendiri:

```powershell
py python\golden.py internal\face\testdata\golden --add-image C:\path\foto-saya.jpg --name smoke --variants
go test ./...
```

`go test` juga butuh `ORT_LIB` dan `CGO_ENABLED=1`.

**Tes end-to-end (Git Bash):** server harus jalan dengan `DEBUG_RESPONSE=1` dan `CALIBRATION_MODE` **tidak** diisi
(mode enforce).

```bash
bash scripts/e2e.sh
```

## 11. Kalibrasi

```powershell
psql -U postgres -d facerecog -c "\copy (SELECT * FROM calibration_export) TO 'logs.csv' CSV HEADER"
py python\calibrate.py csv logs.csv --hist
```

## Troubleshooting

| Gejala | Penyebab / solusi |
|---|---|
| `cgo: C compiler "gcc" not found` | WinLibs belum terinstall, atau terminal belum dibuka ulang. Cek `gcc --version` |
| `build constraints exclude all Go files` di `onnxruntime_go` | `CGO_ENABLED` bernilai 0. Jalankan `$env:CGO_ENABLED="1"` |
| `onnxruntime: ... API version ... not available` | Yang ter-load DLL lama (System32). Isi `ORT_LIB` dengan path lengkap ke DLL 1.32.0 |
| `The specified module could not be found` | Path `ORT_LIB` salah, `onnxruntime_providers_shared.dll` tidak satu folder, atau VC++ Redistributable belum terinstall |
| `password authentication failed for user "postgres"` | Password di `DATABASE_URL` salah |
| `bind: Only one usage of each socket address` | Port 8080 terpakai. Pakai `$env:PORT="8081"` |
| Kamera tidak muncul di HP | Akses lewat HTTP biasa. Pakai HTTPS (langkah 9) |
| `python3` membuka Microsoft Store | Pakai `py`. `scripts/e2e.sh` otomatis jatuh ke `python` |
