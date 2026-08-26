# 100k-Block Workload-Drift Experiment (one-click)

Epoch-based GNN account allocation (Symphony IV-D) over **100,000 blocks**
(24250000–24349999, ~34.5M transactions), with **5000 blocks per epoch →
20 epochs**. Unlike the default pipeline, each epoch **trains on epochs ≤ t
and is evaluated on the same training set** (`--eval_on_train`), so all 20
epochs produce metrics:

- **cross-shard transaction ratio** (`cross_shard_ratio`)
- **migrated accounts** vs. previous epoch (`num_migrated`)
- **shard load squared deviation** — variance of per-shard transaction
  counts (`workload_variance`, plus per-shard counts in
  `epoch_shard_loads.csv`)

## Files

| file | role |
|---|---|
| `extract_blocks_BlockTransaction.py` | streams the zip, writes a slim 4-column CSV (`blockNumber,from,to,value`) for the block range; stops early past the end block |
| `run_epoch_allocation.py` | training pipeline; new flags: `--eval_on_train`, `--neg_ratio`; CSV reading is column-pruned for large inputs |
| `run_experiment_100k.sh` | one-click driver: env check → extraction (if CSV missing) → training → plots |
| `plot_epoch_metrics.py` | renders `epoch_metrics_trend.png` + `epoch_shard_loads.png` |

## Setup on the GPU machine

1. Copy this folder to the GPU machine. You need either the 7.5GB
   zip `24250000to24499999_BlockTransaction.zip` placed in this folder (the
   script extracts the 100k-block CSV itself) **or** the pre-extracted slim
   CSV `datasets/transactions_blocks24250000to24349999.csv` (~4GB) — point
   `CSV=/path/to.csv` at it and no zip is needed.
2. Install dependencies (CUDA build of torch + PyG, plus matplotlib):

   ```
   python -m venv .venv
   .venv/bin/pip install torch --index-url https://download.pytorch.org/whl/cu128
   .venv/bin/pip install torch_geometric pandas scikit-learn matplotlib
   ```

## Run

```
./run_experiment_100k.sh
```

Everything is overridable via environment variables, e.g.:

```
TOP_K=0 TRAIN_EPOCHS=2000 NEG_RATIO=0.05 ./run_experiment_100k.sh
```

| var | default | meaning |
|---|---|---|
| `K` | 16 | number of shards |
| `EPOCH_BLOCKS` | 5000 | blocks per epoch (→ 20 epochs) |
| `TRAIN_EPOCHS` | 1000 | GNN rounds per epoch |
| `LR` | 3e-3 | Adam lr |
| `NEG_RATIO` | 0.1 | negative samples per positive edge (per-round CPU cost) |
| `TOP_K` | 5000000 | keep top-K active accounts; **0 = full graph** |
| `LAMBDA_ENTROPY` | 1.0 | entropy weight β (crisper assignments) |
| `OUT_DIR` | outputs_100k | result directory |

Outputs in `$OUT_DIR`: `epoch_metrics.csv` (the 20-epoch metric table),
`epoch_shard_loads.csv`, `epoch_summary.json`, `run.log` (full training
losses), `allocation_epoch*.csv` / `assign_epoch*.npy` (per-epoch
allocations), and the two PNG trend plots.

## Can one RTX 5090 32GB handle it?

Measured on the first 87 blocks (30000 txs) of this dataset:

- **344.5 txs/block** → 100k blocks ≈ **34.5M txs**
- new accounts ≈ 1700–1900 per 3000 txs, barely decaying → estimated
  **10–20M unique accounts** at full scale
- unique directed address pairs ≈ 0.7× txs → estimated **30–50M edges**
  after `to_undirected`

GPU memory model per training round (float32, F=15 features, hidden=64,
K=16): node-side activations ≈ 1.1–1.3 KB/account (x, GCN activations
saved for backward, softmax, migration term), edge-side ≈ 40 B/directed
edge (`edge_index` int64, norm weights, BCE scores).

| configuration | est. GPU RAM | est. wall time | verdict |
|---|---|---|---|
| `TOP_K=5M` (default), 1000 rounds | ~8 GB | ~1–2 h | comfortable |
| `TOP_K=10M`, 1000 rounds | ~13–15 GB | ~2–3 h | fits |
| full graph (`TOP_K=0`), 1000 rounds | ~20–30 GB | ~3–6 h | **borderline** — fragmentation may OOM |
| full graph, 2000 rounds | ~20–30 GB | ~6–10 h | risky |

**Answer: yes, with the default `TOP_K=5000000` cap it runs comfortably in
about 1–2 hours.** The cap keeps the most active accounts; in this
heavy-tailed workload they cover the large majority of transactions
(uncapped accounts fall back to the least-loaded shard at evaluation, same
as the paper's scheduler). The uncapped full graph (~15–20M nodes) sits at
the edge of 32GB — it may fit but can OOM from allocator fragmentation; if
you need it, prefer `HIDDEN=32 NEG_RATIO=0.05` and watch the first epochs.

Non-GPU requirements that actually bind:

- **Host RAM ≥ 64GB**: pandas holds ~34.5M rows and per-epoch groupbys peak
  at ~15–25GB. Graph construction is CPU pandas (~15–25 min total).
- **Disk**: slim CSV ~4GB; `allocation_epoch*.csv` grow to ~1GB each for
  the full graph (~20GB total; much less with TOP_K). Delete them after the
  run if only the metrics matter.
- negative sampling runs on CPU inside PyG; `NEG_RATIO=0.1` keeps it at
  ~0.2–0.5 s/round. Do not leave it at 1.0 for the full graph.

If the run OOMs mid-way, restart with a smaller cap, e.g.
`TOP_K=3000000 HIDDEN=32 NEG_RATIO=0.05 ./run_experiment_100k.sh` —
extraction is skipped automatically once the CSV exists.

## Reading the results for workload drift

- `cross_shard_ratio` flat or rising across the 20 epochs ⇒ the allocation
  does not converge; the workload drifts.
- `num_migrated` growing roughly with `num_accounts` (a stable *ratio* of
  migrated-to-total accounts) ⇒ constant-rate drift, not a one-off.
- `workload_variance` trend + `epoch_shard_loads.png` show whether load
  concentrating on hot shards persists. Note `--eval_on_train` removes the
  new-account fallback effect, so remaining imbalance reflects the
  workload's intrinsic skew rather than unseen accounts.
- Training entropy (`ent=` in `run.log`) stays near ln(16)≈2.77 when
  assignments are fuzzy; `LAMBDA_ENTROPY=1.0` (default here) sharpens them.
