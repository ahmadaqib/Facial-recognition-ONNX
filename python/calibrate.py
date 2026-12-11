"""Threshold calibration (prd.md §6.1).

Two input modes:

1) Server logs (recommended; run the Go server with CALIBRATION_MODE=log_only and label each attempt in the UI):
     psql "$DATABASE_URL" -c "\\copy (SELECT * FROM calibration_export) TO 'logs.csv' CSV HEADER"
     python python/calibrate.py csv logs.csv

2) Offline photo set (no server needed):
     DIR/genuine/<person>/<shot>.png | <shot>_prev.png + <shot>_main.png
     DIR/spoof/<person>/...
     python python/calibrate.py images DIR

Prints per-metric distributions (genuine vs spoof), the reject/pass rates at the current thresholds,
and a suggested thresholds.env following the prd.md rules. Nothing is changed automatically.
"""
import argparse
import csv
import glob
import itertools
import json
import os
import sys

import numpy as np

# key, metric, direction ("min": reject if value < T, "max": reject if value > T), default, kind
GATES = [
    ("MAD_FACE_MIN", "mad_face", "min", 0.4, "static"),
    ("LM_SHIFT_MIN_PX", "landmark_shift_px", "min", 0.15, "static"),
    ("MAD_FACE_MAX", "mad_face", "max", 35.0, "quality"),
    ("FACE_IOU_MIN", "face_iou", "min", 0.50, "quality"),
    ("BLUR_MIN", "blur", "min", 80.0, "quality"),
    ("LUMA_MIN", "luma_mean", "min", 30.0, "quality"),
    ("LUMA_MAX", "luma_mean", "max", 225.0, "quality"),
    ("LUMA_STD_MIN", "luma_std", "min", 18.0, "quality"),
    ("GLARE_RATIO_MAX", "glare_ratio", "max", 0.12, "quality"),
    ("LR_ASYM_MAX", "lr_asymmetry", "max", 65.0, "quality"),
    ("LIVENESS_MIN", "liveness", "min", 0.85, "security"),
]
SIMILARITY_DEFAULT = 0.40
METRICS = sorted({g[1] for g in GATES})


def rejected(v, direction, t):
    return v < t if direction == "min" else v > t


# ---- loading -------------------------------------------------------------------
def load_csv(path):
    rows = []
    with open(path) as f:
        for r in csv.DictReader(f):
            label = (r.get("label") or "").strip()
            if label not in ("genuine", "spoof"):
                continue
            row = {"label": label, "person": r.get("employee_id"), "purpose": r.get("purpose")}
            for m in METRICS + ["similarity_score"]:
                key = "liveness_score" if m == "liveness" else ("blur_score" if m == "blur" else m)
                v = r.get(key)
                row[m] = float(v) if v not in (None, "") else None
            emb = r.get("embedding")
            row["embedding"] = np.array(json.loads(emb.replace("{", "[").replace("}", "]"))) if emb else None
            rows.append(row)
    return rows


def load_images(d):
    sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
    import ref
    r = ref.Ref()
    rows = []
    for label in ("genuine", "spoof"):
        for pdir in sorted(glob.glob(os.path.join(d, label, "*"))):
            for p in sorted(glob.glob(os.path.join(pdir, "*.*"))):
                b = os.path.basename(p)
                if "_prev." in b:
                    continue
                prev = p.replace("_main.", "_prev.") if "_main." in b else p
                try:
                    res = ref.analyze(r, ref.fit(ref.load(prev)), ref.fit(ref.load(p)))
                except Exception as e:  # noqa: BLE001 - report and continue
                    print(f"skip {p}: {e}", file=sys.stderr)
                    continue
                res.update(label=label, person=os.path.basename(pdir), similarity_score=None,
                           embedding=np.array(res["embedding"]))
                rows.append(res)
    return rows


# ---- similarity ----------------------------------------------------------------
def pair_scores(rows):
    g = [r for r in rows if r["label"] == "genuine" and r.get("embedding") is not None]
    gen, imp = [], []
    for a, b in itertools.combinations(g, 2):
        (gen if a["person"] == b["person"] else imp).append(float(a["embedding"] @ b["embedding"]))
    return np.array(gen), np.array(imp)


# ---- report --------------------------------------------------------------------
def hist(vals, bins=12, width=40):
    if len(vals) == 0:
        return "    (no data)"
    lo, hi = float(np.min(vals)), float(np.max(vals))
    if hi == lo:
        hi = lo + 1e-9
    counts, edges = np.histogram(vals, bins=bins, range=(lo, hi))
    m = counts.max() or 1
    return "\n".join(f"    {edges[i]:10.3f} | {'#' * int(width * c / m)} {c}" for i, c in enumerate(counts))


def pct(v, q):
    return float(np.percentile(v, q)) if len(v) else float("nan")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("mode", choices=["csv", "images"])
    ap.add_argument("path")
    ap.add_argument("--hist", action="store_true", help="print text histograms")
    ap.add_argument("--out", default="thresholds.suggested.env")
    a = ap.parse_args()
    rows = load_csv(a.path) if a.mode == "csv" else load_images(a.path)
    gen = [r for r in rows if r["label"] == "genuine"]
    spf = [r for r in rows if r["label"] == "spoof"]
    print(f"samples: genuine={len(gen)} spoof={len(spf)} persons={len({r['person'] for r in gen})}\n")
    if not gen:
        sys.exit("no labelled genuine samples")

    def col(rs, m):
        return np.array([r[m] for r in rs if r.get(m) is not None], dtype=np.float64)

    print(f"{'metric':18s} {'label':8s} {'n':>4s} {'P1':>9s} {'P5':>9s} {'P50':>9s} {'P95':>9s} {'P99':>9s}")
    for m in METRICS:
        for lab, rs in (("genuine", gen), ("spoof", spf)):
            v = col(rs, m)
            print(f"{m:18s} {lab:8s} {len(v):4d} " + " ".join(f"{pct(v, q):9.3f}" for q in (1, 5, 50, 95, 99)))
            if a.hist and len(v):
                print(hist(v))
    print()

    suggested = {}
    print(f"{'gate':16s} {'current':>9s} {'gen_reject%':>11s} {'spoof_pass%':>11s} {'suggested':>10s}  rule")
    for key, m, d, cur, kind in GATES:
        g, s = col(gen, m), col(spf, m)
        if kind == "security" and len(s):
            # reject 100% of the spoof set
            sug = float(s.max()) + 1e-3 if d == "min" else float(s.min()) - 1e-3
            rule = "reject all spoofs"
        elif kind == "static":
            # never stricter than genuine P1 (static-feed attacks score ~0 here)
            sug = min(cur, pct(g, 1)) if len(g) else cur
            rule = "<= genuine P1"
        else:
            sug = pct(g, 1) if d == "min" else pct(g, 99)
            rule = "genuine P1" if d == "min" else "genuine P99"
        gr = 100 * np.mean([rejected(v, d, cur) for v in g]) if len(g) else float("nan")
        sp = 100 * np.mean([not rejected(v, d, cur) for v in s]) if len(s) else float("nan")
        suggested[key] = round(sug, 4)
        print(f"{key:16s} {cur:9.3f} {gr:11.1f} {sp:11.1f} {sug:10.3f}  {rule}")

    gs, im = pair_scores(rows)
    if a.mode == "csv":
        logged = col(gen, "similarity_score")
        if len(logged):
            gs = logged
    if len(im):
        t = pct(im, 99.9)
        print(f"\nsimilarity: genuine n={len(gs)} P1={pct(gs, 1):.3f} P50={pct(gs, 50):.3f} | "
              f"impostor n={len(im)} max={im.max():.3f} P99.9={t:.3f}")
        print(f"  @current {SIMILARITY_DEFAULT}: FRR={100 * np.mean(gs < SIMILARITY_DEFAULT):.1f}% "
              f"FAR={100 * np.mean(im >= SIMILARITY_DEFAULT):.2f}%")
        print(f"  @suggested {t:.3f} (FAR<=0.1%): FRR={100 * np.mean(gs < t):.1f}%")
        if a.hist:
            print("  genuine:\n" + hist(gs) + "\n  impostor:\n" + hist(im))
        suggested["SIMILARITY_MIN"] = round(max(t, SIMILARITY_DEFAULT * 0.5), 4)
    else:
        print("\nsimilarity: need genuine samples from >=2 persons for impostor pairs")

    # overall FRR with suggested thresholds (all gates combined)
    def passes(r, th):
        return all(r.get(m) is None or not rejected(r[m], d, th.get(k, c)) for k, m, d, c, _ in GATES)
    cur_th = {k: c for k, _, _, c, _ in GATES}
    print(f"\nall gates (excl. similarity) genuine pass: current={100 * np.mean([passes(r, cur_th) for r in gen]):.1f}% "
          f"suggested={100 * np.mean([passes(r, suggested) for r in gen]):.1f}%")
    if spf:
        print(f"all gates spoof pass:                     current={100 * np.mean([passes(r, cur_th) for r in spf]):.1f}% "
              f"suggested={100 * np.mean([passes(r, suggested) for r in spf]):.1f}%")
    with open(a.out, "w") as f:
        f.write("# generated by python/calibrate.py - review before copying into .env\n")
        for k, v in suggested.items():
            f.write(f"{k}={v}\n")
    print(f"\nwrote {a.out}")


if __name__ == "__main__":
    main()
