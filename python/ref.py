"""Reference pipeline (spec.md v6 §4). Canonical implementation for the Go parity test (Gate G1).

Uses official OpenCV implementations (cv2.FaceDetectorYN, cv2.FaceRecognizerSF) + onnxruntime for MiniFASNet.
All thresholds live in Go config; this module only computes raw scores.
"""
import math
import os

import cv2
import numpy as np
import onnxruntime as ort

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
MODELS = os.environ.get("MODELS_DIR", os.path.join(ROOT, "models"))

DET_SCORE = 0.6
DET_NMS = 0.3
MAX_SIDE = 640
FAS_SCALE = 2.7


class NoFace(Exception):
    pass


def rnd(v):
    # floor(v+0.5): identical rounding in Go (Python round() is banker's rounding)
    return int(math.floor(v + 0.5))


class Ref:
    def __init__(self):
        self.det = cv2.FaceDetectorYN.create(
            os.path.join(MODELS, "face_detection_yunet_2023mar.onnx"), "", (320, 320), DET_SCORE, DET_NMS, 5000)
        self.rec = cv2.FaceRecognizerSF.create(os.path.join(MODELS, "face_recognition_sface_2021dec.onnx"), "")
        self.fas = ort.InferenceSession(os.path.join(MODELS, "MiniFASNetV2.onnx"), providers=["CPUExecutionProvider"])

    # ---- Tahap 1 -------------------------------------------------------------
    def detect(self, img):
        """Returns the dominant face row (15 floats) or raises NoFace / ValueError('MULTIPLE_FACES')."""
        h, w = img.shape[:2]
        if max(h, w) > MAX_SIDE:
            raise ValueError("FRAME_TOO_LARGE")
        # Fixed 640×640 zero-padded canvas (top-left aligned) = exactly what Go/ORT runs. YuNet's deep
        # features near the canvas border depend on canvas size, so both sides must use the same one.
        canvas = np.zeros((MAX_SIDE, MAX_SIDE, 3), np.uint8)
        canvas[:h, :w] = img
        self.det.setInputSize((MAX_SIDE, MAX_SIDE))
        _, faces = self.det.detect(canvas)
        if faces is None or len(faces) == 0:
            raise NoFace()
        faces = sorted(faces, key=lambda f: f[2] * f[3], reverse=True)
        if len(faces) > 1 and faces[1][2] * faces[1][3] >= 0.5 * faces[0][2] * faces[0][3]:
            raise ValueError("MULTIPLE_FACES")
        return np.asarray(faces[0], dtype=np.float64)


def iou(a, b):
    ax1, ay1, ax2, ay2 = a[0], a[1], a[0] + a[2], a[1] + a[3]
    bx1, by1, bx2, by2 = b[0], b[1], b[0] + b[2], b[1] + b[3]
    iw = max(0.0, min(ax2, bx2) - max(ax1, bx1))
    ih = max(0.0, min(ay2, by2) - max(ay1, by1))
    inter = iw * ih
    union = a[2] * a[3] + b[2] * b[3] - inter
    return inter / union if union > 0 else 0.0


def roi_gray(img, face, size):
    h, w = img.shape[:2]
    x0 = min(max(rnd(face[0]), 0), w - 1)
    y0 = min(max(rnd(face[1]), 0), h - 1)
    x1 = min(max(rnd(face[0] + face[2]), x0 + 1), w)
    y1 = min(max(rnd(face[1] + face[3]), y0 + 1), h)
    g = cv2.cvtColor(img[y0:y1, x0:x1], cv2.COLOR_BGR2GRAY)
    return cv2.resize(g, (size, size), interpolation=cv2.INTER_LINEAR)


def landmarks(face):
    return face[4:14].reshape(5, 2)


def temporal(prev, main, fp, fm):
    a = roi_gray(prev, fp, 64).astype(np.float64)
    b = roi_gray(main, fm, 64).astype(np.float64)
    mad = float(np.abs(b - a).mean())
    d = landmarks(fm) - landmarks(fp)
    lm_shift = float(np.sqrt((d ** 2).sum(axis=1)).mean())
    l = landmarks(fm)
    iod = float(np.hypot(*(l[1] - l[0])))
    return {"face_iou": iou(fp, fm), "mad_face": mad, "landmark_shift_px": lm_shift, "iod_px": iod}


# ---- Tahap 2 -----------------------------------------------------------------
def quality(main, fm):
    y = roi_gray(main, fm, 112)
    yf = y.astype(np.float64)
    lap = cv2.Laplacian(y, cv2.CV_64F, ksize=1, borderType=cv2.BORDER_REFLECT_101)
    return {
        "blur": float(lap.var()),
        "luma_mean": float(yf.mean()),
        "luma_std": float(yf.std()),
        "glare_ratio": float((y > 245).sum() / 12544.0),
        "lr_asymmetry": float(abs(yf[:, :56].mean() - yf[:, 56:].mean())),
    }


# ---- Tahap 3 -----------------------------------------------------------------
def fas_box(src_w, src_h, face, scale=FAS_SCALE):
    """Silent-Face-Anti-Spoofing CropImage._get_new_box (shift-crop)."""
    x, y, bw, bh = face[0], face[1], face[2], face[3]
    scale = min((src_h - 1) / bh, (src_w - 1) / bw, scale)
    nw, nh = bw * scale, bh * scale
    cx, cy = bw / 2 + x, bh / 2 + y
    lx, ly, rx, ry = cx - nw / 2, cy - nh / 2, cx + nw / 2, cy + nh / 2
    if lx < 0:
        rx -= lx
        lx = 0
    if ly < 0:
        ry -= ly
        ly = 0
    if rx > src_w - 1:
        lx -= rx - src_w + 1
        rx = src_w - 1
    if ry > src_h - 1:
        ly -= ry - src_h + 1
        ry = src_h - 1
    return int(lx), int(ly), int(rx), int(ry)


def liveness(ref, img, face):
    h, w = img.shape[:2]
    lx, ly, rx, ry = fas_box(w, h, face)
    crop = cv2.resize(img[ly:ry + 1, lx:rx + 1], (80, 80), interpolation=cv2.INTER_LINEAR)
    x = crop.astype(np.float32).transpose(2, 0, 1)[None]
    logits = ref.fas.run(None, {ref.fas.get_inputs()[0].name: x})[0][0].astype(np.float64)
    e = np.exp(logits - logits.max())
    return float(e[1] / e.sum())


# ---- Tahap 4 -----------------------------------------------------------------
def embedding(ref, img, face):
    aligned = ref.rec.alignCrop(img, face.astype(np.float32))
    f = ref.rec.feature(aligned).reshape(-1).astype(np.float64)
    return f / np.linalg.norm(f)


def analyze(ref, prev, main):
    """Full raw-score analysis of a (prev, main) frame pair. Raises NoFace/ValueError on detection errors."""
    fp, fm = ref.detect(prev), ref.detect(main)
    out = {"face": [float(v) for v in fm[:4]], "det_score": float(fm[14])}
    out.update(temporal(prev, main, fp, fm))
    out.update(quality(main, fm))
    out["liveness"] = liveness(ref, main, fm)
    out["embedding"] = embedding(ref, main, fm).tolist()
    return out


def load(path):
    img = cv2.imread(path, cv2.IMREAD_COLOR)
    if img is None:
        raise FileNotFoundError(path)
    return img


def fit(img):
    s = MAX_SIDE / max(img.shape[:2])
    return img if s >= 1 else cv2.resize(img, None, fx=s, fy=s, interpolation=cv2.INTER_AREA)
