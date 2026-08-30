#!/usr/bin/env bash
# =============================================================================
# Cross-shard transaction via TEE — enclave pool demo (English version)
# (paper §IV-C: one enclave pool per shard)
#
# Topology (m=2 per shard: 1 major + 1 guardian, quorum c=2, smallest valid pool):
#
#   shard0 pool:  major   tee-host rpc=17178  enclave_server=5005  pool_rpc=17100  tee-enclave=50051
#                 guardian tee-host rpc=17179  enclave_server=5006  pool_rpc=17101  tee-enclave=50052
#   shard1 pool:  major   tee-host rpc=17188  enclave_server=5015  pool_rpc=17110  tee-enclave=50061
#                 guardian tee-host rpc=17189  enclave_server=5016  pool_rpc=17111  tee-enclave=50062
#
#   shard0 CSCTx -> shard0 pool major (17178); shard1 -> shard1 pool major (17188)
#   (set automatically by the script into paramsConfig.json TeeRpcEndPoints before launch)
#
# Verifies: the 8-step base loop + 3 pool markers (master exec/broadcast, guardian
# re-exec vote, quorum reached & pushback).
#
# Optional env vars (all default off — same behavior as the Chinese version):
#   VERIFY_MERKLE=1   Enable Merkle-proof authentication for cross-shard reads
#                     (paper §IV-B2): shard generates proofs, tee-host forwards them,
#                     enclave/guardian verifies each item; adds the marker
#                     "Merkle proofs verified during execution".
#   REGISTRY=1        Run the enclave register/stake/commit-reveal demo afterwards (§IV-C1).
#   CHALLENGE=1       Set EnableChallenge=1 in paramsConfig.json (challenge acceptance switch).
#   OCC_TIMEOUT_DEMO=1  Enable OCC timeout rollback (OccTimeoutEnabled=1, OccTimeoutSec=2).
#                       2s is far below the cross-block OCC cost (5s block interval), so the
#                       lock reply always times out -> genuinely triggers the
#                       "source-shard forced revert / target-shard forced unlock" path;
#                       the tx is reverted, the script skips the final-state assertions and
#                       only checks the OCC timeout marker.
#
# Usage: bash scripts/demo/run_cross_shard_demo_pool_en.sh
#        VERIFY_MERKLE=1 REGISTRY=1 bash scripts/demo/run_cross_shard_demo_pool_en.sh
#
# This is the English-language mirror of run_cross_shard_demo_pool.sh.
# The [Demo] log markers grepped for verification are emitted by Go code and are already
# English, so both scripts produce identical functional results.
# =============================================================================
set -u
VERIFY_MERKLE="${VERIFY_MERKLE:-0}"
REGISTRY="${REGISTRY:-0}"
CHALLENGE="${CHALLENGE:-0}"
OCC_TIMEOUT_DEMO="${OCC_TIMEOUT_DEMO:-0}"
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
DEMO="$ROOT/scripts/demo"
LOGDIR="$DEMO/logs-pool"
BC="$ROOT/sharding-blockchain/bc-demo"
HOST="$ROOT/tee-host/tee-host"
ENCLAVE="$ROOT/tee-enclave/tee-enclave"
CFG="$ROOT/tee-host/config"

mkdir -p "$LOGDIR"; rm -f "$LOGDIR"/*.log

echo "==> [0/7] Build components"
(cd "$ROOT/tee-enclave" && go build -o tee-enclave .)     >"$LOGDIR/build.log" 2>&1 || { tail -5 "$LOGDIR/build.log"; exit 1; }
(cd "$ROOT/tee-host"    && go build -o tee-host ./main)   >>"$LOGDIR/build.log" 2>&1 || { tail -5 "$LOGDIR/build.log"; exit 1; }
(cd "$ROOT/sharding-blockchain" && go build -o bc-demo .) >>"$LOGDIR/build.log" 2>&1 || { tail -5 "$LOGDIR/build.log"; exit 1; }

echo "==> [1/7] Set per-shard tee-host endpoints (TeeRpcEndPoints -> each shard's pool major)"
python3 - "$ROOT/sharding-blockchain/paramsConfig.json" <<'PYEOF'
import json, sys
p = sys.argv[1]
cfg = json.load(open(p))
cfg["TeeRpcEndPoints"] = ["127.0.0.1:17178", "127.0.0.1:17188"]  # shard0/shard1 pool major
import os as _os
cfg["EnableChallenge"] = 1 if _os.environ.get("CHALLENGE") == "1" else 0
if _os.environ.get("OCC_TIMEOUT_DEMO") == "1":
    cfg["OccTimeoutEnabled"] = 1
    cfg["OccTimeoutSec"] = 2   # far below cross-block OCC cost -> stable timeout-rollback trigger
else:
    cfg["OccTimeoutEnabled"] = 0
    cfg["OccTimeoutSec"] = 30
json.dump(cfg, open(p, "w"), indent=2)
print("  TeeRpcEndPoints =", cfg["TeeRpcEndPoints"],
      "EnableChallenge =", cfg["EnableChallenge"],
      "OccTimeout =", cfg["OccTimeoutEnabled"], "/", cfg["OccTimeoutSec"], "s")
PYEOF

HOST_CFG_DIR="$LOGDIR/cfg"
ENCLAVE_CFG_MV="$LOGDIR/cfg/config_enclave_mv.yml"
if [ "$VERIFY_MERKLE" = "1" ]; then
  echo "==> [1.5/7] Generate Merkle-verification configs (sharding.verify_merkle=true / verify_merkle=true)"
  mkdir -p "$HOST_CFG_DIR"
  python3 - "$ROOT/tee-host/config" "$HOST_CFG_DIR" "$ROOT/tee-enclave/config/config.yml" "$ENCLAVE_CFG_MV" <<'PYCFG'
import sys, glob, os
host_dir, out_dir, enc_src, enc_out = sys.argv[1:5]
os.makedirs(out_dir, exist_ok=True)
for f in glob.glob(os.path.join(host_dir, "config_demo_pool_*.yml")):
    src = open(f).read()
    assert "\nsharding:\n" in src, f
    src = src.replace("\nsharding:\n", "\nsharding:\n  verify_merkle: true   # Merkle proof auth (VERIFY_MERKLE=1 injected)\n", 1)
    open(os.path.join(out_dir, os.path.basename(f)), "w").write(src)
    print("  wrote", os.path.basename(f))
enc = open(enc_src).read()
assert "\nmode:" in enc
enc = enc.replace("\nmode:", "\nverify_merkle: true            # Merkle proof auth (VERIFY_MERKLE=1 injected)\nmode:", 1)
open(enc_out, "w").write(enc)
print("  wrote", os.path.basename(enc_out))
PYCFG
fi

echo "==> [2/7] Clean ports and old state"
for port in 50051 50052 50061 50062 17178 17179 17188 17189 17100 17101 17110 17111 \
            5005 5006 5015 5016 17188 12886 12887 32217 32227 32317 32327 38800; do
  fuser -k "$port/tcp" >/dev/null 2>&1 || true
done
sleep 1
rm -rf "$ROOT/sharding-blockchain/expTest/database/chainDB/S0_N0" \
       "$ROOT/sharding-blockchain/expTest/database/chainDB/S0_N1" \
       "$ROOT/sharding-blockchain/expTest/database/chainDB/S1_N0" \
       "$ROOT/sharding-blockchain/expTest/database/chainDB/S1_N1"
rm -rf "$ROOT/sharding-blockchain/expTest/log/S0" "$ROOT/sharding-blockchain/expTest/log/S1"

PIDS=()
cleanup() {
  echo; echo "==> Stopping all processes"
  kill "${PIDS[@]}" 2>/dev/null || true
}
trap cleanup EXIT INT TERM

wait_port() {
  local port=$1 timeout=${2:-30} i=0
  until (exec 3<>/dev/tcp/127.0.0.1/$port) >/dev/null 2>&1; do
    sleep 0.5; i=$((i+1))
    if [ "$i" -ge $((timeout*2)) ]; then
      echo "timeout waiting port $port"
      return 1
    fi
  done
  return 0
}

ENCLAVE_CFG="$ROOT/tee-enclave/config/config.yml"
if [ "$VERIFY_MERKLE" = "1" ]; then
  ENCLAVE_CFG="$ENCLAVE_CFG_MV"
fi

start_enclave() { # start_enclave <listen> <host_srv> <logfile>
  (cd "$ROOT/tee-enclave" && exec "$ENCLAVE" -c "$ENCLAVE_CFG" -listen "0.0.0.0:$1" -host "127.0.0.1:$2") \
      >"$LOGDIR/$3" 2>&1 &
  PIDS+=($!)
}
start_host() { # start_host <cfg> <logfile>
  local cfg="$1"
  if [ "$VERIFY_MERKLE" = "1" ]; then
    cfg="$HOST_CFG_DIR/$(basename "$1")"
  fi
  (cd "$ROOT/tee-host" && exec "$HOST" start -c "$cfg") >"$LOGDIR/$2" 2>&1 &
  PIDS+=($!)
}

echo "==> [3/7] Launch 4 tee-enclave instances (one per pool node)"
start_enclave 50051 5005 enclave-s0-major.log
start_enclave 50052 5006 enclave-s0-guard.log
start_enclave 50061 5015 enclave-s1-major.log
start_enclave 50062 5016 enclave-s1-guard.log
for p in 50051 50052 50061 50062; do wait_port "$p" 30 || exit 1; done

echo "==> [4/7] Launch 4 tee-host instances (per shard pool: major + guardian)"
start_host "$CFG/config_demo_pool_s0_major.yml" host-s0-major.log
start_host "$CFG/config_demo_pool_s0_guard.yml" host-s0-guard.log
start_host "$CFG/config_demo_pool_s1_major.yml" host-s1-major.log
start_host "$CFG/config_demo_pool_s1_guard.yml" host-s1-guard.log
for p in 17178 17179 17188 17189 17100 17110; do wait_port "$p" 30 || exit 1; done

echo "==> [5/7] Launch two shards (2 PBFT nodes each, rpc_server 12886+sid on node0)"
for sid in 0 1; do
  for nid in 0 1; do
    (cd "$ROOT/sharding-blockchain" && exec "$BC" -n "$nid" -N 2 -s "$sid" -S 2) \
        >"$LOGDIR/shard${sid}_node${nid}.log" 2>&1 &
    PIDS+=($!)
    sleep 0.4
  done
done
wait_port 12886 60 || exit 1
wait_port 12887 60 || exit 1

echo "==> [6/7] Launch supervisor (shard0 CSCTx -> pool0 major:17178, shard1 -> pool1 major:17188)"
(cd "$ROOT/sharding-blockchain" && exec "$BC" -c -N 2 -S 2) >"$LOGDIR/supervisor.log" 2>&1 &
PIDS+=($!)

echo "==> Waiting for cross-shard + pool re-exec/vote flow to finish (up to 180s)..."
declare -A MARKERS=(
  ["Account mapped to shard"]="supervisor.log|shard*.log"
  ["Detected cross shard transaction"]="shard*.log"
  ["Forward transaction request to enclave"]="shard*.log"
  ["Enclave received request"]="enclave-s0-major.log|enclave-s1-major.log"
  ["Fetching contract code from shard"]="host-s0-major.log|host-s1-major.log"
  ["Fetching state from shard"]="host-s0-major.log|host-s1-major.log"
  ["TEE execution completed"]="enclave-s0-major.log|enclave-s1-major.log"
  ["Enclave pool master: executed block"]="host-s0-major.log|host-s1-major.log"
  ["Enclave pool guardian: re-executed block"]="host-s0-guard.log|host-s1-guard.log"
  ["Enclave pool: block"]="host-s0-major.log|host-s1-major.log"
  ["Cross shard transaction finalized"]="shard*.log"
)
if [ "$VERIFY_MERKLE" = "1" ]; then
  MARKERS["Merkle proof verified"]="enclave-s0-major.log|enclave-s1-major.log"
  MARKERS["Merkle proofs verified during execution"]="enclave-s0-major.log|enclave-s1-major.log|host-s0-guard.log|host-s1-guard.log"
fi
if [ "$OCC_TIMEOUT_DEMO" = "1" ]; then
  MARKERS["OCC timeout"]="shard*.log"
  # In timeout mode the tx is reverted, so "finalized" must NOT appear
  # (its absence is itself proof the rollback took effect)
  unset MARKERS["Cross shard transaction finalized"]
fi
elapsed=0
while :; do
  all=1
  for m in "${!MARKERS[@]}"; do
    pat="${MARKERS[$m]%%|*}"
    found=0
    for f in "$LOGDIR"/$pat; do
      grep -q "\[Demo\] $m" "$f" 2>/dev/null && { found=1; break; }
    done
    if [ "$found" = 0 ]; then all=0; fi
  done
  [ "$all" = 1 ] && break
  [ "$elapsed" -ge 180 ] && { echo "!! timeout: some markers did not appear"; break; }
  sleep 3; elapsed=$((elapsed+3)); printf "."
done
echo

echo "==> [7/7] Verify final state and log closure"
CB=$(python3 -c "import json;print(json.load(open('$DEMO/gen/meta.json'))['counter_b'])")
CC=$(python3 -c "import json;print(json.load(open('$DEMO/gen/meta.json'))['counter_c'])")
CA=$(python3 -c "import json;print(json.load(open('$DEMO/gen/meta.json'))['counter_a'])")

query_retry() {
  local ep=$1 c=$2 want=$3 out="" ok=0 try=0
  while [ $try -lt 10 ]; do
    out=$( (cd "$ROOT/tee-host" && go run ./demotools/query_state -endpoint "$ep" -contract "$c") 2>/dev/null | grep '\[Demo\]')
    if echo "$out" | grep -q -- "-> value=$want "; then ok=1; break; fi
    sleep 3; try=$((try+1))
  done
  echo "$out"
  return $((1-ok))
}

PASS=1
echo "--- 11-step closure log (8-step base flow + 3 pool re-exec/vote steps) ---"
for m in "${!MARKERS[@]}"; do
  pat="${MARKERS[$m]%%|*}"
  hit=$(grep -l "\[Demo\] $m" "$LOGDIR"/$pat 2>/dev/null | head -1)
  if [ -n "$hit" ]; then
    echo "  PASS  [$m] @ $(basename "$hit")"
    grep -h "\[Demo\] $m" "$LOGDIR"/$pat 2>/dev/null | head -1 | sed 's/^/          /'
  else
    echo "  FAIL  [$m] not found"; PASS=0
  fi
done

echo "--- Per-pool vote & pushback (each should show quorum=2/2) ---"
for f in host-s0-major.log host-s1-major.log; do
  n=$(grep -c "quorum reached" "$LOGDIR/$f" 2>/dev/null || echo 0)
  echo "  $f: quorum reached x$n"
done
echo "--- Guardian re-exec consistency (hash match=true count) ---"
for f in host-s0-guard.log host-s1-guard.log; do
  n=$(grep -c "hash match=true" "$LOGDIR/$f" 2>/dev/null || echo 0)
  echo "  $f: match=true x$n"
done

if [ "$OCC_TIMEOUT_DEMO" = "1" ]; then
  echo "--- OCC timeout-handling stats (in timeout mode the tx is reverted, state stays at initial) ---"
  for f in shard0_node0.log shard1_node0.log; do
    n=$(grep -c "\[Demo\] OCC timeout" "$LOGDIR/$f" 2>/dev/null || echo 0)
    echo "  $f: OCC timeout handled x$n"
  done
fi
echo "--- Final contract state ---"
# In OCC timeout mode the cross-shard tx is force-reverted, so state does not advance
# -> expect initial values; in default mode the tx commits normally -> expect final values
# (B:100->122, C:200->206, A:0->0).
if [ "$OCC_TIMEOUT_DEMO" = "1" ]; then
  WANT_B=100; WANT_C=200; WANT_A=0
  echo "  (timeout mode: tx reverted, expect initial values)"
else
  WANT_B=122; WANT_C=206; WANT_A=0
fi
echo "  Counter_B (shard1, expect $WANT_B):"
query_retry "127.0.0.1:12887" "$CB" "$WANT_B" || PASS=0
echo "  Counter_C (shard0, expect $WANT_C):"
query_retry "127.0.0.1:12886" "$CC" "$WANT_C" || PASS=0
echo "  Counter_A (real deployment on shard0, expect $WANT_A):"
query_retry "127.0.0.1:12886" "$CA" "$WANT_A" || PASS=0

if [ "$REGISTRY" = "1" ]; then
  echo "--- Enclave register / stake / commit-reveal demo (configuration shard = 127.0.0.1:12886) ---"
  (cd "$ROOT/sharding-blockchain" && go run ./demotools/tee_registry \
      -endpoint 127.0.0.1:12886 -operators ../scripts/demo/registry_operators.json -shards 2) \
      >"$LOGDIR/registry.log" 2>&1
  # The registry demotool prints "[Demo] Epoch finalize" on success (handler marker).
  if grep -q "\[Demo\] Epoch finalize" "$LOGDIR/supervisor.log" "$LOGDIR/shard0_node0.log" 2>/dev/null &&
     grep -q "Finalize" "$LOGDIR/registry.log" 2>/dev/null; then
    sed 's/^/  /' "$LOGDIR/registry.log" | grep -v "^  $"
    echo "  PASS  [enclave registry commit-reveal]"
  else
    sed 's/^/  /' "$LOGDIR/registry.log" | tail -10
    echo "  FAIL  [enclave registry commit-reveal]"; PASS=0
  fi
fi

echo
if [ "$PASS" = 1 ]; then
  echo "====================== ENCLAVE POOL DEMO ALL CHECKS PASSED ======================"
else
  echo "!!!!!!!!!!!!!!!!!!!!!! ENCLAVE POOL DEMO HAS FAILURES (see above) !!!!!!!!!!!!!!!!!!!!!!"
fi
exit $((1 - PASS))  # PASS=1 -> exit 0 (success)
