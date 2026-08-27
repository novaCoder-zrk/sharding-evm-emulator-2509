#!/bin/bash
# 重新生成 pb-challenge-go（enclave 注册/质押 Commit-Reveal + 四种 Challenge RPC）。
#
# 依赖：protoc、protoc-gen-go、protoc-gen-go-grpc（需在 PATH 中）。
# 与既有 pb-pool / pb-proof 相同：标准 protoc-gen-go 生成，独立包，
# 与 protoc-gen-gogo 生成的 pb-to-chain 共存。
#
# 用法：在 tee-host 目录下执行  bash module/pb-challenge/generate.sh
set -e

PROTO_DIR="module/pb-challenge"
OUT_DIR="module/pb-challenge-go"

mkdir -p "$OUT_DIR"

protoc \
  --proto_path="$PROTO_DIR" \
  --go_out="$OUT_DIR" --go_opt=paths=source_relative \
  --go-grpc_out="$OUT_DIR" --go-grpc_opt=paths=source_relative \
  "$PROTO_DIR/challenge.proto"

# 兼容性补丁：同 pb-proof/generate.sh（grpc v1.40 → Version7 + 无 StaticMethod）
GRPC_FILE="$OUT_DIR/challenge_grpc.pb.go"
sed -i 's/grpc.SupportPackageIsVersion9/grpc.SupportPackageIsVersion7/g' "$GRPC_FILE"
sed -i '/cOpts := append(\[\]grpc.CallOption{grpc.StaticMethod()}, opts\.\.\.)/d' "$GRPC_FILE"
sed -i 's/cOpts\.\.\./opts.../g' "$GRPC_FILE"

echo "pb-challenge-go regenerated under $OUT_DIR (patched for grpc v1.40 compatibility)"
