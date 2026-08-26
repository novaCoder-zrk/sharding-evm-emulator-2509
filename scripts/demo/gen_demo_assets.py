# -*- coding: utf-8 -*-
"""
跨分片 TEE demo 测试资产生成器。

生成（写入同目录 gen/ 下）：
  alloc.json   —— 创世预置：3 个 EOA 余额 + Counter B 合约（代码+初始 state）预置在 shard1
  txs.json     —— 交易序列：部署 Counter A（真实 to=null 部署交易，创建地址落在 shard0）
                  + 跨分片调用（shard0 用户 -> shard1 Counter B；shard1 用户 -> shard0 Counter A）

账户->分片映射规则与链侧 utils.Addr2Shard 完全一致：
    shard_id = int(地址末 8 个 hex 字符, 16) % ShardNum
本脚本按该规则暴力搜索出落在目标分片的地址。
"""
import json
import os
import sys

from eth_utils import keccak

SHARD_NUM = 2
HERE = os.path.dirname(os.path.abspath(__file__))
OUT = os.path.join(HERE, "gen")
os.makedirs(OUT, exist_ok=True)

with open(os.path.join(HERE, "build", "Counter.bin")) as f:
    COUNTER_BIN = f.read().strip()          # 创建字节码（部署交易 data 用）

with open(os.path.join(HERE, "build", "Counter.bin-runtime")) as f:
    COUNTER_RUNTIME = f.read().strip()      # 运行时字节码（alloc 预置用）

# ---- Counter ABI selectors ----
SEL_INCREMENT = keccak(text="increment()")[:4].hex()
SEL_ADD = keccak(text="add(uint256)")[:4].hex()
SEL_COUNTER = keccak(text="counter()")[:4].hex()


def addr2shard(addr_hex: str) -> int:
    a = addr_hex.lower().replace("0x", "")
    return int(a[-8:], 16) % SHARD_NUM


def find_addr(shard: int, tag: str) -> str:
    """暴力搜索一个末 8 hex % SHARD_NUM == shard 的地址（无需真实密钥：链接受 unsigned tx 的 from 字段）。
    用 keccak(tag) 派生前缀保证多次运行生成完全相同的地址（可复现）。"""
    seed = keccak(text="symphony-demo:" + tag).hex()[:8]
    base = "5eed" + seed + "beef"
    n = 0
    while True:
        cand = "0x" + (base + format(n, "08x")).zfill(40)[-40:]
        if addr2shard(cand) == shard:
            return cand
        n += 1


def rlp_encode_uint(v: int) -> bytes:
    if v == 0:
        return b"\x80"
    b = v.to_bytes((v.bit_length() + 7) // 8, "big")
    if len(b) == 1 and b[0] < 0x80:
        return b
    return bytes([0x80 + len(b)]) + b


def rlp_encode_bytes(b: bytes) -> bytes:
    if len(b) == 1 and b[0] < 0x80:
        return b
    return bytes([0x80 + len(b)]) + b


def create_address(sender_hex: str, nonce: int) -> str:
    """与 geth crypto.CreateAddress 一致：keccak(rlp([sender20, nonce]))[12:]"""
    sender = bytes.fromhex(sender_hex.lower().replace("0x", ""))
    payload = rlp_encode_bytes(sender) + rlp_encode_uint(nonce)
    return "0x" + keccak(b"\xc0" + payload if False else bytes([0xC0 + len(payload)]) + payload)[12:].hex()


def make_tx(from_addr, to_addr, nonce, data_hex="0x", value="0x0"):
    return {
        "from": from_addr,
        "nonce": hex(nonce),
        "gasPrice": "0x1",
        "gas": "0x200000",
        "to": to_addr,          # None => 合约部署交易
        "value": value,
        "input": data_hex,
        # 与仓库 generate_txs.py 相同的模拟 hash 占位（链侧由 RLP 重算）
        "hash": "0x" + keccak(b"%s|%d" % (from_addr.encode(), nonce)).hex(),
    }


def main():
    # ---- 地址分配（暴力搜索到目标分片）----
    user_a = find_addr(0, "userA")       # shard0 用户
    deployer = find_addr(0, "deployer")  # shard0 部署者
    user_b = find_addr(1, "userB")       # shard1 用户

    # Counter A：deployer 以 nonce=0 真实部署，搜索 deployer 使创建地址落在 shard0
    counter_a = None
    for d in range(200000):
        dep = find_addr(0, "deployer%d" % d)
        ca = create_address(dep, 0)
        if addr2shard(ca) == 0:
            deployer, counter_a = dep, ca
            break
    assert counter_a is not None, "failed to find deployer whose created address lands on shard0"

    # Counter B：预置于创世，地址直接落在 shard1
    counter_b = find_addr(1, "counterB")
    # Counter C：同样预置于创世但地址落在 shard0 —— 用于"shard1 用户 -> shard0 合约"方向。
    # （真实部署的 Counter_A 代码只存在于部署分片 shard0，其他分片的本地 EVM 看不到代码、
    #   无法触发跨分片检测；预置合约随全局 alloc 存在于每个分片，故跨分片调用两个方向都可用。）
    counter_c = find_addr(0, "counterC")

    print("=" * 72)
    print("Account -> shard mapping (rule: last8hex(addr) %% %d)" % SHARD_NUM)
    for name, addr in [("user_A(shard0)", user_a), ("deployer(shard0)", deployer),
                       ("Counter_A(created,shard0)", counter_a),
                       ("user_B(shard1)", user_b), ("Counter_B(preseed,shard1)", counter_b)]:
        print("  %-26s %s -> shard %d" % (name, addr, addr2shard(addr)))
    print("selectors: increment()=0x%s add(uint256)=0x%s counter()=0x%s" % (SEL_INCREMENT, SEL_ADD, SEL_COUNTER))
    print("=" * 72)

    BALANCE = "0x" + format(10**22, "x")

    alloc = {
        user_a: {"balance": BALANCE},
        user_b: {"balance": BALANCE},
        deployer: {"balance": BALANCE},
        # Counter B 预置在 shard1：运行时字节码 + slot0(counter)=100，便于区分预置值与 TEE 写入的新值
        counter_b: {
            "balance": "0x0",
            "code": "0x" + COUNTER_RUNTIME,
            "storage": {"0x" + "00" * 32: "0x" + (100).to_bytes(32, "big").hex()},
        },
        counter_c: {
            "balance": "0x0",
            "code": "0x" + COUNTER_RUNTIME,
            "storage": {"0x" + "00" * 32: "0x" + (200).to_bytes(32, "big").hex()},
        },
    }

    txs = [
        # 交易 1：shard0 部署者真实部署 Counter A（to=null），创建地址落在 shard0
        make_tx(deployer, None, 0, data_hex="0x" + COUNTER_BIN),
        # 交易 2~4：shard0 user_A 调用 shard1 上的 Counter B（跨分片 -> TEE 执行）
        make_tx(user_a, counter_b, 0, "0x" + SEL_INCREMENT),
        make_tx(user_a, counter_b, 1, "0x" + SEL_ADD + "%064x" % 20),
        make_tx(user_a, counter_b, 2, "0x" + SEL_INCREMENT),
        # 交易 5~6：shard1 user_B 调用 shard0 上的 Counter C（预置合约，跨分片 -> TEE 执行）
        make_tx(user_b, counter_c, 0, "0x" + SEL_INCREMENT),
        make_tx(user_b, counter_c, 1, "0x" + SEL_ADD + "%064x" % 5),
    ]

    with open(os.path.join(OUT, "alloc.json"), "w") as f:
        json.dump(alloc, f, indent=2)
    with open(os.path.join(OUT, "txs.json"), "w") as f:
        json.dump(txs, f, indent=2)

    print("written:", os.path.join(OUT, "alloc.json"))
    print("written:", os.path.join(OUT, "txs.json"))
    # 供后续查询脚本使用
    with open(os.path.join(OUT, "meta.json"), "w") as f:
        json.dump({"counter_a": counter_a, "counter_b": counter_b, "counter_c": counter_c,
                   "user_a": user_a, "user_b": user_b, "deployer": deployer,
                   "selectors": {"increment": SEL_INCREMENT, "add": SEL_ADD}}, f, indent=2)

    print("\nexpected final state:")
    print("  Counter_B (preseed 100 on shard1): +1 +20 +1                = 122   on shard1")
    print("  Counter_C (preseed 200 on shard0): +1 (increment) +5 (add)  = 206   on shard0")
    print("  Counter_A (deployed on shard0):    no calls                 = 0     on shard0")


if __name__ == "__main__":
    sys.exit(main())
