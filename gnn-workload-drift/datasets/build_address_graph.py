import argparse
import os
from typing import Dict, List, Tuple

import numpy as np
import pandas as pd
import torch
from torch_geometric.data import Data
from torch_geometric.utils import to_undirected

# Raw BlockTransaction exports (e.g. datasets/transactions_first10000.csv) use
# blockNumber/from/to; map these aliases onto the standard schema when the
# standard columns are absent.
COLUMN_ALIASES = {
    "block_number": ("blockNumber", "block", "block_num"),
    "from_address": ("from", "sender"),
    "to_address": ("to", "receiver"),
    "value": ("amount",),
}


def normalize_transaction_columns(
    df: pd.DataFrame,
    from_col: str = "from_address",
    to_col: str = "to_address",
    block_col: str = "block_number",
    value_col: str = "value",
) -> pd.DataFrame:
    """
    Rename known raw column aliases (blockNumber/from/to of a raw
    BlockTransaction export) to the configured column names, drop rows
    without a from/to address (contract creations) and coerce the value
    column to numeric.
    """
    targets = {
        "from_address": from_col,
        "to_address": to_col,
        "block_number": block_col,
        "value": value_col,
    }
    rename = {}
    for std, aliases in COLUMN_ALIASES.items():
        target = targets[std]
        if target in df.columns:
            continue
        for cand in (std,) + aliases:
            if cand in df.columns:
                rename[cand] = target
                break
    if rename:
        df = df.rename(columns=rename)
    addr_cols = [c for c in (from_col, to_col) if c in df.columns]
    if addr_cols:
        df = df.dropna(subset=addr_cols)
    if value_col in df.columns:
        df[value_col] = pd.to_numeric(df[value_col], errors="coerce").fillna(0.0)
    return df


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
) -> Tuple[torch.Tensor, torch.Tensor, torch.Tensor]:
    """
    Aggregate multiple transactions between the same pair as a single edge
    with weight equal to the sum of values (or counts if value_col missing).
    Also returns edge_count = number of transactions per pair, used to
    compute the cross-shard transaction ratio of an allocation.
    """
    # Filter to nodes we keep
    sub = df[df[from_col].isin(addr_to_idx.keys()) & df[to_col].isin(addr_to_idx.keys())]
    if value_col in sub.columns:
        sub = sub[[from_col, to_col, value_col]].copy()
        sub[value_col] = sub[value_col].astype(float)
        agg = (
            sub.groupby([from_col, to_col], as_index=False)[value_col]
            .agg(weight="sum", count="size")
        )
    else:
        agg = (
            sub.groupby([from_col, to_col], as_index=False)
            .size()
            .rename(columns={"size": "weight"})
        )
        agg["count"] = agg["weight"]

    # Map to indices
    agg["u"] = agg[from_col].map(addr_to_idx)
    agg["v"] = agg[to_col].map(addr_to_idx)

    u = torch.tensor(agg["u"].to_numpy(), dtype=torch.long)
    v = torch.tensor(agg["v"].to_numpy(), dtype=torch.long)
    w = torch.tensor(agg["weight"].to_numpy(), dtype=torch.float)
    c = torch.tensor(agg["count"].to_numpy(), dtype=torch.float)

    edge_index = torch.stack([u, v], dim=0)
    edge_weight = w

    if not directed:
        edge_attr = torch.stack([edge_weight, c], dim=1)
        edge_index, edge_attr = to_undirected(edge_index, edge_attr=edge_attr, reduce="sum")
        edge_weight, c = edge_attr[:, 0].contiguous(), edge_attr[:, 1].contiguous()

    return edge_index, edge_weight, c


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
    num_nodes = len(addresses)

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
    num_blocks = float(len(blocks_index)) if len(blocks_index) > 0 else 1.0

    # Sparse per-(block, address) counts; all block-level statistics below are
    # computed from this long table (a dense blocks x addresses pivot would
    # need quadratic memory).
    cb = freq_long.groupby([block_col, "address"]).size().rename("cnt").reset_index()
    block_pos = pd.Series(np.arange(len(blocks_index)), index=blocks_index)
    cb["pos"] = cb[block_col].map(block_pos).to_numpy()
    aidx = cb["address"].map(addr_to_idx).to_numpy()
    cnt = cb["cnt"].to_numpy(dtype=float)

    # Degrees
    out_deg = df.groupby(from_col).size().reindex(addresses).fillna(0.0).to_numpy()
    in_deg = df.groupby(to_col).size().reindex(addresses).fillna(0.0).to_numpy()
    total_deg = out_deg + in_deg

    # Partner diversity (multi-participation): per-account number of distinct
    # counterparties (the other endpoint of each tx the account participates in)
    # normalized by total transactions it participates in. Distinguishes "100 txs
    # to one address" (≈0.01) from "100 txs to 100 addresses" (≈1.0), a signal not
    # captured by degree stats alone.
    _from = df[from_col].astype(str)
    _to = df[to_col].astype(str)
    partner_pairs = pd.concat(
        [
            pd.DataFrame({"addr": _from, "partner": _to}),
            pd.DataFrame({"addr": _to, "partner": _from}),
        ],
        ignore_index=True,
    )
    partner_pairs = partner_pairs[partner_pairs["addr"].isin(addr_to_idx.keys())]
    distinct_partners = (
        partner_pairs.groupby("addr")["partner"].nunique().reindex(addresses).fillna(0.0).to_numpy()
    )
    partner_diversity = distinct_partners / np.maximum(total_deg, 1.0)

    # Frequency features
    active_blocks = np.bincount(aidx, minlength=num_nodes).astype(float)
    freq_per_block = total_deg / max(num_blocks, 1.0)
    mean_counts_active = np.divide(
        total_deg,
        np.maximum(active_blocks, 1.0),
    )
    # Population std of per-block counts over all blocks (inactive blocks = 0)
    sum_sq = np.bincount(aidx, weights=cnt * cnt, minlength=num_nodes)
    mean_all = total_deg / max(num_blocks, 1.0)
    var_all = np.clip(sum_sq / max(num_blocks, 1.0) - mean_all**2, 0.0, None)
    std_counts = np.sqrt(var_all)
    # EMA (adjust=False) of per-block counts, final value. Inactive blocks
    # contribute nothing, so only active blocks need the decay factor.
    log_decay = np.log(max(1.0 - ema_alpha, 1e-12))
    ema_w = ema_alpha * np.exp((len(blocks_index) - 1 - cb["pos"].to_numpy()) * log_decay) * cnt
    ema_counts = np.bincount(aidx, weights=ema_w, minlength=num_nodes)

    # Amount features (if available)
    if value_col in df.columns:
        df = df.copy()
        df[value_col] = df[value_col].astype(float)
        sent_amount = (
            df.groupby(from_col)[value_col].sum().reindex(addresses).fillna(0.0).to_numpy()
        )
        recv_amount = (
            df.groupby(to_col)[value_col].sum().reindex(addresses).fillna(0.0).to_numpy()
        )
        net_amount = sent_amount - recv_amount

        # Per-block amount stats for EMA and moments (sparse, same as counts)
        amt_long = pd.concat(
            [
                df[[block_col, from_col, value_col]].rename(columns={from_col: "address"}),
                df[[block_col, to_col, value_col]].rename(columns={to_col: "address"}),
            ],
            ignore_index=True,
        )
        amt_long = amt_long.groupby([block_col, "address"], as_index=False)[value_col].sum()
        amt_long = amt_long[amt_long["address"].isin(addr_to_idx.keys())]
        amt_aidx = amt_long["address"].map(addr_to_idx).to_numpy()
        amt_val = amt_long[value_col].to_numpy(dtype=float)
        total_amt = sent_amount + recv_amount
        amt_mean = total_amt / max(num_blocks, 1.0)
        amt_sum_sq = np.bincount(amt_aidx, weights=amt_val * amt_val, minlength=num_nodes)
        amt_var = np.clip(amt_sum_sq / max(num_blocks, 1.0) - amt_mean**2, 0.0, None)
        amt_std = np.sqrt(amt_var)
        amt_pos = amt_long[block_col].map(block_pos).to_numpy()
        amt_ema_w = ema_alpha * np.exp((len(blocks_index) - 1 - amt_pos) * log_decay) * amt_val
        amt_ema = np.bincount(amt_aidx, weights=amt_ema_w, minlength=num_nodes)
    else:
        sent_amount = np.zeros(num_nodes, dtype=float)
        recv_amount = np.zeros(num_nodes, dtype=float)
        net_amount = np.zeros(num_nodes, dtype=float)
        amt_mean = np.zeros(num_nodes, dtype=float)
        amt_std = np.zeros(num_nodes, dtype=float)
        amt_ema = np.zeros(num_nodes, dtype=float)

    # Recency: position of last active block, normalized in [0,1]
    last_pos = np.full(num_nodes, -1.0)
    np.maximum.at(last_pos, aidx, cb["pos"].to_numpy())
    recency = np.clip(last_pos, 0.0, None) / max(len(blocks_index) - 1, 1)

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
            partner_diversity,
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


def build_address_graph_data(
    df: pd.DataFrame,
    top_k_addresses: int = 0,
    directed: bool = False,
    ema_alpha: float = 0.3,
    from_col: str = "from_address",
    to_col: str = "to_address",
    block_col: str = "block_number",
    value_col: str = "value",
) -> Data:
    """
    Build a PyG Data graph from a transactions dataframe. Nodes are
    addresses and edges aggregate transactions between addresses. Node
    features capture frequency and amount statistics. If the input lacks
    a value column, amount features default to zero.

    Extra attributes used by the sharding allocation pipeline:
      - workload:  per-node transaction count b_i (as sender or receiver),
                   the workload weights of the paper's balance loss.
      - edge_count: transactions aggregated into each edge, used for the
                   cross-shard transaction ratio.
    """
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
    edge_index, edge_weight, edge_count = _build_edge_index_and_weight(
        df, addr_to_idx, from_col, to_col, value_col, directed
    )

    # Workload b_i: total number of transactions the account participates in
    out_deg = df.groupby(from_col).size().reindex(addresses).fillna(0.0)
    in_deg = df.groupby(to_col).size().reindex(addresses).fillna(0.0)
    workload = torch.tensor((out_deg + in_deg).to_numpy(), dtype=torch.float)

    data = Data(x=x, edge_index=edge_index, edge_weight=edge_weight)
    data.edge_count = edge_count  # type: ignore[attr-defined]
    data.workload = workload  # type: ignore[attr-defined]
    # Keep useful metadata
    data.addresses = addresses  # type: ignore[attr-defined]
    data.block_index = blocks_index.to_list()  # type: ignore[attr-defined]
    data.directed = directed  # type: ignore[attr-defined]
    return data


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
    Build the address graph from a CSV file and save it as a .pt file.
    Returns the output .pt path.
    """
    df = pd.read_csv(input_csv)
    df = normalize_transaction_columns(df, from_col, to_col, block_col, value_col)
    data = build_address_graph_data(
        df,
        top_k_addresses=top_k_addresses,
        directed=directed,
        ema_alpha=ema_alpha,
        from_col=from_col,
        to_col=to_col,
        block_col=block_col,
        value_col=value_col,
    )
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


