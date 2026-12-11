#!/usr/bin/env bash
# Downloads the three ONNX models into models/ and verifies SHA-256.
# YuNet & SFace: OpenCV Zoo. MiniFASNetV2: community ONNX export (yakhyo/face-anti-spoofing)
# of the minivision-ai Silent-Face-Anti-Spoofing weights. Check each upstream license before redistribution.
set -euo pipefail
cd "$(dirname "$0")/../models"
fetch() { [[ -f "$1" ]] || curl -fL --retry 3 -o "$1" "$2"; }
fetch face_detection_yunet_2023mar.onnx https://huggingface.co/opencv/face_detection_yunet/resolve/main/face_detection_yunet_2023mar.onnx
fetch face_recognition_sface_2021dec.onnx https://huggingface.co/opencv/face_recognition_sface/resolve/main/face_recognition_sface_2021dec.onnx
fetch MiniFASNetV2.onnx https://github.com/yakhyo/face-anti-spoofing/releases/download/weights/MiniFASNetV2.onnx
if command -v shasum >/dev/null; then shasum -a 256 -c SHA256SUMS; else sha256sum -c SHA256SUMS; fi
