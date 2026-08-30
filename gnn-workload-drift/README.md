# GNN Workload-Drift Experiment (100k blocks, 20 epochs)

Standalone package for the GPU machine. Trains the GNN
account allocation on 100,000 blocks of a transactions CSV you provide,
5000 blocks per epoch → 20 epochs, evaluating each epoch on its own
training set (`--eval_on_train`). Outputs per-epoch cross-shard ratio,
migrated accounts and shard-load variance, plus trend plots.

Full instructions, parameter table and 32 GB GPU feasibility analysis:
**`EXPERIMENT_100K.md`**.

## Quickstart

```
python -m venv .venv
.venv/bin/pip install torch --index-url https://download.pytorch.org/whl/cu128
.venv/bin/pip install -r requirements.txt

# data: bring your own transactions CSV (block_number,from_address,to_address,value)
CSV=/path/to/txs.csv ./run_experiment_100k.sh
```

No dataset is bundled with this repo — provide a transactions CSV via the
`CSV` environment variable.

## Layout

```
run_experiment_100k.sh            one-click driver (env-var configurable)
run_epoch_allocation.py           training / evaluation pipeline
plot_epoch_metrics.py             trend plots
baselines/unsup_cluster.py        GNN model + losses + metrics
datasets/build_address_graph.py   account-graph construction
EXPERIMENT_100K.md                full documentation
```
