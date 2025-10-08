import argparse
import os
from typing import List

import numpy as np
import pandas as pd


def build_transactions_matrix(
    input_csv: str,
    output_csv: str,
    top_k_addresses: int = 200,
    role: str = "both",
) -> None:
    """
    Convert edge list CSV (block_number, from_address, to_address) into a
    multivariate time-series matrix for TimeGNN, where each column is an address
    and each row is a block index (sorted), containing counts of that address's
    activity in the block.

    - role="both" counts appearances as from OR to.
    - role="from" only counts sender activity.
    - role="to" only counts receiver activity.
    """
    df = pd.read_csv(input_csv)
    if not {"block_number", "from_address", "to_address"}.issubset(df.columns):
        raise ValueError(
            "Input CSV must contain columns: block_number, from_address, to_address"
        )

    # Normalize and drop rows with missing addresses
    df = df.copy()
    df = df.dropna(subset=["from_address"]).reset_index(drop=True)
    # For role filtering
    if role == "from":
        addr_series = df["from_address"].astype(str)
    elif role == "to":
        addr_series = df["to_address"].astype(str)
        addr_series = addr_series.dropna()
        df = df.loc[addr_series.index]
    else:
        # both
        addr_series = pd.concat(
            [df["from_address"].astype(str), df["to_address"].astype(str)],
            ignore_index=True,
        )

    # Pick top-K most active addresses
    top_addrs: List[str] = (
        addr_series.value_counts().head(int(top_k_addresses)).index.tolist()
    )
    if len(top_addrs) == 0:
        raise ValueError("No addresses found to build dataset.")

    # Establish continuous block index
    min_block = int(df["block_number"].min())
    max_block = int(df["block_number"].max())
    blocks = np.arange(min_block, max_block + 1, dtype=np.int64)
    block_df = pd.DataFrame({"block_number": blocks})

    # For each address, count occurrences per block
    # We count appearance as either sender or receiver if role==both
    def count_per_block(sub: pd.DataFrame) -> pd.Series:
        return sub.groupby("block_number").size()

    # Prepare slim dataframe
    cols = ["block_number", "from_address", "to_address"]
    slim = df[cols].copy()

    out = block_df.set_index("block_number")
    for addr in top_addrs:
        if role == "from":
            sel = slim[slim["from_address"].astype(str) == addr]
        elif role == "to":
            sel = slim[slim["to_address"].astype(str) == addr]
        else:
            sel = slim[(slim["from_address"].astype(str) == addr) | (slim["to_address"].astype(str) == addr)]

        cnt = count_per_block(sel)
        # align to full range, fill missing with 0
        out[addr] = cnt.reindex(out.index).fillna(0).astype(np.float32)

    out = out.reset_index(drop=True)

    # Ensure output directory exists
    os.makedirs(os.path.dirname(output_csv), exist_ok=True)
    out.to_csv(output_csv, index=False)
    print(f"Saved dataset matrix: {output_csv} shape={out.shape}")


def main() -> None:
    parser = argparse.ArgumentParser(
        description="Build multivariate time-series dataset from transactions CSV"
    )
    parser.add_argument("--input_csv", required=True)
    parser.add_argument("--output_csv", default="transactions.csv")
    parser.add_argument("--top_k", type=int, default=200)
    parser.add_argument(
        "--role",
        choices=["both", "from", "to"],
        default="both",
        help="Count appearances as sender, receiver or both",
    )
    args = parser.parse_args()

    output_path = args.output_csv
    if not os.path.isabs(output_path):
        # place into datasets/ if relative
        output_path = os.path.join(os.path.dirname(__file__), output_path)

    build_transactions_matrix(
        input_csv=args.input_csv,
        output_csv=output_path,
        top_k_addresses=args.top_k,
        role=args.role,
    )


if __name__ == "__main__":
    main()


