"""
GNN-based account allocation (Symphony, Section IV-D).

Two-stage architecture: a multi-layer GCNConv encoder directly outputs
Z ∈ R^{N×K}, and S = Softmax(Z) is the soft account-to-shard allocation
matrix. The network is trained unsupervised with

    L = L_rec + α·L_bal + β·L_ent + γ·L_smo + ω·L_mig

- L_rec: graph reconstruction loss, Â_ij = sigmoid(Z_iᵀZ_j) (Eq. 3)
- L_bal: workload-weighted balance loss; b_i is the number of
         transactions of account i (Eq. 4)
- L_ent: entropy of S, encourages crisp assignments (Eq. 5)
- L_smo: smoothness of S over adjacent nodes (Eq. 6)
- L_mig: migration penalty against the previous epoch allocation (Eq. 7)

Paper hyper-parameters (Table I): lr=3e-4, L=2 GCNConv layers, 64 hidden
neurons, α=0.5, β=0.2, γ=0.1, ω=0.1.

A "baseline" mode (reconstruction-only embedding + KMeans) is kept for
comparison.
"""

import argparse
import json
import math
from pathlib import Path
from typing import Dict, Optional, Tuple

import numpy as np
import torch
import torch.nn as nn
import torch.nn.functional as F
from sklearn.cluster import KMeans
from torch_geometric.data import Data
from torch_geometric.nn import GCNConv
from torch_geometric.utils import negative_sampling


class GCNEncoder(nn.Module):
    """L-layer GCNConv encoder (Eq. 1). The last layer outputs out_channels
    dimensions; for allocation, out_channels = K so that Z ∈ R^{N×K}."""

    def __init__(self, in_channels: int, hidden_channels: int, out_channels: int, dropout: float = 0.1):
        super().__init__()
        self.conv1 = GCNConv(in_channels, hidden_channels)
        self.conv2 = GCNConv(hidden_channels, out_channels)
        self.dropout = dropout

    def forward(
        self,
        x: torch.Tensor,
        edge_index: torch.Tensor,
        edge_weight: Optional[torch.Tensor] = None,
    ) -> torch.Tensor:
        x = self.conv1(x, edge_index, edge_weight)
        x = F.relu(x)
        x = F.dropout(x, p=self.dropout, training=self.training)
        x = self.conv2(x, edge_index, edge_weight)
        return x


def get_conv_weights(data: Data) -> Optional[torch.Tensor]:
    """Edge weights for GCN propagation: interaction frequency (edge_count)
    is what the paper's adjacency encodes; fall back to edge_weight."""
    if getattr(data, "edge_count", None) is not None:
        return data.edge_count
    return getattr(data, "edge_weight", None)


# ---------------------------------------------------------------------------
# Losses
# ---------------------------------------------------------------------------

def dot_decoder_scores(z: torch.Tensor, edge_index: torch.Tensor) -> torch.Tensor:
    src, dst = edge_index
    return (z[src] * z[dst]).sum(dim=-1)


def reconstruction_loss(z: torch.Tensor, edge_index: torch.Tensor, num_nodes: int, neg_ratio: float = 1.0) -> torch.Tensor:
    """Graph reconstruction loss (Eq. 3): Â_ij = sigmoid(Z_iᵀZ_j), with
    negative sampling standing in for the (i,j)∉E sum."""
    pos_scores = dot_decoder_scores(z, edge_index)
    pos_loss = F.binary_cross_entropy_with_logits(pos_scores, torch.ones_like(pos_scores))

    num_pos = edge_index.size(1)
    num_neg = max(int(num_pos * neg_ratio), 1)
    neg_edge_index = negative_sampling(edge_index=edge_index, num_nodes=num_nodes, num_neg_samples=num_neg, method="sparse")
    neg_scores = dot_decoder_scores(z, neg_edge_index)
    neg_loss = F.binary_cross_entropy_with_logits(neg_scores, torch.zeros_like(neg_scores))
    return pos_loss + neg_loss


def balance_loss(assign: torch.Tensor, workload: Optional[torch.Tensor] = None) -> torch.Tensor:
    """Workload-weighted load balancing loss (Eq. 4). b_i is the number of
    transactions of account i; the target is an equal 1/K share of the
    total workload per shard. Without a workload vector it degrades to
    balancing account counts."""
    k = assign.size(1)
    if workload is None:
        cluster_mass = assign.mean(dim=0)
    else:
        cluster_mass = (assign * workload.unsqueeze(1)).sum(dim=0) / workload.sum().clamp(min=1.0)
    target = torch.full_like(cluster_mass, 1.0 / float(k))
    return ((cluster_mass - target) ** 2).mean()


def entropy_loss(assign: torch.Tensor) -> torch.Tensor:
    """Entropy loss (Eq. 5): avoid fuzzy allocations."""
    eps = 1e-8
    ent = -(assign * (assign + eps).log()).sum(dim=1).mean()
    return ent


def smoothness_loss(assign: torch.Tensor, edge_index: torch.Tensor) -> torch.Tensor:
    """Smoothness loss (Eq. 6): adjacent nodes get similar allocations."""
    src, dst = edge_index
    diffs = assign[src] - assign[dst]
    sq = (diffs * diffs).sum(dim=1)
    return sq.mean()


def migration_loss(assign: torch.Tensor, prev_assign: torch.Tensor, prev_mask: Optional[torch.Tensor] = None) -> torch.Tensor:
    """Migration penalty (Eq. 7): (1/N)·Σ_i ||S_i − S_i^prev||². Nodes
    without a previous allocation (new accounts) are masked out."""
    diff_sq = ((assign - prev_assign) ** 2).sum(dim=1)
    if prev_mask is not None:
        denom = prev_mask.sum().clamp(min=1.0)
        return (diff_sq * prev_mask).sum() / denom
    return diff_sq.mean()


# ---------------------------------------------------------------------------
# Training
# ---------------------------------------------------------------------------

def train_allocation_model(
    data: Data,
    k: int,
    hidden: int = 64,
    lr: float = 3e-4,
    epochs: int = 300,
    patience: int = 20,
    dropout: float = 0.1,
    neg_ratio: float = 1.0,
    lambda_balance: float = 0.5,
    lambda_entropy: float = 0.2,
    lambda_smooth: float = 0.1,
    lambda_mig: float = 0.1,
    prev_assign: Optional[torch.Tensor] = None,
    prev_mask: Optional[torch.Tensor] = None,
    device: Optional[torch.device] = None,
    seed: int = 42,
    log_prefix: str = "[Alloc]",
) -> Tuple[GCNEncoder, torch.Tensor, torch.Tensor]:
    """Train the paper's allocation network on `data`. Returns
    (encoder, Z, S) with Z ∈ R^{N×K} and S = softmax(Z) on CPU."""
    if device is None:
        device = torch.device("cuda" if torch.cuda.is_available() else "cpu")
    torch.manual_seed(seed)
    np.random.seed(seed)

    encoder = GCNEncoder(data.num_features, hidden, k, dropout).to(device)
    opt = torch.optim.Adam(encoder.parameters(), lr=lr)
    x = data.x.to(device)
    edge_index = data.edge_index.to(device)
    conv_w = get_conv_weights(data)
    conv_w = conv_w.to(device) if conv_w is not None else None
    workload = getattr(data, "workload", None)
    workload = workload.to(device) if workload is not None else None
    if prev_assign is not None:
        prev_assign = prev_assign.to(device)
    if prev_mask is not None:
        prev_mask = prev_mask.to(device)

    best_loss = float("inf")
    patience_counter = 0

    for ep in range(epochs):
        encoder.train()
        opt.zero_grad()
        z = encoder(x, edge_index, conv_w)
        assign = F.softmax(z, dim=-1)

        loss_rec = reconstruction_loss(z, edge_index, num_nodes=data.num_nodes, neg_ratio=neg_ratio)
        loss_bal = balance_loss(assign, workload)
        loss_ent = entropy_loss(assign)
        loss_smo = smoothness_loss(assign, edge_index)
        loss = loss_rec + lambda_balance * loss_bal + lambda_entropy * loss_ent + lambda_smooth * loss_smo
        loss_mig = torch.zeros((), device=device)
        if prev_assign is not None and lambda_mig > 0:
            loss_mig = migration_loss(assign, prev_assign, prev_mask)
            loss = loss + lambda_mig * loss_mig
        loss.backward()
        opt.step()

        # Early stopping: stop if total loss does not decrease for `patience` epochs
        if patience > 0:
            loss_val = loss.item()
            if loss_val < best_loss:
                best_loss = loss_val
                patience_counter = 0
            else:
                patience_counter += 1
                if patience_counter >= patience:
                    print(f"{log_prefix} early stopping at epoch {ep+1}/{epochs} (best loss {best_loss:.4f})")
                    break

        if (ep + 1) % max(1, epochs // 5) == 0:
            print(
                f"{log_prefix} epoch {ep+1}/{epochs} rec={loss_rec.item():.4f} bal={loss_bal.item():.4f} "
                f"ent={loss_ent.item():.4f} smo={loss_smo.item():.4f} mig={loss_mig.item():.4f} total={loss.item():.4f}"
            )

    encoder.eval()
    with torch.no_grad():
        z = encoder(x, edge_index, conv_w)
        assign = F.softmax(z, dim=-1)
    return encoder, z.detach().cpu(), assign.detach().cpu()


def run_baseline(data: Data, hidden: int, emb_dim: int, lr: float, epochs: int, neg_ratio: float, device: torch.device, seed: int = 42) -> Tuple[torch.Tensor, Dict[str, float]]:
    """Reconstruction-only embedding + KMeans, kept as a comparison point."""
    torch.manual_seed(seed)
    np.random.seed(seed)
    model = GCNEncoder(data.num_features, hidden, emb_dim).to(device)
    opt = torch.optim.Adam(model.parameters(), lr=lr)
    x = data.x.to(device)
    edge_index = data.edge_index.to(device)
    conv_w = get_conv_weights(data)
    conv_w = conv_w.to(device) if conv_w is not None else None
    for ep in range(epochs):
        model.train()
        opt.zero_grad()
        z = model(x, edge_index, conv_w)
        loss = reconstruction_loss(z, edge_index, num_nodes=data.num_nodes, neg_ratio=neg_ratio)
        loss.backward()
        opt.step()
        if (ep + 1) % max(1, epochs // 5) == 0:
            print(f"[Baseline] epoch {ep+1}/{epochs} loss={loss.item():.4f}")
    model.eval()
    with torch.no_grad():
        z = model(x, edge_index, conv_w)
    metrics = cluster_and_report(z, k=max(2, int(math.sqrt(data.num_nodes))))
    return z.detach().cpu(), metrics


# ---------------------------------------------------------------------------
# Evaluation
# ---------------------------------------------------------------------------

@torch.no_grad()
def cluster_and_report(z: torch.Tensor, k: int) -> Dict[str, float]:
    z_np = z.detach().cpu().numpy()
    km = KMeans(n_clusters=k, n_init=10, random_state=int(torch.initial_seed()) & 0x7FFFFFFF)
    labels = km.fit_predict(z_np)
    counts = np.bincount(labels, minlength=k)
    probs = counts / counts.sum() if counts.sum() > 0 else np.ones(k) / k
    entropy = -np.sum(probs * np.log(probs + 1e-12)) / (np.log(k) + 1e-12)
    gini = 1 - (np.sum((counts / counts.sum()) ** 2))
    max_min_ratio = (counts.max() + 1e-9) / (counts.min() + 1e-9) if counts.min() > 0 else float("inf")
    return {
        "k": float(k),
        "num_nodes": float(z_np.shape[0]),
        "balance_entropy": float(entropy),
        "balance_gini": float(gini),
        "size_max_min": float(max_min_ratio),
        "counts_min": float(counts.min() if counts.size else 0),
        "counts_max": float(counts.max() if counts.size else 0),
    }


def cross_shard_ratio_from_graph(labels: np.ndarray, edge_index: torch.Tensor, edge_count: Optional[torch.Tensor] = None) -> float:
    """Fraction of transactions whose two endpoint accounts sit in
    different shards, using the aggregated per-edge transaction counts."""
    src, dst = edge_index[0].numpy(), edge_index[1].numpy()
    cross = labels[src] != labels[dst]
    if edge_count is not None:
        w = edge_count.numpy()
    else:
        w = np.ones(edge_index.size(1), dtype=float)
    total = w.sum()
    return float(w[cross].sum() / total) if total > 0 else 0.0


def allocation_report(labels: np.ndarray, data: Data, k: int) -> Dict[str, float]:
    """Metrics of a learned allocation: shard sizes, workload balance
    (paper Fig. 6a uses the variance of shard workloads) and the
    cross-shard transaction ratio."""
    labels = np.asarray(labels)
    counts = np.bincount(labels, minlength=k).astype(float)
    probs = counts / counts.sum() if counts.sum() > 0 else np.ones(k) / k
    entropy = -np.sum(probs * np.log(probs + 1e-12)) / (np.log(k) + 1e-12)
    report: Dict[str, float] = {
        "k": float(k),
        "num_nodes": float(labels.shape[0]),
        "balance_entropy": float(entropy),
        "counts_min": float(counts.min()),
        "counts_max": float(counts.max()),
        "size_max_min": float((counts.max() + 1e-9) / (counts.min() + 1e-9)) if counts.min() > 0 else float("inf"),
    }
    workload = getattr(data, "workload", None)
    if workload is not None:
        w = workload.numpy()
        shard_loads = np.zeros(k, dtype=float)
        np.add.at(shard_loads, labels, w)
        report["shard_workloads"] = [float(v) for v in shard_loads]
        report["workload_variance"] = float(shard_loads.var())
        report["workload_max_min_ratio"] = float(shard_loads.max() / shard_loads.min()) if shard_loads.min() > 0 else float("inf")
    report["cross_shard_ratio"] = cross_shard_ratio_from_graph(
        labels, data.edge_index, getattr(data, "edge_count", None)
    )
    return report


# ---------------------------------------------------------------------------
# I/O
# ---------------------------------------------------------------------------

def save_outputs(out_dir: Path, mode: str, z: torch.Tensor, metrics: Dict[str, float], labels: np.ndarray, addresses: list | None, assign: Optional[torch.Tensor] = None) -> None:
    out_dir.mkdir(parents=True, exist_ok=True)
    np.save(out_dir / f"{mode}_embeddings.npy", z.detach().cpu().numpy())
    with open(out_dir / f"{mode}_metrics.json", "w") as f:
        json.dump(metrics, f, indent=2)
    if assign is not None:
        np.save(out_dir / f"{mode}_assign.npy", assign.detach().cpu().numpy())
    if labels is not None and labels.size > 0:
        np.save(out_dir / f"{mode}_labels.npy", labels)
        if addresses is not None and len(addresses) == labels.shape[0]:
            with open(out_dir / f"{mode}_labels.csv", "w") as f:
                f.write("address,label\n")
                for addr, lab in zip(addresses, labels.tolist()):
                    f.write(f"{addr},{lab}\n")


def main():
    parser = argparse.ArgumentParser(description="GNN-based account allocation (Symphony IV-D)")
    parser.add_argument("--graph_pt", required=True, help="Path to .pt saved PyG Data")
    parser.add_argument("--mode", choices=["baseline", "balanced"], default="balanced")
    parser.add_argument("--epochs", type=int, default=300)
    parser.add_argument("--patience", type=int, default=20,
                        help="Early stopping patience: stop if loss does not decrease for this many epochs (0=disabled)")
    parser.add_argument("--hidden", type=int, default=64)
    parser.add_argument("--emb_dim", type=int, default=32, help="Baseline mode embedding size")
    parser.add_argument("--k", type=int, default=10, help="Number of shards")
    parser.add_argument("--lr", type=float, default=3e-4)
    parser.add_argument("--dropout", type=float, default=0.1)
    parser.add_argument("--neg_ratio", type=float, default=1.0)
    parser.add_argument("--lambda_balance", type=float, default=0.5, help="α in the paper")
    parser.add_argument("--lambda_entropy", type=float, default=0.2, help="β in the paper")
    parser.add_argument("--lambda_smooth", type=float, default=0.1, help="γ in the paper")
    parser.add_argument("--lambda_mig", type=float, default=0.1, help="ω in the paper")
    parser.add_argument("--prev_assign", type=str, default=None, help=".npy with the previous epoch allocation S_prev [N,K]")
    parser.add_argument("--prev_mask", type=str, default=None, help=".npy mask [N]: 1 for accounts covered by S_prev")
    parser.add_argument("--seed", type=int, default=42)
    parser.add_argument("--out_dir", type=str, default=str(Path(__file__).resolve().parent.parent / "outputs"), help="Directory to save outputs")
    args = parser.parse_args()

    device = torch.device("cuda" if torch.cuda.is_available() else "cpu")
    data: Data = torch.load(args.graph_pt, weights_only=False)
    print(f"Loaded graph: N={data.num_nodes} E={data.num_edges} F={data.num_features}")

    addresses = list(data.addresses) if hasattr(data, "addresses") else None
    out_dir = Path(args.out_dir)

    if args.mode == "baseline":
        z, metrics = run_baseline(data, args.hidden, args.emb_dim, args.lr, args.epochs, args.neg_ratio, device, args.seed)
        print("Baseline metrics:", metrics)
        save_outputs(out_dir, "baseline", z, metrics, np.array([]), addresses)
    else:
        prev_assign = torch.tensor(np.load(args.prev_assign), dtype=torch.float) if args.prev_assign else None
        prev_mask = torch.tensor(np.load(args.prev_mask), dtype=torch.float) if args.prev_mask else None
        _, z, assign = train_allocation_model(
            data,
            k=args.k,
            hidden=args.hidden,
            lr=args.lr,
            epochs=args.epochs,
            patience=args.patience,
            dropout=args.dropout,
            neg_ratio=args.neg_ratio,
            lambda_balance=args.lambda_balance,
            lambda_entropy=args.lambda_entropy,
            lambda_smooth=args.lambda_smooth,
            lambda_mig=args.lambda_mig,
            prev_assign=prev_assign,
            prev_mask=prev_mask,
            device=device,
            seed=args.seed,
        )
        labels = assign.argmax(dim=-1).numpy()
        metrics = allocation_report(labels, data, k=args.k)
        print("Balanced metrics:", metrics)
        save_outputs(out_dir, "balanced", z, metrics, labels, addresses, assign=assign)


if __name__ == "__main__":
    main()
