#!/usr/bin/env python3
"""Extract the transactions of a block range from the BlockTransaction zip
into a slim CSV (only the columns the allocation pipeline needs:
blockNumber, from, to, value).

The source CSV inside the zip is sorted by block number, so scanning stops
as soon as the end block is passed.

Usage:
    python extract_blocks_BlockTransaction.py \
        --zip 24250000to24499999_BlockTransaction.zip \
        --start_block 24250000 --num_blocks 100000 \
        --out datasets/transactions_blocks24250000to24349999.csv
"""

import argparse
import zipfile

KEEP = (0, 3, 4, 8)  # blockNumber, from, to, value column indices in the raw CSV


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--zip", required=True, help="BlockTransaction zip file")
    parser.add_argument("--start_block", type=int, default=24250000)
    parser.add_argument("--num_blocks", type=int, default=100000)
    parser.add_argument("--out", required=True, help="Output CSV path")
    args = parser.parse_args()

    end_block = args.start_block + args.num_blocks  # exclusive
    inner = None
    tx_count = 0

    theZIP = zipfile.ZipFile(args.zip, "r")
    names = [n for n in theZIP.namelist() if n.lower().endswith(".csv")]
    inner = names[0]
    print(f"{args.zip} -> {inner}; keeping blocks [{args.start_block}, {end_block})")

    theCSV = theZIP.open(inner, "r")
    theCSV.readline()  # raw header, replaced by the slim header below

    with open(args.out, "w") as fout:
        fout.write("blockNumber,from,to,value\n")
        while True:
            line = theCSV.readline()
            if not line:
                break
            parts = line.decode("utf-8").strip().split(",")
            block = int(parts[0])
            if block >= end_block:
                break  # input is block-sorted; the range is complete
            if block >= args.start_block:
                fout.write(",".join(parts[i] for i in KEEP) + "\n")
                tx_count += 1
                if tx_count % 2000000 == 0:
                    print(f"{tx_count} txs (block {block})")

    theCSV.close()
    theZIP.close()
    print(tx_count, "->", args.out)


if __name__ == "__main__":
    main()
