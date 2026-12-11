#!/usr/bin/env bash
# End-to-end check of the /verify contract (spec.md §3.2, Gate G4) against a running server
# started with DEBUG_RESPONSE=1 and CALIBRATION_MODE=enforce. Uses golden fixtures as frames.
set -euo pipefail
# Fixtures: python3 python/golden.py internal/face/testdata/golden --add-image <your-photo> --name smoke --variants
API=${API:-http://localhost:8080/api/v1}
FX=${FX:-internal/face/testdata/golden}
fail=0
PY=$(command -v python3 >/dev/null && python3 -c "" 2>/dev/null && echo python3 || echo python)
T=.e2e; mkdir -p "$T"

for _ in $(seq 1 60); do curl -sf "$API/config" >/dev/null && break; sleep 0.5; done

j() { $PY -c "import json,sys;print(json.load(sys.stdin)$1)"; }
emp=$(curl -sf -XPOST "$API/employees" -H 'Content-Type: application/json' -d '{"name":"e2e-'$RANDOM'"}' | j "['id']")
chal() { curl -sf -XPOST "$API/face/challenges" -H 'Content-Type: application/json' \
  -d "{\"employee_id\":\"$emp\",\"purpose\":\"$1\",\"lat\":-6.2,\"lng\":106.8,\"accuracy_m\":12}" | j "['challenge_id']"; }
verify() { # challenge key prev main [device]
  curl -s -o $T/e2e_body.json -w '%{http_code}' -XPOST "$API/face/verify" \
    -H "Idempotency-Key: $2" -H "X-Device-Id: ${5:-dev-e2e}" \
    -F employee_id="$emp" -F challenge_id="$1" -F frame_gap_ms=250 \
    -F frame_prev=@"$FX/$3" -F frame_main=@"$FX/$4"
}
expect() { # name want got
  local body; body=$(cat $T/e2e_body.json)
  if [[ "$3" == "$2" ]]; then echo "PASS $1 ($3)"; else echo "FAIL $1: want $2 got $3 $body"; fail=1; fi
}
code() { $PY -c "import json;b=json.load(open('$T/e2e_body.json'));print(b.get('gate',{}).get('code') or b.get('error') or b.get('status'))"; }

c=$(chal CHECK_IN); s=$(verify "$c" k0 smoke_prev.png smoke_main.png); expect "check-in before enroll" "409 NOT_ENROLLED" "$s $(code)"
c=$(chal ENROLL);   s=$(verify "$c" k1 smoke_prev.png smoke_main.png); expect "enroll" "200 ENROLLED" "$s $(code)"
[[ "$s" == 409 ]] && echo "  hint: DUPLICATE_FACE means this DB already has the fixture face from an earlier run; use a fresh DB"
c=$(chal CHECK_IN); s=$(verify "$c" k2 small_prev.png small_main.png); expect "check-in" "200 VERIFIED" "$s $(code)"
cp $T/e2e_body.json $T/e2e_first.json
s=$(verify "$c" k2 small_prev.png small_main.png)
same_json=$($PY -c "import json;print(json.load(open('$T/e2e_first.json'))==json.load(open('$T/e2e_body.json')))")
if [[ "$s" == 200 && "$same_json" == True ]]; then echo "PASS idempotent replay (same JSON)"; else echo "FAIL idempotent replay $s"; fail=1; fi
s=$(verify "$c" k3 small_prev.png small_main.png); expect "reused challenge, new key" "410 CHALLENGE_EXPIRED_OR_USED" "$s $(code)"
c=$(chal CHECK_IN); s=$(verify "$c" k4 small_prev.png small_main.png); expect "same frames again" "403 REPLAY_DETECTED" "$s $(code)"
c=$(chal CHECK_IN); s=$(verify "$c" k5 same.png same.png); expect "identical prev/main" "403 STATIC_FEED_DETECTED" "$s $(code)"
c=$(chal CHECK_IN); s=$(verify "$c" k6 noface.png noface.png); expect "no face" "422 NO_FACE" "$s $(code)"
c=$(chal CHECK_IN); s=$(verify "$c" k7 dark_prev.png dark_main.png); expect "dark frame" "422 BLURRY_IMAGE" "$s $(code)"

# same face enrolled under a second employee -> DUPLICATE_FACE
emp1=$emp
emp=$(curl -sf -XPOST "$API/employees" -H 'Content-Type: application/json' -d '{"name":"e2e-dup-'$RANDOM'"}' | j "['id']")
c=$(chal ENROLL); s=$(verify "$c" k8 smoke_prev.png smoke_main.png); expect "duplicate face, other employee" "409 DUPLICATE_FACE" "$s $(code)"
emp=$emp1

s=$(curl -s -o $T/e2e_body.json -w '%{http_code}' -XPOST "$API/face/verify" -H "Idempotency-Key: k9" \
  -F employee_id="not-a-uuid" -F challenge_id="x" -F frame_prev=@"$FX/smoke_prev.png" -F frame_main=@"$FX/smoke_main.png")
expect "invalid ids" "400 INVALID_ID" "$s $(code)"

# concurrency: two parallel requests for the same employee -> one 429
c1=$(chal CHECK_IN); c2=$(chal CHECK_IN)
codes=$( (curl -s -o /dev/null -w '%{http_code}\n' -XPOST "$API/face/verify" -H "Idempotency-Key: p1" -F employee_id="$emp" -F challenge_id="$c1" -F frame_prev=@"$FX/edge_prev.png" -F frame_main=@"$FX/edge_main.png" &
          curl -s -o /dev/null -w '%{http_code}\n' -XPOST "$API/face/verify" -H "Idempotency-Key: p2" -F employee_id="$emp" -F challenge_id="$c2" -F frame_prev=@"$FX/edge_prev.png" -F frame_main=@"$FX/edge_main.png" &
          wait) | sort | tr '\n' ' ')
echo "parallel codes: $codes"
[[ "$codes" == *429* ]] && echo "PASS concurrency lock" || echo "NOTE concurrency: no 429 (requests did not overlap)"

exit $fail
