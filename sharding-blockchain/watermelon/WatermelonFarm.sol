// SPDX-License-Identifier: MIT
pragma solidity ^0.8.7;

contract WatermelonFarm {

    uint public totalSupply;

    function grow(uint amount) external {
        totalSupply += amount;
    }

    function transferToWatermelonShop(uint amount) external returns (uint)  {
        require(totalSupply >= amount ,"Watermelon amount can not be negative!");
        totalSupply -= amount;
        return amount;
    }

}