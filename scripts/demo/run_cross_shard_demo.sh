#!/usr/bin/env bash
# =============================================================================
# 跨分片交易经过 TEE 处理 —— 最小可运行 demo 一键脚本
#
# 流程：账户映射 → 交易注入 → shard 接收 → 跨分片检测 → 转发 enclave
#       → enclave 从分片拉取 code/state → 模拟执行 → RWSetTx 回推 → OCC 提交
#
# 组件：tee-enclave(TCP:50051) + tee-host(config_demo.yml:17178/5005) +
#       shard0(32217/32227, rpc 12886) + shard1(32317/32327, rpc 12887) + supervisor(38800)
#
# 用法：bash scripts/demo/run_cross_shard_demo.sh
# =============================================================================
set -u
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
DEMO="$ROOT/scripts/demo"
LOGDIR="$DEMO/logs"
BC="$ROOT/sharding-blockchain/bc-demo"

mkdir -p "$LOGDIR"; rm -f "$LOGDIR"/*.log

echo "==> [0/6] 编译组件（首次较慢）"
(cd "$ROOT/tee-enclave" && go build -o tee-enclave .)        >"$LOGDIR/build.log" 2>&1 || { tail -5 "$LOGDIR/build.log"; exit 1; }
(cd "$ROOT/tee-host"    && go build -o tee-host ./main)      >>"$LOGDIR/build.log" 2>&1 || { tail -5 "$LOGDIR/build.log"; exit 1; }
(cd "$ROOT/sharding-blockchain" && go build -o bc-demo .)    >>"$LOGDIR/build.log" 2>&1 || { tail -5 "$LOGDIR/build.log"; exit 1; }

ENCLAVE_BIN="$ROOT/tee-enclave/tee-enclave"
HOST_BIN="$ROOT/tee-host/tee-host"

echo "==> [0.5/6] 归一化链侧 tee-host 入口（单 pool：两分片都指向 17178）"
python3 - "$ROOT/sharding-blockchain/paramsConfig.json" <<'PYEOF'
import json, sys
p = sys.argv[1]
cfg = json.load(open(p))
cfg["TeeRpcEndPoints"] = ["127.0.0.1:17178", "127.0.0.1:17178"]
json.dump(cfg, open(p, "w"), indent=2)
PYEOF

echo "==> [1/6] 清理端口与旧状态（仅 demo 用到的 chainDB S*_N0/N1 与日志目录）"
for port in 50051 17178 5005 12886 12887 32217 32227 32317 32327 38800; do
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

wait_port() { # wait_port <port> <超时秒>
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

echo "==> [2/6] 启动 tee-enclave (TCP 50051)"
(cd "$ROOT/tee-enclave" && exec "$ENCLAVE_BIN") >"$LOGDIR/enclave.log" 2>&1 &
PIDS+=($!)
wait_port 50051 30 || exit 1

echo "==> [3/6] 启动 tee-host (17178 / 5005, config_demo.yml: 2 shards)"
(cd "$ROOT/tee-host" && exec "$HOST_BIN" start -c ./config/config_demo.yml) >"$LOGDIR/host.log" 2>&1 &
PIDS+=($!)
wait_port 17178 30 || exit 1
wait_port 5005 30   || exit 1

echo "==> [4/6] 启动两个分片（各 2 PBFT 节点，rpc_server 12886+sid 于 node0）"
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

echo "==> [5/6] 启动 supervisor（读取 demo txs.json，按 Addr2Shard 注入两分片）"
(cd "$ROOT/sharding-blockchain" && exec "$BC" -c -N 2 -S 2) >"$LOGDIR/supervisor.log" 2>&1 &
PIDS+=($!)

echo "==> 等待跨分片流程跑完（最长 150s）..."
declare -A MARKERS=(
  ["Account mapped to shard"]="supervisor.log|shard*.log"
  ["Detected cross shard transaction"]="shard*.log"
  ["Forward transaction request to enclave"]="shard*.log"
  ["Enclave received request"]="enclave.log"
  ["Fetching contract code from shard"]="host.log"
  ["Fetching state from shard"]="host.log"
  ["TEE execution completed"]="enclave.log"
  ["Cross shard transaction finalized"]="shard*.log"
)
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
  [ "$elapsed" -ge 150 ] && { echo "!! 超时：部分标记未出现"; break; }
  sleep 3; elapsed=$((elapsed+3)); printf "."
done
echo

echo "==> [6/6] 验证最终状态与日志闭环"
CA=$(python3 -c "import json;print(json.load(open('$DEMO/gen/meta.json'))['counter_a'])")
CB=$(python3 -c "import json;print(json.load(open('$DEMO/gen/meta.json'))['counter_b'])")
CC=$(python3 -c "import json;print(json.load(open('$DEMO/gen/meta.json'))['counter_c'])")

query_retry() { # query_retry <endpoint> <contract> <期望值>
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
check() { # check <描述> <命令>
  local desc=$1; shift
  if "$@" >/dev/null 2>&1; then
    echo "  PASS  $desc"
  else
    echo "  FAIL  $desc"; PASS=0
  fi
}

echo "--- 8 步闭环日志 ---"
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

echo "--- 最终合约状态 ---"
echo "  Counter_B（预置于 shard1，初始 100；shard0 用户跨分片 +1+20+1 → 期望 122）:"
query_retry "127.0.0.1:12887" "$CB" "122" || PASS=0
echo "  Counter_C（预置于 shard0，初始 200；shard1 用户跨分片 +1+5 → 期望 206）:"
query_retry "127.0.0.1:12886" "$CC" "206" || PASS=0
echo "  Counter_A（由 shard0 部署者真实部署、未被调用 → 期望 0，证明部署流程可用）:"
query_retry "127.0.0.1:12886" "$CA" "0" || PASS=0

echo
if [ "$PASS" = 1 ]; then
  echo "============================== DEMO 全部验证通过 =============================="
else
  echo "!!!!!!!!!!!!!!!!!!!!!!!!!! DEMO 存在失败项，见上方 !!!!!!!!!!!!!!!!!!!!!!!!!!"
fi
exit $((1 - PASS))  # PASS=1 -> exit 0（成功）
