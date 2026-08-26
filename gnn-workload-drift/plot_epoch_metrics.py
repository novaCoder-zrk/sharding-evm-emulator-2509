#!/usr/bin/env python3
"""Plot per-epoch allocation metrics (workload-drift analysis).

Reads epoch_metrics.csv and epoch_shard_loads.csv produced by
run_epoch_allocation.py and writes:
  - epoch_metrics_trend.png : cross-shard ratio, workload variance (squared
    deviation of per-shard tx counts), migrated accounts, account growth
  - epoch_shard_loads.png   : per-shard transaction count per epoch

Usage:
    python plot_epoch_metrics.py --out_dir outputs_30000
"""

import argparse
from pathlib import Path

import matplotlib
matplotlib.use("Agg")
import matplotlib.pyplot as plt
import pandas as pd


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--out_dir", default="outputs_30000")
    parser.add_argument("--k", type=int, default=16)
    args = parser.parse_args()
    out_dir = Path(args.out_dir)

    m = pd.read_csv(out_dir / "epoch_metrics.csv")

    fig, axes = plt.subplots(2, 2, figsize=(12, 8))

    ax = axes[0, 0]
    ax.plot(m["epoch"], m["cross_shard_ratio"], "o-", label="eval epoch")
    ax.plot(m["epoch"], m["train_cross_shard_ratio"], "s--", label="training history")
    ax.set_xlabel("epoch"); ax.set_ylabel("cross-shard tx ratio")
    ax.set_title("Cross-shard ratio per epoch"); ax.legend(); ax.grid(alpha=0.3)

    ax = axes[0, 1]
    ax.plot(m["epoch"], m["workload_variance"], "o-", color="tab:red")
    ax.set_xlabel("epoch"); ax.set_ylabel("variance of per-shard tx counts")
    ax.set_title("Workload squared deviation (variance) per epoch"); ax.grid(alpha=0.3)

    ax = axes[1, 0]
    ax.plot(m["epoch"], m["num_migrated"], "o-", color="tab:green", label="migrated accounts")
    ax.plot(m["epoch"], m["num_accounts"], "s--", color="tab:gray", label="total accounts")
    ax.set_xlabel("epoch"); ax.set_ylabel("#accounts")
    ax.set_title("Account migration per epoch"); ax.legend(); ax.grid(alpha=0.3)

    ax = axes[1, 1]
    ax.plot(m["epoch"], m["txs_touching_new_accounts"], "o-", color="tab:purple")
    ax.plot(m["epoch"], m["num_tx"], "s--", color="tab:gray", label="total txs")
    ax.set_xlabel("epoch"); ax.set_ylabel("#txs")
    ax.set_title("Txs touching previously unseen accounts"); ax.legend(); ax.grid(alpha=0.3)

    fig.tight_layout()
    p1 = out_dir / "epoch_metrics_trend.png"
    fig.savefig(p1, dpi=150)
    print("saved", p1)

    loads_path = out_dir / "epoch_shard_loads.csv"
    if loads_path.exists():
        sl = pd.read_csv(loads_path)
        piv = sl.pivot(index="epoch", columns="shard", values="load")
        fig, ax = plt.subplots(figsize=(12, 6))
        for c in piv.columns:
            ax.plot(piv.index, piv[c], marker=".", alpha=0.75, label=f"shard {c}")
        ideal = piv.sum(axis=1) / piv.shape[1]
        ax.plot(piv.index, ideal, "k--", lw=2, label="ideal (equal share)")
        ax.set_xlabel("epoch"); ax.set_ylabel("#txs sent from shard accounts")
        ax.set_title("Per-shard workload per epoch")
        ax.legend(ncol=4, fontsize=8); ax.grid(alpha=0.3)
        fig.tight_layout()
        p2 = out_dir / "epoch_shard_loads.png"
        fig.savefig(p2, dpi=150)
        print("saved", p2)


if __name__ == "__main__":
    main()
