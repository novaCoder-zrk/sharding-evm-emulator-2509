# -*- coding: utf-8 -*-
import json
import os
import random
from eth_account import Account
from eth_utils import keccak, to_hex
from eth_abi import encode
from web3 import Web3
import numpy as np

w3 = Web3()

# 工具函数
def clean_hex(hex_str):
    return "0x" + hex_str.lower().replace("0x", "").lstrip("0")

def generate_random_address():
    return "0x" + os.urandom(20).hex()


def gen_single_tx(from_addr, to_addr, cur_nonce, fn_name, inputs, contract):
    """
    生成单笔交易 (EVM t8n 格式)
    :param from_addr: 交易发起者地址
    :param to_addr: 合约地址
    :param cur_nonce: 当前账户的 nonce
    :param fn_name: 函数名 (比如 "increment" 或 "transfer")
    :param inputs: 函数参数 (按 ABI 顺序传入)
    :param contract: web3.eth.contract 对象
    """
    # 1. 获取函数对象并编码 data
    fn = getattr(contract.functions, fn_name)(*inputs)
    encoded_data = fn._encode_transaction_data() 


    # 2. 构造 evm t8n 所需的 JSON
    new_tx = {
        "from": from_addr,
        "nonce": hex(cur_nonce),
        "gasPrice": "0x1",
        "gas": "0x20000",
        "to": to_addr,
        "value": "0x0",
        "input": clean_hex(encoded_data),  # 注意: evm t8n 用 "input"
        "hash": "0x" + os.urandom(32).hex()  # 模拟 hash，实际链上会由签名决定
    }
    return new_tx


def gen_txs_for_importWatermelon(abi_path, contract_address, accounts, account_nonces, num_txs):
    with open(abi_path, "r") as f:
        abi = json.load(f)

    contract = w3.eth.contract(address=contract_address, abi=abi)
    txs = []
    for i in range(num_txs):
        acct = random.choice(accounts)
        cur_nonce = account_nonces[acct]
        fn_name = "importWatermelon"
        inputs = [1]
        new_tx = gen_single_tx(acct, contract_address, cur_nonce, fn_name, inputs, contract)
        account_nonces[acct] += 1
        txs.append(new_tx)

    return txs, account_nonces



def main():


    # 用于记录生成的交易
    txs = []
    

    # 读取 ABI
    # with open("../simple_contract/output/SimpleIncrement.abi", "r") as f:
    #     abi = json.load(f)
    # contract_address = w3.to_checksum_address("0xad0998e3033db36b05991b9d8b14fad22146bf64")
    # contract = w3.eth.contract(address=contract_address, abi=abi)
    # from_addr = w3.to_checksum_address("0x87e8b56a4b1d9d19a14fe56e51fe1fd03b6b43e8")
    # cur_nonce = 0
    # fn_name = "increment"
    # inputs = [w3.to_checksum_address(generate_random_address())]
    # tx = gen_single_tx(from_addr,contract_address, cur_nonce, fn_name, inputs, contract)

    # txs.append(tx)
    # 用于记录每个账户的nonce
    accounts = [] 
    account_nonces = {}
    for i in range (1):
        acct = "0x327c01fdcb67be2fff689e84d9b05e65db934260"
        accounts.append(acct)
        account_nonces[acct] = 1

    contract_address = w3.to_checksum_address("0x9db72644998e3e4060fa07d49fceb34f7c2578b4")

    new_txs, account_nonces = gen_txs_for_importWatermelon(
        "./output_shop/WatermelonShop.abi",
        contract_address,
        accounts,
        account_nonces,
        1,
    )
    txs.extend(new_txs)
    # 写文件
    with open("./txs.json", "w") as f:
        json.dump(txs, f, indent=2)

if __name__ == "__main__":
    main()
