#!/usr/bin/env bash
# =============================================================================
# 跨分片交易经过 TEE 处理 —— enclave pool 版 demo（论文 §IV-C：每分片一个 pool）
#
# 拓扑（每分片 m=2：1 major + 1 guardian，quorum c=2，最小有效 pool）：
#
#   shard0 pool:  major   tee-host rpc=17178  enclave_server=5005  pool_rpc=17100  tee-enclave=50051
#                 guardian tee-host rpc=17179  enclave_server=5006  pool_rpc=17101  tee-enclave=50052
#   shard1 pool:  major   tee-host rpc=17188  enclave_server=5015  pool_rpc=17110  tee-enclave=50061
#                 guardian tee-host rpc=17189  enclave_server=5016  pool_rpc=17111  tee-enclave=50062
#
#   shard0 的 CSCTx → shard0 pool major(17178)；shard1 → shard1 pool major(17188)
#   （链侧 paramsConfig.json 的 TeeRpcEndPoints，脚本启动前自动设置）
#
# 验证：原 8 步闭环标记 + pool 三标记（major 执行广播 / guardian 复执投票 / quorum 达成回推）
#
# 可选环境变量（默认全部关闭，行为与此前一致）：
#   VERIFY_MERKLE=1  开启跨分片读取的 Merkle proof 认证（论文 §IV-B2）：
#                    分片生成证明、tee-host 透传、enclave/guardian 逐项验证；
#                    追加校验标记 “Merkle proofs verified during execution”。
#   REGISTRY=1       流程结束后运行 enclave 注册/质押/Commit-Reveal 演示（论文 §IV-C1）。
#   CHALLENGE=1      将链侧 paramsConfig.json 的 EnableChallenge 置 1（challenge 受理开关）。
#   OCC_TIMEOUT_DEMO=1 开启 OCC 超时回滚（OccTimeoutEnabled=1, OccTimeoutSec=2）。
#                    2s 远小于 OCC 跨块耗时（出块间隔 5s），锁回复必然超时 → 真实触发
#                    「源分片强制回滚 / 目标分片强制解锁」路径；此时事务被回滚，
#                    脚本跳过最终状态断言，仅校验 OCC timeout 标记。
#
# 用法：bash scripts/demo/run_cross_shard_demo_pool.sh
#       VERIFY_MERKLE=1 REGISTRY=1 bash scripts/demo/run_cross_shard_demo_pool.sh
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

echo "==> [0/7] 编译组件"
(cd "$ROOT/tee-enclave" && go build -o tee-enclave .)     >"$LOGDIR/build.log" 2>&1 || { tail -5 "$LOGDIR/build.log"; exit 1; }
(cd "$ROOT/tee-host"    && go build -o tee-host ./main)   >>"$LOGDIR/build.log" 2>&1 || { tail -5 "$LOGDIR/build.log"; exit 1; }
(cd "$ROOT/sharding-blockchain" && go build -o bc-demo .) >>"$LOGDIR/build.log" 2>&1 || { tail -5 "$LOGDIR/build.log"; exit 1; }

echo "==> [1/7] 设置链侧每分片 tee-host 入口（TeeRpcEndPoints -> 各分片 pool major）"
python3 - "$ROOT/sharding-blockchain/paramsConfig.json" <<'PYEOF'
import json, sys
p = sys.argv[1]
cfg = json.load(open(p))
cfg["TeeRpcEndPoints"] = ["127.0.0.1:17178", "127.0.0.1:17188"]  # shard0/shard1 的 pool major
import os as _os
cfg["EnableChallenge"] = 1 if _os.environ.get("CHALLENGE") == "1" else 0
if _os.environ.get("OCC_TIMEOUT_DEMO") == "1":
    cfg["OccTimeoutEnabled"] = 1
    cfg["OccTimeoutSec"] = 2   # 远小于跨块 OCC 耗时，稳定触发超时回滚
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
  echo "==> [1.5/7] 生成 Merkle 验证配置（sharding.verify_merkle=true / verify_merkle=true）"
  mkdir -p "$HOST_CFG_DIR"
  python3 - "$ROOT/tee-host/config" "$HOST_CFG_DIR" "$ROOT/tee-enclave/config/config.yml" "$ENCLAVE_CFG_MV" <<'PYCFG'
import sys, glob, os
host_dir, out_dir, enc_src, enc_out = sys.argv[1:5]
os.makedirs(out_dir, exist_ok=True)
for f in glob.glob(os.path.join(host_dir, "config_demo_pool_*.yml")):
    src = open(f).read()
    assert "\nsharding:\n" in src, f
    src = src.replace("\nsharding:\n", "\nsharding:\n  verify_merkle: true   # Merkle proof 认证（VERIFY_MERKLE=1 注入）\n", 1)
    open(os.path.join(out_dir, os.path.basename(f)), "w").write(src)
    print("  wrote", os.path.basename(f))
enc = open(enc_src).read()
assert "\nmode:" in enc
enc = enc.replace("\nmode:", "\nverify_merkle: true            # Merkle proof 认证（VERIFY_MERKLE=1 注入）\nmode:", 1)
open(enc_out, "w").write(enc)
print("  wrote", os.path.basename(enc_out))
PYCFG
fi

echo "==> [2/7] 清理端口与旧状态"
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
  echo; echo "==> 停止全部进程"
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

echo "==> [3/7] 启动 4 个 tee-enclave（每 pool 节点一个）"
start_enclave 50051 5005 enclave-s0-major.log
start_enclave 50052 5006 enclave-s0-guard.log
start_enclave 50061 5015 enclave-s1-major.log
start_enclave 50062 5016 enclave-s1-guard.log
for p in 50051 50052 50061 50062; do wait_port "$p" 30 || exit 1; done

echo "==> [4/7] 启动 4 个 tee-host（每分片 pool：major + guardian）"
start_host "$CFG/config_demo_pool_s0_major.yml" host-s0-major.log
start_host "$CFG/config_demo_pool_s0_guard.yml" host-s0-guard.log
start_host "$CFG/config_demo_pool_s1_major.yml" host-s1-major.log
start_host "$CFG/config_demo_pool_s1_guard.yml" host-s1-guard.log
for p in 17178 17179 17188 17189 17100 17110; do wait_port "$p" 30 || exit 1; done

echo "==> [5/7] 启动两个分片（各 2 PBFT 节点，rpc_server 12886+sid 于 node0）"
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

echo "==> [6/7] 启动 supervisor（shard0 CSCTx -> pool0 major:17178, shard1 -> pool1 major:17188）"
(cd "$ROOT/sharding-blockchain" && exec "$BC" -c -N 2 -S 2) >"$LOGDIR/supervisor.log" 2>&1 &
PIDS+=($!)

echo "==> 等待跨分片 + pool 复执投票流程跑完（最长 180s）..."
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
  MARKERS["Merkle proofs verified during execution"]="enclave-s0-major.log|enclave-s1-major.log|enclave-s0-guard.log|enclave-s1-guard.log"
fi
if [ "$OCC_TIMEOUT_DEMO" = "1" ]; then
  MARKERS["OCC timeout"]="shard*.log"
  # 超时模式下事务被回滚，不应出现 finalized（其缺席正是回滚生效的证明）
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
  [ "$elapsed" -ge 180 ] && { echo "!! 超时：部分标记未出现"; break; }
  sleep 3; elapsed=$((elapsed+3)); printf "."
done
echo

echo "==> [7/7] 验证最终状态与日志闭环"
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
echo "--- 11 步闭环日志（8 步基础流程 + 3 步 pool 复执投票）---"
for m in "${!MARKERS[@]}"; do
  pat="${MARKERS[$m]%%|*}"
  hit=$(grep -l "\[Demo\] $m" "$LOGDIR"/$pat 2>/dev/null | head -1)
  if [ -n "$hit" ]; then
    echo "  PASS  [$m] @ $(basename "$hit")"
    grep -h "\[Demo\] $m" "$LOGDIR"/$pat 2>/dev/null | head -1 | sed 's/^/          /'
  else
    echo "  FAIL  [$m] 未找到"; PASS=0
  fi
done

echo "--- 两个 pool 的投票与回推（应各出现 quorum=2/2）---"
for f in host-s0-major.log host-s1-major.log; do
  n=$(grep -c "quorum reached" "$LOGDIR/$f" 2>/dev/null || echo 0)
  echo "  $f: quorum reached x$n"
done
echo "--- guardian 复执一致性（hash match=true 次数）---"
for f in host-s0-guard.log host-s1-guard.log; do
  n=$(grep -c "hash match=true" "$LOGDIR/$f" 2>/dev/null || echo 0)
  echo "  $f: match=true x$n"
done

if [ "$OCC_TIMEOUT_DEMO" = "1" ]; then
  echo "--- OCC 超时处置统计（超时模式下事务被回滚，状态保持初始值）---"
  for f in shard0_node0.log shard1_node0.log; do
    n=$(grep -c "\[Demo\] OCC timeout" "$LOGDIR/$f" 2>/dev/null || echo 0)
    echo "  $f: OCC timeout 处置 x$n"
  done
fi
echo "--- 最终合约状态 ---"
# OCC 超时模式下跨片事务被强制回滚，状态不前进 → 期望保持初始值；
# 默认模式下事务正常提交 → 期望最终值（B:100→122, C:200→206, A:0→0）。
if [ "$OCC_TIMEOUT_DEMO" = "1" ]; then
  WANT_B=100; WANT_C=200; WANT_A=0
  echo "  （超时模式：事务已回滚，预期保持初始值）"
else
  WANT_B=122; WANT_C=206; WANT_A=0
fi
echo "  Counter_B（shard1，期望 $WANT_B）:"
query_retry "127.0.0.1:12887" "$CB" "$WANT_B" || PASS=0
echo "  Counter_C（shard0，期望 $WANT_C）:"
query_retry "127.0.0.1:12886" "$CC" "$WANT_C" || PASS=0
echo "  Counter_A（shard0 真实部署，期望 $WANT_A）:"
query_retry "127.0.0.1:12886" "$CA" "$WANT_A" || PASS=0

if [ "$REGISTRY" = "1" ]; then
  echo "--- enclave 注册 / 质押 / Commit-Reveal 演示（configuration shard = 127.0.0.1:12886）---"
  (cd "$ROOT/sharding-blockchain" && go run ./demotools/tee_registry \
      -endpoint 127.0.0.1:12886 -operators ../scripts/demo/registry_operators.json -shards 2) \
      >"$LOGDIR/registry.log" 2>&1
  if grep -q "注册/质押/Commit-Reveal 演示完成" "$LOGDIR/registry.log" &&
     grep -q "Epoch finalize" "$LOGDIR/supervisor.log" "$LOGDIR/shard0_node0.log" 2>/dev/null; then
    sed 's/^/  /' "$LOGDIR/registry.log" | grep -v "^  $"
    echo "  PASS  [enclave registry commit-reveal]"
  else
    sed 's/^/  /' "$LOGDIR/registry.log" | tail -10
    echo "  FAIL  [enclave registry commit-reveal]"; PASS=0
  fi
fi

echo
if [ "$PASS" = 1 ]; then
  echo "====================== ENCLAVE POOL DEMO 全部验证通过 ======================"
else
  echo "!!!!!!!!!!!!!!!!!!!!!! ENCLAVE POOL DEMO 存在失败项，见上方 !!!!!!!!!!!!!!!!!!!!!!"
fi
exit $((1 - PASS))  # PASS=1 -> exit 0（成功）
