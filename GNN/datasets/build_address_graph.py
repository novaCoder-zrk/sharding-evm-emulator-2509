import argparse
import os
from typing import Dict, List, Tuple

import numpy as np
import pandas as pd
import torch
from torch_geometric.data import Data
from torch_geometric.utils import to_undirected


def _select_top_addresses(
    df: pd.DataFrame,
    top_k: int,
    from_col: str,
    to_col: str,
) -> List[str]:
    """
    Rank addresses by total activity count (as sender or receiver) and
    return the top_k list. If top_k <= 0, return all.
    """
    all_addr = pd.concat(
        [df[from_col].astype(str), df[to_col].astype(str)], ignore_index=True
    )
    if top_k is None or top_k <= 0:
        return all_addr.value_counts().index.tolist()
    return all_addr.value_counts().head(int(top_k)).index.tolist()


def _build_edge_index_and_weight(
    df: pd.DataFrame,
    addr_to_idx: Dict[str, int],
    from_col: str,
    to_col: str,
    value_col: str,
    directed: bool,
) -> Tuple[torch.Tensor, torch.Tensor]:
    """
    Aggregate multiple transactions between the same pair as a single edge
    with weight equal to the sum of values (or counts if value_col missing).
    """
    # Filter to nodes we keep
    sub = df[df[from_col].isin(addr_to_idx.keys()) & df[to_col].isin(addr_to_idx.keys())]
    if value_col in sub.columns:
        sub = sub[[from_col, to_col, value_col]].copy()
        sub[value_col] = sub[value_col].astype(float)
        agg = (
            sub.groupby([from_col, to_col], as_index=False)[value_col]
            .sum()
            .rename(columns={value_col: "weight"})
        )
    else:
        agg = (
            sub.groupby([from_col, to_col], as_index=False)
            .size()
            .rename(columns={"size": "weight"})
        )

    # Map to indices
    agg["u"] = agg[from_col].map(addr_to_idx)
    agg["v"] = agg[to_col].map(addr_to_idx)

    u = torch.tensor(agg["u"].to_numpy(), dtype=torch.long)
    v = torch.tensor(agg["v"].to_numpy(), dtype=torch.long)
    w = torch.tensor(agg["weight"].to_numpy(), dtype=torch.float)

    edge_index = torch.stack([u, v], dim=0)
    edge_weight = w

    if not directed:
        edge_index, edge_weight = to_undirected(edge_index, edge_attr=edge_weight, reduce="sum")

    return edge_index, edge_weight


def _compute_node_features(
    df: pd.DataFrame,
    addresses: List[str],
    from_col: str,
    to_col: str,
    block_col: str,
    value_col: str,
    ema_alpha: float,
) -> Tuple[torch.Tensor, Dict[str, int], pd.Index]:

    # Build a rich node feature matrix with frequency stats and amount stats (if available):
    # - total_out_degree, total_in_degree, total_degree
    # - active_blocks, freq_per_block, mean_counts_per_active_block, std_counts_per_block, ema_counts
    # - total_sent_amount, total_recv_amount, net_amount (zeros if value missing)
    # - recency (last active block normalized in [0,1])
    

    # Returns:
    #   x: [num_nodes, num_features]
    #   addr_to_idx: mapping
    #   blocks_index: sorted unique block numbers index

    
    addr_to_idx = {addr: i for i, addr in enumerate(addresses)}

    # Build long-form for frequency counts per block per address
    freq_long = pd.concat(
        [
            df[[block_col, from_col]].rename(columns={from_col: "address"}),
            df[[block_col, to_col]].rename(columns={to_col: "address"}),
        ]
    )
    freq_long["address"] = freq_long["address"].astype(str)
    freq_long = freq_long[freq_long["address"].isin(addr_to_idx.keys())]

    blocks = np.sort(freq_long[block_col].unique())
    blocks_index = pd.Index(blocks, name=block_col)

    counts = (
        freq_long.groupby([block_col, "address"]).size().unstack(fill_value=0)
    )
    # Align to full blocks and all addresses
    counts = counts.reindex(index=blocks_index, columns=addresses, fill_value=0)

    # Degrees
    out_deg = df.groupby(from_col).size().reindex(addresses).fillna(0.0).to_numpy()
    in_deg = df.groupby(to_col).size().reindex(addresses).fillna(0.0).to_numpy()
    total_deg = out_deg + in_deg

    # Frequency features
    num_blocks = float(len(blocks_index)) if len(blocks_index) > 0 else 1.0
    active_blocks = (counts > 0).sum(axis=0).to_numpy(dtype=float)
    freq_per_block = total_deg / max(num_blocks, 1.0)
    mean_counts_active = np.divide(
        total_deg,
        np.maximum(active_blocks, 1.0),
    )
    std_counts = counts.astype(float).std(axis=0).to_numpy()
    # EMA of counts per address (final value)
    ema_counts = counts.astype(float).ewm(alpha=ema_alpha, adjust=False).mean().iloc[-1].to_numpy()

    # Amount features (if available)
    if value_col in df.columns:
        df[value_col] = df[value_col].astype(float)
        sent_amount = (
            df.groupby(from_col)[value_col].sum().reindex(addresses).fillna(0.0).to_numpy()
        )
        recv_amount = (
            df.groupby(to_col)[value_col].sum().reindex(addresses).fillna(0.0).to_numpy()
        )
        net_amount = sent_amount - recv_amount

        # Per-block amount stats for EMA and moments
        amt_long = pd.concat(
            [
                df[[block_col, from_col, value_col]].rename(columns={from_col: "address"}),
                df[[block_col, to_col, value_col]].rename(columns={to_col: "address"}),
            ],
            ignore_index=True,
        )
        amt_long = amt_long.groupby([block_col, "address"], as_index=False)[value_col].sum()
        amt_pivot = amt_long.pivot_table(
            index=block_col, columns="address", values=value_col, fill_value=0.0
        ).reindex(index=blocks_index, columns=addresses, fill_value=0.0)
        amt_mean = amt_pivot.mean(axis=0).to_numpy()
        amt_std = amt_pivot.std(axis=0).to_numpy()
        amt_ema = amt_pivot.ewm(alpha=ema_alpha, adjust=False).mean().iloc[-1].to_numpy()
    else:
        sent_amount = np.zeros(len(addresses), dtype=float)
        recv_amount = np.zeros(len(addresses), dtype=float)
        net_amount = np.zeros(len(addresses), dtype=float)
        amt_mean = np.zeros(len(addresses), dtype=float)
        amt_std = np.zeros(len(addresses), dtype=float)
        amt_ema = np.zeros(len(addresses), dtype=float)

    # Recency: last active block normalized
    def last_active_norm(series: pd.Series) -> float:
        nz = series.to_numpy().nonzero()[0]
        if nz.size == 0:
            return 0.0
        last_idx = nz[-1]
        return float(last_idx) / max(len(series) - 1, 1)

    recency = counts.apply(last_active_norm, axis=0).to_numpy()

    # Stack features
    feats = np.stack(
        [
            out_deg,
            in_deg,
            total_deg,
            active_blocks,
            freq_per_block,
            mean_counts_active,
            std_counts,
            ema_counts,
            sent_amount,
            recv_amount,
            net_amount,
            amt_mean,
            amt_std,
            amt_ema,
            recency,
        ],
        axis=1,
    )

    # Standardize features (z-score), avoid div by zero
    mu = feats.mean(axis=0, keepdims=True)
    sigma = feats.std(axis=0, keepdims=True)
    sigma[sigma == 0] = 1.0
    feats = (feats - mu) / sigma

    x = torch.tensor(feats, dtype=torch.float)
    return x, addr_to_idx, blocks_index


def build_address_graph(
    input_csv: str,
    out_pt: str,
    top_k_addresses: int = 0,
    directed: bool = False,
    ema_alpha: float = 0.3,
    from_col: str = "from_address",
    to_col: str = "to_address",
    block_col: str = "block_number",
    value_col: str = "value",
) -> str:
    """
    Build a PyG Data graph where nodes are addresses and edges aggregate
    transactions between addresses. Node features capture frequency and
    amount statistics. If the input CSV lacks a value column, amount
    features default to zero.

    Returns the output .pt path.
    """
    df = pd.read_csv(input_csv)
    if not {block_col, from_col, to_col}.issubset(df.columns):
        raise ValueError(
            f"Input CSV must contain columns: {block_col}, {from_col}, {to_col}"
        )

    # Select addresses
    addresses = _select_top_addresses(df, top_k_addresses, from_col, to_col)
    if len(addresses) == 0:
        raise ValueError("No addresses found to construct graph.")

    # Node features
    x, addr_to_idx, blocks_index = _compute_node_features(
        df, addresses, from_col, to_col, block_col, value_col, ema_alpha
    )

    # Edges
    edge_index, edge_weight = _build_edge_index_and_weight(
        df, addr_to_idx, from_col, to_col, value_col, directed
    )

    data = Data(x=x, edge_index=edge_index, edge_weight=edge_weight)
    # Keep useful metadata
    data.addresses = addresses  # type: ignore[attr-defined]
    data.block_index = blocks_index.to_list()  # type: ignore[attr-defined]
    data.directed = directed  # type: ignore[attr-defined]

    os.makedirs(os.path.dirname(out_pt), exist_ok=True)
    torch.save(data, out_pt)
    return out_pt


def main() -> None:
    parser = argparse.ArgumentParser(description="Build address graph PyG dataset from CSV")
    parser.add_argument("--input_csv", required=True, help="Path to transactions CSV")
    parser.add_argument(
        "--out_pt",
        default=os.path.join(os.path.dirname(__file__), "processed", "address_graph.pt"),
        help="Output .pt path",
    )
    parser.add_argument("--top_k", type=int, default=0, help="Keep top-K active addresses (0=all)")
    parser.add_argument("--directed", action="store_true", help="Keep graph directed (default undirected)")
    parser.add_argument("--ema_alpha", type=float, default=0.3, help="EMA alpha for per-block stats")
    args = parser.parse_args()

    out_path = args.out_pt
    if not os.path.isabs(out_path):
        out_path = os.path.abspath(out_path)

    built = build_address_graph(
        input_csv=args.input_csv,
        out_pt=out_path,
        top_k_addresses=args.top_k,
        directed=bool(args.directed),
        ema_alpha=float(args.ema_alpha),
    )
    print(f"Saved graph: {built}")


if __name__ == "__main__":
    main()


