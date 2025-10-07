// SPDX-License-Identifier: MIT
pragma solidity ^0.8.7;
import "./WatermelonFarm.sol";
contract WatermelonShop {

    WatermelonFarm watermelonfarm;
    uint watermelonPrice = 2;
    uint totalSupply;

    address seller;

    function importWatermelon(uint amount) external {
        totalSupply += watermelonfarm.transferToWatermelonShop(amount);
    }

    constructor(address farm){
        watermelonfarm = WatermelonFarm(farm);
    }

    function updateWatermelon(uint amount) public  {
        watermelonPrice = amount;
    }

    function purchase(uint amount) external payable {
        totalSupply -= amount;
    }

}