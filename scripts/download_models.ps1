# Windows (PowerShell) version of download_models.sh: downloads the ONNX models into models\ and verifies SHA-256.
# Usage: powershell -ExecutionPolicy Bypass -File scripts\download_models.ps1
$ErrorActionPreference = "Stop"
$ProgressPreference = "SilentlyContinue"   # Invoke-WebRequest is very slow with the progress bar on
$dir = Join-Path $PSScriptRoot "..\models"

$models = @{
    "face_detection_yunet_2023mar.onnx"   = "https://huggingface.co/opencv/face_detection_yunet/resolve/main/face_detection_yunet_2023mar.onnx"
    "face_recognition_sface_2021dec.onnx" = "https://huggingface.co/opencv/face_recognition_sface/resolve/main/face_recognition_sface_2021dec.onnx"
    "MiniFASNetV2.onnx"                   = "https://github.com/yakhyo/face-anti-spoofing/releases/download/weights/MiniFASNetV2.onnx"
}

foreach ($name in $models.Keys) {
    $path = Join-Path $dir $name
    if (-not (Test-Path $path)) {
        Write-Host "download $name"
        Invoke-WebRequest -Uri $models[$name] -OutFile $path
    }
}

$failed = $false
foreach ($line in Get-Content (Join-Path $dir "SHA256SUMS")) {
    $expected, $name = $line -split "\s+", 2
    $actual = (Get-FileHash -Algorithm SHA256 (Join-Path $dir $name)).Hash.ToLower()
    if ($actual -eq $expected) { Write-Host "${name}: OK" } else { Write-Host "${name}: FAILED"; $failed = $true }
}
if ($failed) { exit 1 }
