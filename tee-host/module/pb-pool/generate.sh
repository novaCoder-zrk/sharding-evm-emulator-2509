#!/bin/bash
# 重新生成 pb-pool-go（enclave pool 内 master↔slave 的 ReplicateExec/Vote RPC）。
#
# 依赖：protoc、protoc-gen-go、protoc-gen-go-grpc（需在 PATH 中）。
# 与既有 pb 包（用 protoc-gen-gogo 生成）不同，pb-pool 用标准 google protobuf 生成，
# 属独立包，二者可共存。
#
# 用法：在 tee-host 目录下执行  bash module/pb-pool/generate.sh
set -e

PROTO_DIR="module/pb-pool"
OUT_DIR="module/pb-pool-go"

mkdir -p "$OUT_DIR"

protoc \
  --proto_path="$PROTO_DIR" \
  --go_out="$OUT_DIR" --go_opt=paths=source_relative \
  --go-grpc_out="$OUT_DIR" --go-grpc_opt=paths=source_relative \
  "$PROTO_DIR/pool.proto"

# 兼容性补丁：本仓库 grpc-go 为 v1.40.0，仅支持 SupportPackageIsVersion7 且无 grpc.StaticMethod
# （新版 protoc-gen-go-grpc 生成 Version9 + StaticMethod）。重新生成后须回退到 v1.40 兼容形态：
#   1) Version9 -> Version7
#   2) 删除 cOpts := append([]grpc.CallOption{grpc.StaticMethod()}, opts...) 赋值行
#   3) Invoke 调用中的 cOpts... 直接换为 opts...
GRPC_FILE="$OUT_DIR/pool_grpc.pb.go"
sed -i 's/grpc.SupportPackageIsVersion9/grpc.SupportPackageIsVersion7/g' "$GRPC_FILE"
sed -i '/cOpts := append(\[\]grpc.CallOption{grpc.StaticMethod()}, opts\.\.\.)/d' "$GRPC_FILE"
sed -i 's/cOpts\.\.\./opts.../g' "$GRPC_FILE"

echo "pb-pool-go regenerated under $OUT_DIR (patched for grpc v1.40 compatibility)"
