import argparse
import json
import os
from pathlib import Path
from typing import Dict, Tuple

import numpy as np
import pandas as pd
from sklearn.cluster import KMeans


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


def compute_cross_shard_counts(
    df: pd.DataFrame,
    addr_to_idx: Dict[str, int],
    labels: np.ndarray,
    from_col: str = "from_address",
    to_col: str = "to_address",
    block_col: str = "block_number",
) -> Tuple[int, int, float, pd.Series]:
    """
    Returns: (num_tx, num_cross, ratio, per_block_cross_counts)
    """
    sub = df[[block_col, from_col, to_col]].dropna().copy()
    sub[block_col] = sub[block_col].astype(int)
    sub[from_col] = sub[from_col].astype(str)
    sub[to_col] = sub[to_col].astype(str)

    # Map to indices; drop tx with unseen addresses
    sub = sub[sub[from_col].isin(addr_to_idx) & sub[to_col].isin(addr_to_idx)]
    if sub.empty:
        return 0, 0, 0.0, pd.Series(dtype=int)

    u = sub[from_col].map(addr_to_idx).to_numpy()
    v = sub[to_col].map(addr_to_idx).to_numpy()
    shard_u = labels[u]
    shard_v = labels[v]
    # Drop transactions where either endpoint has unknown label (<0)
    known_mask = (shard_u >= 0) & (shard_v >= 0)
    if not known_mask.all():
        sub = sub[known_mask]
        shard_u = shard_u[known_mask]
        shard_v = shard_v[known_mask]
    cross = (shard_u != shard_v).astype(np.int32)
    num_tx = int(cross.shape[0])
    num_cross = int(cross.sum())
    ratio = float(num_cross) / float(max(num_tx, 1))
    per_block = pd.Series(cross, index=sub[block_col]).groupby(level=0).sum().astype(int)
    return num_tx, num_cross, ratio, per_block


def main():
    parser = argparse.ArgumentParser(description="Evaluate cross-shard counts with KMeans and random baselines")
    parser.add_argument("--input_csv", required=True)
    parser.add_argument("--k", type=int, default=20)
    parser.add_argument("--seed", type=int, default=42)
    parser.add_argument("--strategy", choices=["kmeans", "random", "labels_csv"], required=True)
    parser.add_argument("--labels_csv", type=str, default=None, help="Path to CSV with columns address,label for labels_csv strategy")
    parser.add_argument("--out_dir", type=str, default=str(Path(__file__).resolve().parent / "outputs"))
    parser.add_argument("--save_per_block", action="store_true")
    args = parser.parse_args()

    df = pd.read_csv(args.input_csv)
    features, addr_to_idx = build_address_features(df)
    num_nodes = len(features)

    if args.strategy == "kmeans":
        labels = assign_shards_kmeans(features, k=args.k, seed=args.seed)
    elif args.strategy == "random":
        labels = assign_shards_random(num_nodes, k=args.k, seed=args.seed)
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

    num_tx, num_cross, ratio, per_block = compute_cross_shard_counts(df, addr_to_idx, labels)

    out_dir = Path(args.out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    summary = {
        "strategy": args.strategy,
        "k": int(args.k),
        "seed": int(args.seed),
        "num_addresses": int(num_nodes),
        "num_transactions": int(num_tx),
        "num_cross_shard": int(num_cross),
        "cross_shard_ratio": float(ratio),
    }
    print(json.dumps(summary, ensure_ascii=False, indent=2))
    with open(out_dir / f"partition_{args.strategy}_k{args.k}_summary.json", "w") as f:
        json.dump(summary, f, ensure_ascii=False, indent=2)

    if args.save_per_block and not per_block.empty:
        per_block.sort_index().to_csv(out_dir / f"partition_{args.strategy}_k{args.k}_per_block.csv", header=["cross_shard_count"]) 


if __name__ == "__main__":
    main()


