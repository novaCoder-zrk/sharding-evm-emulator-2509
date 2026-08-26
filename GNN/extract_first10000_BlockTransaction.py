#!/usr/bin/env python3
import zipfile

fileDir = "./"
files = [
    "24250000to24499999_BlockTransaction"
]

MAX_TX  = 10000
outPath = "./datasets/transactions_first10000.csv"

def ToInt(str):
    return None if str=="None" else int(str)
def ToStr(str):
    return None if str=="None" else str
def Fmt(v):
    return "None" if v is None else str(v)

tx_count = 0

for file in files:
    print(file)
    theZIP = zipfile.ZipFile(fileDir+file+".zip", 'r')
    theCSV = theZIP.open(file+".csv")
    head = theCSV.readline()

    fout = open(outPath, "w")
    fout.write(head.decode("utf-8"))

    oneLine = theCSV.readline().decode("utf-8").strip()
    while (oneLine!="") and tx_count < MAX_TX:
        oneArray = oneLine.split(",")

        # blockNumber,timestamp,transactionHash,from,to,toCreate,fromIsContract,toIsContract,value,gasLimit,gasPrice,gasUsed,callingFunction,isError,eip2718type,baseFeePerGas,maxFeePerGas,maxPriorityFeePerGas,blobHashes,blobBaseFeePerGas,blobGasUsed,authorizations

        blockNumber           = int(oneArray[0])
        timestamp             = int(oneArray[1])
        transactionHash       = oneArray[2]
        sender                = oneArray[3]
        to                    = oneArray[4]
        toCreate              = oneArray[5]
        fromIsContract        = oneArray[6]
        toIsContract          = oneArray[7]
        value                 = int(oneArray[8])
        gasLimit              = int(oneArray[9])
        gasPrice              = int(oneArray[10])
        gasUsed               = int(oneArray[11])
        callingFunction       = oneArray[12]
        isError               = ToStr(oneArray[13])
        eip2718type           = ToInt(oneArray[14])
        baseFeePerGas         = ToInt(oneArray[15])
        maxFeePerGas          = ToInt(oneArray[16])
        maxPriorityFeePerGas  = ToInt(oneArray[17])
        blobHashes            = oneArray[18]
        blobBaseFeePerGas     = oneArray[19]
        blobGasUsed           = oneArray[20]
        authorizations        = oneArray[21]

        fout.write(",".join(Fmt(v) for v in [
            blockNumber, timestamp, transactionHash, sender, to, toCreate,
            fromIsContract, toIsContract, value, gasLimit, gasPrice, gasUsed,
            callingFunction, isError, eip2718type, baseFeePerGas,
            maxFeePerGas, maxPriorityFeePerGas, blobHashes, blobBaseFeePerGas,
            blobGasUsed, authorizations
        ])+"\n")

        tx_count += 1
        if tx_count % 100000 == 0:
            print(tx_count)
        oneLine = theCSV.readline().decode("utf-8").strip()

    fout.close()
    theCSV.close()
    theZIP.close()

print(tx_count, "->", outPath)
