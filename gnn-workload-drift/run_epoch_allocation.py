#!/usr/bin/env python
"""
Epoch-based GNN account allocation pipeline (Symphony, Sections III-C & IV-D).

The system operates in epochs. At the configuration phase of each epoch the
GNN is (re)trained on the transaction history seen so far and produces a new
account allocation S; accounts then migrate across shards. A migration
penalty (Eq. 7) against the previous epoch allocation keeps assignments
stable, so the allocation converges after a few epochs.

For every epoch t >= 1 this script:
  1. builds the account graph from all transactions of epochs < t,
  2. trains the allocation network (with migration loss vs. epoch t-1),
  3. evaluates the allocation on the transactions of epoch t: cross-shard
     transaction ratio and shard workload variance (paper Fig. 6),
  4. counts migrated accounts and newly seen accounts.

Accounts that appear only in the evaluation epoch (never seen in training)
fall back to the currently least-loaded shard, like the paper's shard
scheduler does for new accounts.

Input CSV: columns block_number, from_address, to_address [, value].
If block_number is missing the row index is used, so an "epoch" is then a
chunk of --epoch_len transactions. Column names are configurable.

Usage:
    python run_epoch_allocation.py --input_csv <txs.csv> --k 16
"""

import argparse
import json
import os
import sys
from pathlib import Path
from typing import Dict, Optional, Tuple

import numpy as np
import pandas as pd
import torch

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from baselines.unsup_cluster import (  # noqa: E402
    allocation_report,
    train_allocation_model,
)
from datasets.build_address_graph import (  # noqa: E402
    COLUMN_ALIASES,
    build_address_graph_data,
    normalize_transaction_columns,
)


def load_transactions(
    input_csv: str,
    from_col: str,
    to_col: str,
    block_col: str,
    value_col: str,
) -> pd.DataFrame:
    # Only the columns the pipeline needs; keeps RAM manageable on very
    # large raw BlockTransaction exports (100k blocks ~ tens of millions of rows).
    needed = {from_col, to_col, block_col, value_col}
    for std, aliases in COLUMN_ALIASES.items():
        needed.add(std)
        needed.update(aliases)
    df = pd.read_csv(input_csv, usecols=lambda c: c in needed)
    df = normalize_transaction_columns(df, from_col, to_col, block_col, value_col)
    if block_col not in df.columns:
        df[block_col] = np.arange(len(df), dtype=np.int64)
    df = df.dropna(subset=[from_col, to_col]).reset_index(drop=True)
    df[from_col] = df[from_col].astype(str)
    df[to_col] = df[to_col].astype(str)
    df[block_col] = df[block_col].astype(np.int64)
    return df


def align_prev_allocation(
    addresses: list,
    prev: Optional[Dict[str, np.ndarray]],
    k: int,
) -> Tuple[Optional[torch.Tensor], Optional[torch.Tensor]]:
    """Build S_prev [N,K] and mask [N] aligned to the current node order.
    Accounts without a previous allocation get mask 0 (excluded from L_mig)."""
    if prev is None:
        return None, None
    prev_assign = np.zeros((len(addresses), k), dtype=np.float32)
    prev_mask = np.zeros(len(addresses), dtype=np.float32)
    for i, addr in enumerate(addresses):
        vec = prev.get(addr)
        if vec is not None:
            prev_assign[i] = vec
            prev_mask[i] = 1.0
    return torch.tensor(prev_assign), torch.tensor(prev_mask)


def evaluate_epoch(
    eval_df: pd.DataFrame,
    addr_to_label: Dict[str, int],
    shard_loads: np.ndarray,
    k: int,
    from_col: str,
    to_col: str,
) -> Dict[str, float]:
    """Cross-shard ratio and shard workload variance of one epoch under the
    given allocation. Unknown addresses fall back to the least-loaded shard."""
    fallback = int(np.argmin(shard_loads)) if shard_loads.sum() > 0 else 0
    shard_from = eval_df[from_col].map(addr_to_label).fillna(fallback).astype(int).to_numpy()
    shard_to = eval_df[to_col].map(addr_to_label).fillna(fallback).astype(int).to_numpy()
    num_new = int((~eval_df[from_col].isin(addr_to_label) | ~eval_df[to_col].isin(addr_to_label)).sum())

    cross = shard_from != shard_to
    num_tx = int(cross.shape[0])
    num_cross = int(cross.sum())

    # Workload of a shard = number of transactions sent from its accounts
    loads = np.bincount(shard_from, minlength=k).astype(float)
    return {
        "num_tx": num_tx,
        "num_cross_shard": num_cross,
        "cross_shard_ratio": float(num_cross / max(num_tx, 1)),
        "workload_variance": float(loads.var()),
        "workload_std": float(loads.std()),
        "workload_max_min_ratio": float(loads.max() / loads.min()) if loads.min() > 0 else float("inf"),
        "txs_touching_new_accounts": num_new,
        "shard_loads": [float(v) for v in loads],
    }


def load_allocation_config(path=None):
    """读取 allocation_config.yaml（扁平 key: value；零依赖手写解析）。

    用于把交付用的随机数种子等固定到配置文件：默认不训练，仅保证复现路径完整。
    """
    cfg_path = Path(path) if path else Path(__file__).resolve().parent / "allocation_config.yaml"
    cfg = {}
    if not cfg_path.exists():
        return cfg
    try:
        for line in cfg_path.read_text(encoding="utf-8").splitlines():
            line = line.split("#", 1)[0].strip()
            if not line or ":" not in line:
                continue
            key, _, val = line.partition(":")
            val = val.strip()
            try:
                val = int(val)
            except ValueError:
                try:
                    val = float(val)
                except ValueError:
                    pass
            cfg[key.strip()] = val
    except OSError as exc:  # 文件不可读时忽略，保持 CLI 行为不变
        print(f"[allocation_config] ignored ({exc})")
    return cfg


def apply_allocation_config(parser, args):
    """CLI 未显式给出的参数回填 allocation_config.yaml 的值。"""
    cfg = load_allocation_config()
    if not cfg:
        args.seed = int(args.seed)
        return
    provided = {a for a in sys.argv[1:] if a.startswith("--")}
    for key, val in cfg.items():
        flag = f"--{key}"
        if hasattr(args, key) and flag not in provided:
            setattr(args, key, type(getattr(args, key))(val))
    args.seed = int(args.seed)
    print(f"[allocation_config] applied: seed={args.seed} (from allocation_config.yaml)")


def main() -> None:
    parser = argparse.ArgumentParser(description="Epoch-based GNN account allocation (Symphony IV-D)")
    parser.add_argument("--input_csv", required=True, help="Transactions CSV")
    parser.add_argument("--k", type=int, default=16, help="Number of shards")
    parser.add_argument("--epoch_len", type=int, default=10000, help="Blocks (or rows) per epoch")
    parser.add_argument("--epoch_by", choices=["blocks", "rows"], default="blocks",
                        help="Epoch unit: blocks = --epoch_len consecutive blocks per epoch; "
                             "rows = --epoch_len consecutive transactions per epoch")
    parser.add_argument("--eval_on_train", action="store_true",
                        help="Use the training set as the test set: at epoch t train on epochs <= t "
                             "and evaluate on the same data (all epochs are evaluated, including the "
                             "first). Default: train on epochs < t and evaluate on epoch t.")
    parser.add_argument("--top_k", type=int, default=0, help="Keep top-K active training addresses (0=all)")
    parser.add_argument("--train_epochs", type=int, default=300, help="GNN training epochs per epoch")
    parser.add_argument("--patience", type=int, default=20,
                        help="Early stopping patience: stop if loss does not decrease for this many epochs (0=disabled)")
    parser.add_argument("--neg_ratio", type=float, default=1.0,
                        help="Negative samples per positive edge in L_rec; lower it (e.g. 0.1) for "
                             "large graphs — negative sampling is the main per-round CPU cost")
    parser.add_argument("--hidden", type=int, default=64)
    parser.add_argument("--lr", type=float, default=3e-4)
    parser.add_argument("--lambda_balance", type=float, default=0.5)
    parser.add_argument("--lambda_entropy", type=float, default=0.2)
    parser.add_argument("--lambda_smooth", type=float, default=0.1)
    parser.add_argument("--lambda_mig", type=float, default=0.1)
    parser.add_argument("--seed", type=int, default=42)
    parser.add_argument("--from_col", type=str, default="from_address")
    parser.add_argument("--to_col", type=str, default="to_address")
    parser.add_argument("--block_col", type=str, default="block_number")
    parser.add_argument("--value_col", type=str, default="value")
    parser.add_argument("--out_dir", type=str, default=str(Path(__file__).resolve().parent / "outputs"))
    args = parser.parse_args()

    # 固定配置：allocation_config.yaml（交付随机数/超参基线，保证可复现；种子固定为 42）。
    # 显式命令行参数优先于配置文件。
    apply_allocation_config(parser, args)

    df = load_transactions(args.input_csv, args.from_col, args.to_col, args.block_col, args.value_col)
    min_block = int(df[args.block_col].min())
    if args.epoch_by == "rows":
        # Epoch = chunk of --epoch_len consecutive transactions (row order = time order)
        df["epoch"] = (np.arange(len(df), dtype=np.int64) // args.epoch_len).astype(int)
    else:
        df["epoch"] = ((df[args.block_col] - min_block) // args.epoch_len).astype(int)
    epoch_ids = sorted(df["epoch"].unique())
    print(f"Loaded {len(df)} txs, blocks {min_block}..{int(df[args.block_col].max())}, "
          f"{len(epoch_ids)} epochs of {args.epoch_len} {args.epoch_by}")

    out_dir = Path(args.out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)

    prev_soft: Optional[Dict[str, np.ndarray]] = None  # address -> S_i of previous epoch
    prev_labels: Optional[Dict[str, int]] = None
    rows = []
    shard_load_rows = []  # per-epoch per-shard eval transaction counts

    epoch_iter = epoch_ids if args.eval_on_train else epoch_ids[1:]
    if args.eval_on_train:
        print("eval_on_train: each epoch trains on epochs <= t and is evaluated on the same data")

    for t in epoch_iter:
        if args.eval_on_train:
            train_df = df[df["epoch"] <= t]
            eval_df = train_df
        else:
            train_df = df[df["epoch"] < t]
            eval_df = df[df["epoch"] == t]
        data = build_address_graph_data(
            train_df,
            top_k_addresses=args.top_k,
            from_col=args.from_col,
            to_col=args.to_col,
            block_col=args.block_col,
            value_col=args.value_col,
        )
        prev_assign, prev_mask = align_prev_allocation(list(data.addresses), prev_soft, args.k)
        _, _, assign = train_allocation_model(
            data,
            k=args.k,
            hidden=args.hidden,
            lr=args.lr,
            epochs=args.train_epochs,
            patience=args.patience,
            neg_ratio=args.neg_ratio,
            lambda_balance=args.lambda_balance,
            lambda_entropy=args.lambda_entropy,
            lambda_smooth=args.lambda_smooth,
            lambda_mig=args.lambda_mig,
            prev_assign=prev_assign,
            prev_mask=prev_mask,
            seed=args.seed,
            log_prefix=f"[Epoch {t}]",
        )
        labels = assign.argmax(dim=-1).numpy()
        addr_to_label = dict(zip(data.addresses, labels.tolist()))

        # Migration statistics vs. previous epoch
        num_migrated = 0
        if prev_labels is not None:
            common = set(addr_to_label) & set(prev_labels)
            num_migrated = sum(1 for a in common if addr_to_label[a] != prev_labels[a])

        train_report = allocation_report(labels, data, k=args.k)
        shard_loads = np.asarray(train_report.get("shard_workloads", [0.0] * args.k))
        eval_report = evaluate_epoch(eval_df, addr_to_label, shard_loads, args.k, args.from_col, args.to_col)
        eval_shard_loads = eval_report.pop("shard_loads")
        for s, load in enumerate(eval_shard_loads):
            shard_load_rows.append({"epoch": int(t), "shard": s, "load": load})

        row = {
            "epoch": int(t),
            "num_accounts": int(data.num_nodes),
            "num_migrated": int(num_migrated),
            "train_cross_shard_ratio": train_report["cross_shard_ratio"],
            **eval_report,
        }
        rows.append(row)
        print(f"[Epoch {t}] {json.dumps(row)}")

        prev_soft = {addr: assign[i].numpy() for i, addr in enumerate(data.addresses)}
        prev_labels = addr_to_label

        # Persist this epoch's allocation
        with open(out_dir / f"allocation_epoch{t}.csv", "w") as f:
            f.write("address,label\n")
            for addr, lab in addr_to_label.items():
                f.write(f"{addr},{lab}\n")
        np.save(out_dir / f"assign_epoch{t}.npy", assign.numpy())

    result_df = pd.DataFrame(rows)
    result_df.to_csv(out_dir / "epoch_metrics.csv", index=False)
    pd.DataFrame(shard_load_rows).to_csv(out_dir / "epoch_shard_loads.csv", index=False)
    summary = {
        "k": args.k,
        "epoch_by": args.epoch_by,
        "epoch_len": args.epoch_len,
        "num_epochs_evaluated": len(rows),
        "mean_cross_shard_ratio": float(result_df["cross_shard_ratio"].mean()) if rows else None,
        "mean_workload_variance": float(result_df["workload_variance"].mean()) if rows else None,
        "final_epoch_migrated": int(rows[-1]["num_migrated"]) if rows else 0,
    }
    with open(out_dir / "epoch_summary.json", "w") as f:
        json.dump(summary, f, indent=2)
    print("Summary:", json.dumps(summary, indent=2))


if __name__ == "__main__":
    main()
