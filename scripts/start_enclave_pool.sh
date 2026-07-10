#!/bin/bash
# start_enclave_pool.sh — 拉起 shard 0 的 enclave pool（m=3：1 master + 2 slave，c=2）。
#
# 进程拓扑（单机 tcp，端口见 tee-host/config/config.yml 的 enclave_pools.pools[0]）：
#
#   node0 (master) : tee-host rpc=17178  enclave_server=5005  pool_rpc=17100  tee-enclave listen=50051
#   node1 (slave)  : tee-host rpc=17179  enclave_server=5006  pool_rpc=17101  tee-enclave listen=50052
#   node2 (slave)  : tee-host rpc=17180  enclave_server=5007  pool_rpc=17102  tee-enclave listen=50053
#
# 每个 tee-host 进程 = pool 内一个节点（config 的 enclave_pools.self 指定身份）。
# 每个 tee-enclave 用 -listen/-host flag 覆盖，回连各自 tee-host 的 enclave_server。
#
# 用法： bash scripts/start_enclave_pool.sh         # 前台起全部 6 个进程
#        bash scripts/start_enclave_pool.sh build    # 仅编译
#        停止： Ctrl-C（脚本会清理所有子进程）或 killall tee-host tee-enclave
#
# 前置：sharding-blockchain 的 shard rpc_server 已在 12886+shardID 监听（供 master 转发状态/回推 RWSetTx）。
set -e

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
HOST_BIN="$ROOT/tee-host/tee-host"
ENCLAVE_BIN="$ROOT/tee-enclave/tee-enclave"
HOST_CFG="$ROOT/tee-host/config/config.yml"   # node0(master) 直接用；node1/node2 由脚本派生
TMP_DIR="$(mktemp -d)"
PIDS=()

cleanup() {
  echo "[pool] stopping all processes..."
  for pid in "${PIDS[@]}"; do
    kill "$pid" 2>/dev/null || true
  done
  rm -rf "$TMP_DIR"
}
trap cleanup EXIT INT TERM

build() {
  echo "[pool] building tee-host..."
  (cd "$ROOT/tee-host" && make build)
  echo "[pool] building tee-enclave..."
  (cd "$ROOT/tee-enclave" && go build -o "$ENCLAVE_BIN" .)
}

# derive_host_cfg <node_id> <rpc_port> <server_tcp_port> <enclave_tcp_port>
# 从 config.yml 派生一个 slave/节点配置：覆盖 rpc.port、enclave.server_tcp_port、
# enclave.tcp_port（本节点 enclave）、enclave_pools.self.node_id。
derive_host_cfg() {
  local nid="$1" rpc="$2" srv="$3" enc="$4"
  local out="$TMP_DIR/config-node${nid}.yml"
  sed \
    -e "s/^  port: 17178.*/  port: ${rpc}                         # Web服务监听端口 (node${nid})/" \
    -e "s/^  tcp_port: \"50051\".*/  tcp_port: \"${enc}\"               # host->enclave TCP (node${nid} enclave)/" \
    -e "s/^  server_tcp_port: 5005.*/  server_tcp_port: ${srv}           # enclave_server TCP (node${nid})/" \
    -e "s/^    node_id: 0.*/    node_id: ${nid}/" \
    "$HOST_CFG" > "$out"
  echo "$out"
}

launch() {
  build

  # ---- tee-enclave：3 个实例，各占一个 listen 端口，回连各自 tee-host 的 enclave_server ----
  echo "[pool] launching tee-enclave instances..."
  "$ENCLAVE_BIN" -c "$ROOT/tee-enclave/config/config.yml" -listen 0.0.0.0:50051 -host 127.0.0.1:5005 \
    > "$TMP_DIR/enclave-node0.log" 2>&1 &
  PIDS+=($!)
  "$ENCLAVE_BIN" -c "$ROOT/tee-enclave/config/config.yml" -listen 0.0.0.0:50052 -host 127.0.0.1:5006 \
    > "$TMP_DIR/enclave-node1.log" 2>&1 &
  PIDS+=($!)
  "$ENCLAVE_BIN" -c "$ROOT/tee-enclave/config/config.yml" -listen 0.0.0.0:50053 -host 127.0.0.1:5007 \
    > "$TMP_DIR/enclave-node2.log" 2>&1 &
  PIDS+=($!)
  sleep 1

  # ---- tee-host：node0 用 config.yml(master)，node1/node2 用派生配置 ----
  echo "[pool] launching tee-host master (node0)..."
  "$HOST_BIN" start -c "$HOST_CFG" > "$TMP_DIR/host-node0.log" 2>&1 &
  PIDS+=($!)

  cfg1="$(derive_host_cfg 1 17179 5006 50052)"
  echo "[pool] launching tee-host slave (node1) cfg=$cfg1"
  "$HOST_BIN" start -c "$cfg1" > "$TMP_DIR/host-node1.log" 2>&1 &
  PIDS+=($!)

  cfg2="$(derive_host_cfg 2 17180 5007 50053)"
  echo "[pool] launching tee-host slave (node2) cfg=$cfg2"
  "$HOST_BIN" start -c "$cfg2" > "$TMP_DIR/host-node2.log" 2>&1 &
  PIDS+=($!)

  echo ""
  echo "[pool] shard 0 enclave pool is up (m=3, c=2):"
  echo "  master : rpc=127.0.0.1:17178  pool_rpc=127.0.0.1:17100  enclave_server=5005  enclave=50051"
  echo "  slave 1: rpc=127.0.0.1:17179  pool_rpc=127.0.0.1:17101  enclave_server=5006  enclave=50052"
  echo "  slave 2: rpc=127.0.0.1:17180  pool_rpc=127.0.0.1:17102  enclave_server=5007  enclave=50053"
  echo "  logs   : $TMP_DIR/{host,enclave}-node{0,1,2}.log"
  echo "  注入交易到 master : chain 侧 SendBlockTxsToTee 指向 127.0.0.1:17178"
  echo "[pool] Ctrl-C to stop all."
  wait
}

case "${1:-run}" in
  build) build ;;
  run|*) launch ;;
esac
