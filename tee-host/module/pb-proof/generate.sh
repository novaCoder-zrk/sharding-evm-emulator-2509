#!/bin/bash
# 重新生成 pb-proof-go（跨分片状态读取的 Merkle proof 认证 RPC）。
#
# 依赖：protoc、protoc-gen-go、protoc-gen-go-grpc（需在 PATH 中）。
# 与既有 pb-pool 相同：标准 protoc-gen-go 生成，独立包，与 protoc-gen-gogo 生成的
# pb-to-chain / pb-enclave-host 共存。
#
# 用法：在 tee-host 目录下执行  bash module/pb-proof/generate.sh
set -e

PROTO_DIR="module/pb-proof"
OUT_DIR="module/pb-proof-go"

mkdir -p "$OUT_DIR"

protoc \
  --proto_path="$PROTO_DIR" \
  --go_out="$OUT_DIR" --go_opt=paths=source_relative \
  --go-grpc_out="$OUT_DIR" --go-grpc_opt=paths=source_relative \
  "$PROTO_DIR/proof.proto"

# 兼容性补丁：本仓库 grpc-go 为 v1.40.0（sharding-blockchain 同），仅支持
# SupportPackageIsVersion7 且无 grpc.StaticMethod（新版 protoc-gen-go-grpc 生成
# Version9 + StaticMethod）。重新生成后须回退到 v1.40 兼容形态：
GRPC_FILE="$OUT_DIR/proof_grpc.pb.go"
sed -i 's/grpc.SupportPackageIsVersion9/grpc.SupportPackageIsVersion7/g' "$GRPC_FILE"
sed -i '/cOpts := append(\[\]grpc.CallOption{grpc.StaticMethod()}, opts\.\.\.)/d' "$GRPC_FILE"
sed -i 's/cOpts\.\.\./opts.../g' "$GRPC_FILE"

echo "pb-proof-go regenerated under $OUT_DIR (patched for grpc v1.40 compatibility)"
