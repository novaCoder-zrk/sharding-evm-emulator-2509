import argparse
import math
import os
import json
from pathlib import Path
from typing import Dict, Tuple

import numpy as np
import torch
import torch.nn as nn
import torch.nn.functional as F
from sklearn.cluster import KMeans
from torch_geometric.data import Data
from torch_geometric.nn import GCNConv
from torch_geometric.utils import negative_sampling


class Encoder(nn.Module):
    def __init__(self, in_channels: int, hidden_channels: int, out_channels: int, dropout: float = 0.1):
        super().__init__()
        self.conv1 = GCNConv(in_channels, hidden_channels)
        self.conv2 = GCNConv(hidden_channels, out_channels)
        self.dropout = dropout

    def forward(self, x: torch.Tensor, edge_index: torch.Tensor) -> torch.Tensor:
        x = self.conv1(x, edge_index)
        x = F.relu(x)
        x = F.dropout(x, p=self.dropout, training=self.training)
        x = self.conv2(x, edge_index)
        return x


class ClusterHead(nn.Module):
    def __init__(self, in_channels: int, num_clusters: int):
        super().__init__()
        self.lin1 = nn.Linear(in_channels, in_channels)
        self.lin2 = nn.Linear(in_channels, num_clusters)

    def forward(self, z: torch.Tensor) -> torch.Tensor:
        h = F.relu(self.lin1(z))
        logits = self.lin2(h)
        return logits


def dot_decoder_scores(z: torch.Tensor, edge_index: torch.Tensor) -> torch.Tensor:
    src, dst = edge_index
    return (z[src] * z[dst]).sum(dim=-1)


def reconstruction_loss(z: torch.Tensor, edge_index: torch.Tensor, num_nodes: int, neg_ratio: float = 1.0) -> torch.Tensor:
    pos_scores = dot_decoder_scores(z, edge_index)
    pos_loss = F.binary_cross_entropy_with_logits(pos_scores, torch.ones_like(pos_scores))

    num_pos = edge_index.size(1)
    num_neg = max(int(num_pos * neg_ratio), 1)
    neg_edge_index = negative_sampling(edge_index=edge_index, num_nodes=num_nodes, num_neg_samples=num_neg, method="sparse")
    neg_scores = dot_decoder_scores(z, neg_edge_index)
    neg_loss = F.binary_cross_entropy_with_logits(neg_scores, torch.zeros_like(neg_scores))
    return pos_loss + neg_loss


def balance_loss(assign: torch.Tensor) -> torch.Tensor:
    # assign: [N, K], rows sum to 1 (softmax)
    cluster_mass = assign.mean(dim=0)  # average probability per cluster
    k = assign.size(1)
    target = torch.full_like(cluster_mass, 1.0 / float(k))
    return F.mse_loss(cluster_mass, target)


def entropy_loss(assign: torch.Tensor) -> torch.Tensor:
    eps = 1e-8
    ent = -(assign * (assign + eps).log()).sum(dim=1).mean()
    return ent


def smoothness_loss(assign: torch.Tensor, edge_index: torch.Tensor) -> torch.Tensor:
    # Encourage neighboring nodes to have similar assignments
    src, dst = edge_index
    diffs = assign[src] - assign[dst]
    sq = (diffs * diffs).sum(dim=1)
    return sq.mean()


@torch.no_grad()
def cluster_and_report(z: torch.Tensor, k: int) -> Dict[str, float]:
    z_np = z.detach().cpu().numpy()
    km = KMeans(n_clusters=k, n_init=10, random_state=42)
    labels = km.fit_predict(z_np)
    # Metrics
    counts = np.bincount(labels, minlength=k)
    probs = counts / counts.sum() if counts.sum() > 0 else np.ones(k) / k
    # Entropy of cluster sizes (higher is more balanced), normalized by log(k)
    entropy = -np.sum(probs * np.log(probs + 1e-12)) / (np.log(k) + 1e-12)
    gini = 1 - (np.sum((counts / counts.sum()) ** 2))  # 1 - Simpson index
    max_min_ratio = (counts.max() + 1e-9) / (counts.min() + 1e-9) if counts.min() > 0 else float('inf')
    return {
        "k": float(k),
        "num_nodes": float(z_np.shape[0]),
        "balance_entropy": float(entropy),
        "balance_gini": float(gini),
        "size_max_min": float(max_min_ratio),
        "counts_min": float(counts.min() if counts.size else 0),
        "counts_max": float(counts.max() if counts.size else 0),
    }


def run_baseline(data: Data, hidden: int, emb_dim: int, lr: float, epochs: int, neg_ratio: float, device: torch.device) -> Tuple[torch.Tensor, Dict[str, float]]:
    model = Encoder(data.num_features, hidden, emb_dim).to(device)
    opt = torch.optim.Adam(model.parameters(), lr=lr)
    x = data.x.to(device)
    edge_index = data.edge_index.to(device)
    for ep in range(epochs):
        model.train()
        opt.zero_grad()
        z = model(x, edge_index)
        loss = reconstruction_loss(z, edge_index, num_nodes=data.num_nodes, neg_ratio=neg_ratio)
        loss.backward()
        opt.step()
        if (ep + 1) % max(1, epochs // 5) == 0:
            print(f"[Baseline] epoch {ep+1}/{epochs} loss={loss.item():.4f}")
    model.eval()
    with torch.no_grad():
        z = model(x, edge_index)
    metrics = cluster_and_report(z, k=max(2, int(math.sqrt(data.num_nodes))))
    return z, metrics


def run_balanced(data: Data, hidden: int, emb_dim: int, k: int, lr: float, epochs: int, neg_ratio: float, lambda_balance: float, lambda_entropy: float, lambda_smooth: float, device: torch.device) -> Tuple[torch.Tensor, torch.Tensor, torch.Tensor, Dict[str, float]]:
    encoder = Encoder(data.num_features, hidden, emb_dim).to(device)
    head = ClusterHead(emb_dim, k).to(device)
    params = list(encoder.parameters()) + list(head.parameters())
    opt = torch.optim.Adam(params, lr=lr)
    x = data.x.to(device)
    edge_index = data.edge_index.to(device)

    for ep in range(epochs):
        encoder.train(); head.train()
        opt.zero_grad()
        z = encoder(x, edge_index)
        logits = head(z)
        assign = F.softmax(logits, dim=-1)

        loss_rec = reconstruction_loss(z, edge_index, num_nodes=data.num_nodes, neg_ratio=neg_ratio)
        loss_bal = balance_loss(assign)
        loss_ent = entropy_loss(assign)
        loss_smo = smoothness_loss(assign, edge_index)
        loss = loss_rec + lambda_balance * loss_bal + lambda_entropy * loss_ent + lambda_smooth * loss_smo
        loss.backward()
        opt.step()
        if (ep + 1) % max(1, epochs // 5) == 0:
            print(
                f"[Balanced] epoch {ep+1}/{epochs} rec={loss_rec.item():.4f} bal={loss_bal.item():.4f} ent={loss_ent.item():.4f} smo={loss_smo.item():.4f} total={loss.item():.4f}"
            )

    encoder.eval(); head.eval()
    with torch.no_grad():
        z = encoder(x, edge_index)
        logits = head(z)
        assign = F.softmax(logits, dim=-1)
        labels = assign.argmax(dim=-1)
    metrics = cluster_and_report(z, k=k)
    return z, assign, labels, metrics


def save_outputs(out_dir: Path, mode: str, z: torch.Tensor, metrics: Dict[str, float], labels: np.ndarray, addresses: list | None) -> None:
    out_dir.mkdir(parents=True, exist_ok=True)
    np.save(out_dir / f"{mode}_embeddings.npy", z.detach().cpu().numpy())
    with open(out_dir / f"{mode}_metrics.json", "w") as f:
        json.dump(metrics, f, indent=2)
    if labels is not None:
        np.save(out_dir / f"{mode}_labels.npy", labels)
        # Also save CSV with addresses if available
        if addresses is not None and len(addresses) == labels.shape[0]:
            with open(out_dir / f"{mode}_labels.csv", "w") as f:
                f.write("address,label\n")
                for addr, lab in zip(addresses, labels.tolist()):
                    f.write(f"{addr},{lab}\n")


def main():
    parser = argparse.ArgumentParser(description="Unsupervised GNN clustering with balance-aware loss")
    parser.add_argument("--graph_pt", required=True, help="Path to .pt saved PyG Data")
    parser.add_argument("--mode", choices=["baseline", "balanced"], default="baseline")
    parser.add_argument("--epochs", type=int, default=50)
    parser.add_argument("--hidden", type=int, default=64)
    parser.add_argument("--emb_dim", type=int, default=32)
    parser.add_argument("--k", type=int, default=10, help="Number of clusters for balanced mode")
    parser.add_argument("--lr", type=float, default=1e-3)
    parser.add_argument("--neg_ratio", type=float, default=1.0)
    parser.add_argument("--lambda_balance", type=float, default=5.0)
    parser.add_argument("--lambda_entropy", type=float, default=0.5)
    parser.add_argument("--lambda_smooth", type=float, default=1.0)
    parser.add_argument("--out_dir", type=str, default=str(Path(__file__).resolve().parent.parent / "outputs"), help="Directory to save outputs")
    parser.add_argument("--use_assign_labels", action="store_true", help="In balanced mode, save head-argmax labels")
    args = parser.parse_args()

    device = torch.device("cuda" if torch.cuda.is_available() else "cpu")
    data: Data = torch.load(args.graph_pt)
    print(f"Loaded graph: N={data.num_nodes} E={data.num_edges} F={data.num_features}")

    if args.mode == "baseline":
        z, metrics = run_baseline(data, args.hidden, args.emb_dim, args.lr, args.epochs, args.neg_ratio, device)
        print("Baseline metrics:", metrics)
        # Save outputs
        out_dir = Path(args.out_dir)
        labels = None
        if hasattr(data, "addresses"):
            addresses = list(data.addresses)
        else:
            addresses = None
        save_outputs(out_dir, "baseline", z, metrics, labels if labels is not None else np.array([]), addresses)
    else:
        z, assign, labels_t, metrics = run_balanced(
            data,
            args.hidden,
            args.emb_dim,
            args.k,
            args.lr,
            args.epochs,
            args.neg_ratio,
            args.lambda_balance,
            args.lambda_entropy,
            args.lambda_smooth,
            device,
        )
        print("Balanced metrics:", metrics)
        # Save outputs
        out_dir = Path(args.out_dir)
        labels_np = labels_t.detach().cpu().numpy() if args.use_assign_labels else np.array([])
        if hasattr(data, "addresses"):
            addresses = list(data.addresses)
        else:
            addresses = None
        save_outputs(out_dir, "balanced", z, metrics, labels_np, addresses)


if __name__ == "__main__":
    main()


