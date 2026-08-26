#!/usr/bin/env python3
import zipfile

fileDir = "./"
files = [
    "24250000to24499999_BlockTransaction"
]

# 1-indexed tx ranges -> output csv
RANGES = [
    (10001, 20000, "./datasets/transactions_10001to20000.csv"),
    (20001, 30000, "./datasets/transactions_20001to30000.csv"),
]
MAX_TX = max(end for _, end, _ in RANGES)

def ToInt(str):
    return None if str=="None" else int(str)
def ToStr(str):
    return None if str=="None" else str
def Fmt(v):
    return "None" if v is None else str(v)

tx_count = 0
fouts = {}   # start -> (end, file handle)

for file in files:
    print(file)
    theZIP = zipfile.ZipFile(fileDir+file+".zip", 'r')
    theCSV = theZIP.open(file+".csv")
    head = theCSV.readline()

    for start, end, outPath in RANGES:
        f = open(outPath, "w")
        f.write(head.decode("utf-8"))
        fouts[start] = [end, f]

    oneLine = theCSV.readline().decode("utf-8").strip()
    while (oneLine!="") and tx_count < MAX_TX:
        tx_count += 1

        for start, (end, fout) in fouts.items():
            if start <= tx_count <= end:
                fout.write(oneLine+"\n")

        if tx_count % 10000 == 0:
            print(tx_count)
        oneLine = theCSV.readline().decode("utf-8").strip()

    for start, (end, fout) in fouts.items():
        fout.close()
    theCSV.close()
    theZIP.close()

print(tx_count, "rows scanned")
for start, end, outPath in RANGES:
    print(f"[{start}, {end}] -> {outPath}")
