// SPDX-License-Identifier: MIT
// 跨分片 demo 用最小 Counter 合约：
//   state: counter (slot 0)
//   increment(): counter += 1
//   add(n):      counter += n
//   getCounter(): 返回 counter（只读，用于本地验证）
pragma solidity ^0.5.11;

contract Counter {
    uint256 public counter;

    function increment() public {
        counter += 1;
    }

    function add(uint256 n) public {
        counter += n;
    }
}
