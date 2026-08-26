# GNN-based Account Allocation (Symphony)

Unsupervised GNN account-to-shard allocation from Section IV-D of the
Symphony paper. Frequently interacting accounts are placed in the same shard
to reduce the cross-shard transaction ratio while keeping shard workloads
balanced.

## Requirements

```
pip install -r requirements.txt
```

(Tested with torch 2.x + torch_geometric 2.8 on CPU. A ready-to-use
environment can also be created with
`python -m venv .venv --system-site-packages && .venv/bin/pip install -r requirements.txt`.)

## Data format

The pipeline consumes a transaction CSV with columns:

```
block_number,from_address,to_address[,value]
```

- `value` is optional; without it, amount features are zero and edge weights
  are transaction counts.
- If `block_number` is missing, `run_epoch_allocation.py` falls back to the
  row index, i.e. an epoch becomes a chunk of `--epoch_len` transactions.
- Raw BlockTransaction exports (e.g. `datasets/transactions_first10000.csv`,
  with columns `blockNumber,...,from,to,...,value`) are detected
  automatically: `blockNumber`/`from`/`to` are mapped onto the standard
  schema, and rows without a `to` address (contract creations) are dropped.

Example: convert a BlockEmulator `selectedTxs_*.csv` (no header, from=col 4,
to=col 5, value=col 9, 0-based) with

```python
import pandas as pd, numpy as np
raw = pd.read_csv("selectedTxs_300K.csv", header=None, dtype=str)
pd.DataFrame({
    "block_number": np.arange(len(raw)),
    "from_address": raw[3], "to_address": raw[4],
    "value": pd.to_numeric(raw[8], errors="coerce").fillna(0.0),
}).to_csv("txs_std.csv", index=False)
```

## Model

Two-stage architecture (paper Eq. 1-2): an L-layer `GCNConv` encoder directly
outputs `Z ∈ R^{N×K}` (K = number of shards); `S = softmax(Z)` is the soft
allocation matrix. Training minimizes

```
L = L_rec + α·L_bal + β·L_ent + γ·L_smo + ω·L_mig
```

- `L_rec` graph reconstruction from Z (Eq. 3)
- `L_bal` workload-weighted balance — b_i = #transactions of account i (Eq. 4)
- `L_ent` entropy of S, crisp assignments (Eq. 5)
- `L_smo` smoothness of S over edges (Eq. 6)
- `L_mig` migration penalty vs. previous epoch allocation (Eq. 7)

Paper defaults (Table I): `lr=3e-4`, 2 GCNConv layers, 64 hidden units,
`α=0.5, β=0.2, γ=0.1, ω=0.1`. Note: with `lr=3e-4` the soft assignment needs
several hundred training epochs to become crisp; raise `--epochs` (e.g. 1000)
or `--lr` if allocations look fuzzy (entropy ≈ ln K in the logs).

## Running

1. Build the account graph (adds node workload `b_i` and per-edge tx counts):

```
python ./datasets/build_address_graph.py --input_csv txs_std.csv --out_pt datasets/processed/address_graph.pt
```

2. Train a single-shot allocation (saves embeddings, soft assignment
   `balanced_assign.npy`, `balanced_labels.csv` and metrics incl. cross-shard
   ratio and shard workload variance):

```
python ./baselines/unsup_cluster.py --graph_pt datasets/processed/address_graph.pt --mode balanced --k 16
```

   `--mode baseline` trains a reconstruction-only embedding + KMeans for
   comparison. `--prev_assign/--prev_mask` accept a previous epoch's soft
   allocation to enable the migration loss.

3. Epoch-based pipeline (paper Section III-C): for each epoch t, retrain on
   all transactions of epochs < t, apply the migration penalty against epoch
   t-1, then evaluate on epoch t (cross-shard ratio, workload variance,
   #migrated accounts, #new accounts). New accounts fall back to the
   least-loaded shard. Writes `epoch_metrics.csv`, `epoch_summary.json` and
   per-epoch `allocation_epoch*.csv` / `assign_epoch*.npy`.

```
python run_epoch_allocation.py --input_csv txs_std.csv --k 16 --epoch_len 10000
```

   `--epoch_by rows` makes an epoch a chunk of `--epoch_len` consecutive
   transactions instead of blocks. In addition to `epoch_metrics.csv` the
   script writes `epoch_shard_loads.csv` (per-epoch per-shard transaction
   counts). `plot_epoch_metrics.py --out_dir <out_dir>` renders the
   per-epoch metric trends (cross-shard ratio, workload variance,
   migrations, per-shard loads) as PNGs for workload-drift analysis.

4. Baselines and evaluation (cross-shard ratio + workload variance, paper
   Fig. 6): strategies `random`, `kmeans`, `metis` (needs pymetis),
   `scheduler` (least-loaded shard for new accounts), `labels_csv` (evaluate a
   saved allocation, e.g. `outputs/allocation_epoch9.csv`).

For the 100k-block / 20-epoch workload-drift experiment with one-click GPU
execution (`--eval_on_train`), see `EXPERIMENT_100K.md`.

```
python ./baselines/partition_eval.py --input_csv txs_std.csv --strategy metis --k 16
python ./baselines/partition_eval.py --input_csv txs_std.csv --strategy labels_csv --labels_csv outputs/allocation_epoch9.csv --k 16
```

## Other files

`utils/`, `Experiment_config.yaml`, `datasets/WTH.csv` and
`datasets/build_transactions_dataset.py` belong to a separate TimeGNN
multivariate time-series experiment and are not part of the sharding
allocation pipeline.
