# GNN Workload-Drift Experiment (100k blocks, 20 epochs)

Standalone package for the GPU machine. Trains the Symphony IV-D GNN
account allocation on 100,000 blocks (24250000–24349999, ~34.5M txs),
5000 blocks per epoch → 20 epochs, evaluating each epoch on its own
training set (`--eval_on_train`). Outputs per-epoch cross-shard ratio,
migrated accounts and shard-load variance, plus trend plots.

Full instructions, parameter table and RTX 5090 32GB feasibility analysis:
**`EXPERIMENT_100K.md`**.

## Quickstart

```
python -m venv .venv
.venv/bin/pip install torch --index-url https://download.pytorch.org/whl/cu128
.venv/bin/pip install -r requirements.txt

# data: put the zip next to this README, or point ZIP_PATH / CSV at it
./run_experiment_100k.sh
```

Data options (one of):
- place `24250000to24499999_BlockTransaction.zip` (7.5GB) in this folder —
  the script extracts the 100k-block slim CSV itself;
- or copy the pre-extracted
  `datasets/transactions_blocks24250000to24349999.csv` (~4GB) here —
  extraction is skipped automatically.

## Layout

```
run_experiment_100k.sh            one-click driver (env-var configurable)
run_epoch_allocation.py           training / evaluation pipeline
extract_blocks_BlockTransaction.py  zip -> slim CSV extractor
plot_epoch_metrics.py             trend plots
baselines/unsup_cluster.py        GNN model + losses + metrics
datasets/build_address_graph.py   account-graph construction
EXPERIMENT_100K.md                full documentation
```
