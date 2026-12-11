"""Generate golden_expected.json for the Go parity test (spec.md §7 Gate G1).

Fixtures dir layout (PNG only: lossless, so Go and Python decode identical pixels):
    <name>_prev.png + <name>_main.png   frame pair
    <name>.png                          single frame (used as prev and main)

Usage:
    python python/golden.py internal/face/testdata/golden
    python python/golden.py internal/face/testdata/golden --add-image selfie.jpg --name s1
        (resizes to <=640, writes s1_main.png and a 1.5px-shifted s1_prev.png, then regenerates)
    python python/golden.py internal/face/testdata/golden --add-image selfie.jpg --name smoke --variants
        (full fixture set used by the parity test and scripts/e2e.sh; use a photo you own)
Frames saved by the Go server with SAVE_FRAMES_DIR are already PNG pairs: copy them in as-is.
"""
import argparse
import glob
import json
import os

import cv2
import numpy as np

import ref


def add_image(d, path, name, variants=False):
    img = ref.fit(ref.load(path))
    m = np.float32([[1, 0, 1.5], [0, 1, 0.5]])
    prev = cv2.warpAffine(img, m, (img.shape[1], img.shape[0]), borderMode=cv2.BORDER_REPLICATE)
    cv2.imwrite(os.path.join(d, f"{name}_main.png"), img)
    cv2.imwrite(os.path.join(d, f"{name}_prev.png"), prev)
    if not variants:
        return
    # edge cases used by the parity test and scripts/e2e.sh (expects --name smoke)
    h, w = img.shape[:2]
    for vname, f in {
        "small": lambda x: cv2.resize(x, (w // 2, h // 2), interpolation=cv2.INTER_AREA),
        "dark": lambda x: (x * 0.25).astype(np.uint8),
        "edge": lambda x: x[h // 5: h - h // 8, w // 4: w - w // 4],
    }.items():
        cv2.imwrite(os.path.join(d, f"{vname}_main.png"), f(img))
        cv2.imwrite(os.path.join(d, f"{vname}_prev.png"), f(prev))
    cv2.imwrite(os.path.join(d, "same.png"), img)  # identical prev/main -> static feed
    cv2.imwrite(os.path.join(d, "noface.png"), np.full((480, 640, 3), 128, np.uint8))


def cases(d):
    out = {}
    for p in sorted(glob.glob(os.path.join(d, "*.png"))):
        b = os.path.basename(p)[:-4]
        if b.endswith("_prev"):
            continue
        if b.endswith("_main"):
            n = b[:-5]
            out[n] = (os.path.join(d, n + "_prev.png"), p)
        else:
            out[b] = (p, p)
    return out


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("dir")
    ap.add_argument("--add-image")
    ap.add_argument("--name")
    ap.add_argument("--variants", action="store_true", help="also write small/dark/edge/same/noface cases")
    a = ap.parse_args()
    os.makedirs(a.dir, exist_ok=True)
    if a.add_image:
        add_image(a.dir, a.add_image, a.name or os.path.splitext(os.path.basename(a.add_image))[0], a.variants)

    r = ref.Ref()
    golden = {"opencv": cv2.__version__, "cases": {}}
    for name, (pp, mp) in cases(a.dir).items():
        try:
            res = ref.analyze(r, ref.load(pp), ref.load(mp))
            res.update(prev=os.path.basename(pp), main=os.path.basename(mp))
        except ref.NoFace:
            res = {"prev": os.path.basename(pp), "main": os.path.basename(mp), "error": "NO_FACE"}
        except ValueError as e:
            res = {"prev": os.path.basename(pp), "main": os.path.basename(mp), "error": str(e)}
        golden["cases"][name] = res
        print(f"{name:30s} " + (res.get("error") or
              f"live={res['liveness']:.3f} mad={res['mad_face']:.2f} lm={res['landmark_shift_px']:.2f} blur={res['blur']:.1f}"))
    out = os.path.join(a.dir, "golden_expected.json")
    with open(out, "w") as f:
        json.dump(golden, f, indent=1)
    print(f"wrote {out} ({len(golden['cases'])} cases)")


if __name__ == "__main__":
    main()
