#!/usr/bin/env bash
# One-click workload-drift experiment:
#   100k blocks (24250000-24349999), 5000 blocks per epoch -> 20 epochs,
#   train on epochs <= t, evaluate on the same training set (--eval_on_train).
#
# Usage:
#   ./run_experiment_100k.sh
# Override any parameter via environment, e.g.:
#   TOP_K=0 TRAIN_EPOCHS=2000 ./run_experiment_100k.sh
set -euo pipefail
cd "$(dirname "$0")"

# ----------------------------- configuration --------------------------------
# Input CSV: a transactions file with columns block_number, from_address,
# to_address [, value]. Provide your own via CSV=/path/to/txs.csv.
# (No dataset is bundled — bring your own transaction export.)
CSV=${CSV:-datasets/transactions.csv}

K=${K:-16}                       # number of shards
EPOCH_BLOCKS=${EPOCH_BLOCKS:-5000}   # blocks per epoch -> 20 epochs
TRAIN_EPOCHS=${TRAIN_EPOCHS:-1000}   # GNN training rounds per epoch
LR=${LR:-3e-3}
HIDDEN=${HIDDEN:-64}
NEG_RATIO=${NEG_RATIO:-0.1}      # negative samples per positive edge
TOP_K=${TOP_K:-5000000}          # keep top-K active accounts (0 = full graph)
LAMBDA_ENTROPY=${LAMBDA_ENTROPY:-1.0}
OUT_DIR=${OUT_DIR:-outputs_100k}
SEED=${SEED:-42}

# ------------------------------ environment ---------------------------------
if [ -x .venv/bin/python ]; then PY=.venv/bin/python; else PY=python3; fi
echo "python: $PY"
"$PY" - <<'EOF'
import torch
print("torch", torch.__version__, "| cuda available:", torch.cuda.is_available(),
      "| device:", torch.cuda.get_device_name(0) if torch.cuda.is_available() else "CPU ONLY")
import torch_geometric, pandas, matplotlib  # noqa: F401
EOF

# -------------------------------- input -------------------------------------
if [ ! -s "$CSV" ]; then
    echo "ERROR: input CSV not found or empty: $CSV" >&2
    echo "Provide a transactions CSV (columns: block_number, from_address," >&2
    echo "to_address [, value]) via: CSV=/path/to/txs.csv ./run_experiment_100k.sh" >&2
    exit 1
fi
echo "using input CSV: $CSV"

# -------------------------------- training ----------------------------------
mkdir -p "$OUT_DIR"
"$PY" run_epoch_allocation.py \
    --input_csv "$CSV" \
    --k "$K" \
    --epoch_by blocks --epoch_len "$EPOCH_BLOCKS" \
    --eval_on_train \
    --train_epochs "$TRAIN_EPOCHS" --lr "$LR" --hidden "$HIDDEN" \
    --neg_ratio "$NEG_RATIO" --top_k "$TOP_K" \
    --lambda_entropy "$LAMBDA_ENTROPY" \
    --seed "$SEED" \
    --out_dir "$OUT_DIR" 2>&1 | tee "${OUT_DIR}/run.log"

# --------------------------------- plots ------------------------------------
"$PY" plot_epoch_metrics.py --out_dir "$OUT_DIR" --k "$K"

echo
echo "Done. Metrics:  $OUT_DIR/epoch_metrics.csv, $OUT_DIR/epoch_shard_loads.csv"
echo "Plots:    $OUT_DIR/epoch_metrics_trend.png, $OUT_DIR/epoch_shard_loads.png"
echo "Summary:  $OUT_DIR/epoch_summary.json"
