"""
Evaluate account-to-shard allocations.

Strategies:
  - kmeans:     KMeans over per-address activity features
  - random:     uniform random assignment
  - metis:      METIS graph partitioning (pymetis), the paper's baseline
  - scheduler:  Shard Scheduler — new accounts go to the least-loaded shard
  - labels_csv: load an allocation produced elsewhere (e.g. the GNN)

Metrics: cross-shard transaction ratio and shard workload variance
(paper Fig. 6). Addresses without a label (new accounts) fall back to the
currently least-loaded shard instead of being dropped.
"""

import argparse
import json
import os
import sys
from pathlib import Path
from typing import Dict, Tuple

import numpy as np
import pandas as pd
from sklearn.cluster import KMeans

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from datasets.build_address_graph import normalize_transaction_columns  # noqa: E402


def build_address_features(
    df: pd.DataFrame,
    from_col: str = "from_address",
    to_col: str = "to_address",
    block_col: str = "block_number",
) -> Tuple[pd.DataFrame, Dict[str, int]]:
    """
    Build simple, robust features per address for clustering:
      - out_degree, in_degree, total_degree
      - active_blocks, first_block, last_block, recency (normalized)
    Returns dataframe with index=address and a mapping {address -> idx}.
    """
    df = df[[block_col, from_col, to_col]].dropna().copy()
    df[block_col] = df[block_col].astype(int)
    df[from_col] = df[from_col].astype(str)
    df[to_col] = df[to_col].astype(str)

    out_deg = df.groupby(from_col).size().rename("out_degree")
    in_deg = df.groupby(to_col).size().rename("in_degree")
    total = (out_deg.add(in_deg, fill_value=0)).rename("total_degree")

    # Active blocks per address (as sender or receiver)
    long = pd.concat(
        [
            df[[block_col, from_col]].rename(columns={from_col: "address"}),
            df[[block_col, to_col]].rename(columns={to_col: "address"}),
        ],
        ignore_index=True,
    )
    long = long.dropna(subset=["address"])  # safety
    long["address"] = long["address"].astype(str)

    grp = long.groupby(["address"])
    active_blocks = grp[block_col].nunique().rename("active_blocks")
    first_block = grp[block_col].min().rename("first_block")
    last_block = grp[block_col].max().rename("last_block")

    # Merge features
    features = (
        pd.concat([out_deg, in_deg, total, active_blocks, first_block, last_block], axis=1)
        .fillna(0)
        .astype(float)
    )

    # Recency normalized in [0,1] using global block range
    global_min = df[block_col].min()
    global_max = df[block_col].max()
    denom = float(max(global_max - global_min, 1))
    features["recency"] = (features["last_block"] - global_min) / denom

    # Standardize features
    cols = [
        "out_degree",
        "in_degree",
        "total_degree",
        "active_blocks",
        "first_block",
        "last_block",
        "recency",
    ]
    mu = features[cols].mean(axis=0)
    sigma = features[cols].std(axis=0).replace(0, 1.0)
    features[cols] = (features[cols] - mu) / sigma

    addr_to_idx = {addr: i for i, addr in enumerate(features.index.tolist())}
    return features, addr_to_idx


def assign_shards_kmeans(features: pd.DataFrame, k: int, seed: int) -> np.ndarray:
    km = KMeans(n_clusters=k, n_init=10, random_state=seed)
    labels = km.fit_predict(features.values)
    return labels


def assign_shards_random(num_nodes: int, k: int, seed: int) -> np.ndarray:
    rng = np.random.default_rng(seed)
    return rng.integers(low=0, high=k, size=num_nodes)


def assign_shards_metis(
    df: pd.DataFrame,
    addr_to_idx: Dict[str, int],
    k: int,
    from_col: str = "from_address",
    to_col: str = "to_address",
) -> np.ndarray:
    """METIS graph partitioning over the account interaction graph
    (the paper's Sym-metis baseline). Requires pymetis."""
    try:
        import pymetis
    except ImportError as e:
        raise ImportError("metis strategy requires pymetis (pip install pymetis)") from e

    num_nodes = len(addr_to_idx)
    sub = df[df[from_col].isin(addr_to_idx) & df[to_col].isin(addr_to_idx)]
    u = sub[from_col].map(addr_to_idx).to_numpy()
    v = sub[to_col].map(addr_to_idx).to_numpy()
    adjacency = [set() for _ in range(num_nodes)]
    for a, b in zip(u, v):
        if a != b:
            adjacency[a].add(int(b))
            adjacency[b].add(int(a))
    _, labels = pymetis.part_graph(k, adjacency=[sorted(s) for s in adjacency])
    return np.asarray(labels, dtype=int)


def assign_shards_scheduler(
    df: pd.DataFrame,
    addr_to_idx: Dict[str, int],
    k: int,
    from_col: str = "from_address",
    to_col: str = "to_address",
) -> np.ndarray:
    """Shard Scheduler baseline: replay transactions in order; every newly
    seen account is placed on the currently least-loaded shard."""
    num_nodes = len(addr_to_idx)
    labels = np.full(num_nodes, -1, dtype=int)
    loads = np.zeros(k, dtype=float)
    u = df[from_col].map(addr_to_idx).to_numpy()
    v = df[to_col].map(addr_to_idx).to_numpy()
    for a, b in zip(u, v):
        for node in (a, b):
            if not np.isnan(node) and labels[int(node)] < 0:
                labels[int(node)] = int(np.argmin(loads))
        la = labels[int(a)] if not np.isnan(a) else -1
        lb = labels[int(b)] if not np.isnan(b) else -1
        if la >= 0:
            loads[la] += 1
        if lb >= 0 and lb != la:
            loads[lb] += 1
    return labels


def least_loaded_fallback(labels: np.ndarray, sent: np.ndarray, k: int) -> Tuple[np.ndarray, int]:
    """Assign nodes with unknown label (-1) to the currently least-loaded
    shard. `sent` holds per-node transaction counts (workload)."""
    labels = labels.copy()
    unknown = labels < 0
    if not unknown.any():
        return labels, 0
    loads = np.zeros(k, dtype=float)
    np.add.at(loads, labels[~unknown], sent[~unknown])
    labels[unknown] = int(np.argmin(loads))
    return labels, int(unknown.sum())


def evaluate_allocation(
    df: pd.DataFrame,
    addr_to_idx: Dict[str, int],
    labels: np.ndarray,
    k: int,
    from_col: str = "from_address",
    to_col: str = "to_address",
    block_col: str = "block_number",
) -> Tuple[Dict, pd.Series]:
    """Cross-shard ratio, shard workload variance (workload of a shard =
    transactions sent from its accounts) and per-block cross counts."""
    num_nodes = len(addr_to_idx)
    # Workload per node: number of transactions it sent
    sent = df.groupby(from_col).size().reindex(addr_to_idx.keys()).fillna(0.0).to_numpy()
    if (labels < 0).any():
        labels, num_fallback = least_loaded_fallback(labels, sent, k)
    else:
        num_fallback = 0

    sub = df[df[from_col].isin(addr_to_idx) & df[to_col].isin(addr_to_idx)].copy()
    u = sub[from_col].map(addr_to_idx).to_numpy()
    v = sub[to_col].map(addr_to_idx).to_numpy()
    shard_u = labels[u]
    shard_v = labels[v]
    cross = (shard_u != shard_v).astype(np.int32)
    num_tx = int(cross.shape[0])
    num_cross = int(cross.sum())
    ratio = float(num_cross) / float(max(num_tx, 1))
    per_block = pd.Series(cross, index=sub[block_col].astype(int)).groupby(level=0).sum().astype(int)

    # Workload per shard: number of transactions sent by its accounts
    shard_loads = np.zeros(k, dtype=float)
    np.add.at(shard_loads, labels, sent)

    summary = {
        "num_addresses": int(num_nodes),
        "num_transactions": num_tx,
        "num_cross_shard": num_cross,
        "cross_shard_ratio": ratio,
        "num_fallback_assigned": int(num_fallback),
        "shard_workloads": [float(x) for x in shard_loads],
        "workload_variance": float(shard_loads.var()),
        "workload_max_min_ratio": float(shard_loads.max() / shard_loads.min()) if shard_loads.min() > 0 else float("inf"),
    }
    return summary, per_block


def main():
    parser = argparse.ArgumentParser(description="Evaluate cross-shard ratio and workload balance of account allocations")
    parser.add_argument("--input_csv", required=True)
    parser.add_argument("--k", type=int, default=20)
    parser.add_argument("--seed", type=int, default=42)
    parser.add_argument("--strategy", choices=["kmeans", "random", "metis", "scheduler", "labels_csv"], required=True)
    parser.add_argument("--labels_csv", type=str, default=None, help="Path to CSV with columns address,label for labels_csv strategy")
    parser.add_argument("--out_dir", type=str, default=str(Path(__file__).resolve().parent / "outputs"))
    parser.add_argument("--save_per_block", action="store_true")
    args = parser.parse_args()

    df = pd.read_csv(args.input_csv)
    df = normalize_transaction_columns(df)
    features, addr_to_idx = build_address_features(df)
    num_nodes = len(features)

    if args.strategy == "kmeans":
        labels = assign_shards_kmeans(features, k=args.k, seed=args.seed)
    elif args.strategy == "random":
        labels = assign_shards_random(num_nodes, k=args.k, seed=args.seed)
    elif args.strategy == "metis":
        labels = assign_shards_metis(df, addr_to_idx, k=args.k)
    elif args.strategy == "scheduler":
        labels = assign_shards_scheduler(df, addr_to_idx, k=args.k)
    else:
        if not args.labels_csv or not os.path.exists(args.labels_csv):
            raise FileNotFoundError("labels_csv strategy requires --labels_csv path to exist")
        lab_df = pd.read_csv(args.labels_csv)
        if not {"address", "label"}.issubset(lab_df.columns):
            raise ValueError("labels CSV must contain columns: address,label")
        lab_df = lab_df.copy()
        lab_df["address"] = lab_df["address"].astype(str)
        lab_df = lab_df.dropna(subset=["address"])  # safety
        addr_to_label = dict(zip(lab_df["address"], lab_df["label"].astype(int)))
        # Initialize all to unknown (-1), then fill known
        labels = np.full(num_nodes, -1, dtype=int)
        for addr, idx in addr_to_idx.items():
            if addr in addr_to_label:
                labels[idx] = int(addr_to_label[addr])

    summary, per_block = evaluate_allocation(df, addr_to_idx, labels, k=args.k)
    summary.update({"strategy": args.strategy, "k": int(args.k), "seed": int(args.seed)})

    out_dir = Path(args.out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    print(json.dumps(summary, ensure_ascii=False, indent=2))
    with open(out_dir / f"partition_{args.strategy}_k{args.k}_summary.json", "w") as f:
        json.dump(summary, f, ensure_ascii=False, indent=2)

    if args.save_per_block and not per_block.empty:
        per_block.sort_index().to_csv(out_dir / f"partition_{args.strategy}_k{args.k}_per_block.csv", header=["cross_shard_count"])


if __name__ == "__main__":
    main()
