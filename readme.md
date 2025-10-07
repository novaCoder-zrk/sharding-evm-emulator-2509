# Symphony

## Sharding Blockchain

The `sharding-blockchain` directory implements a **sharded blockchain** system that extends a modified **block emulator** to support the EVM.  
The `evm` module, adapted from **go-ethereum**, is capable of recognizing **cross-shard smart contract transactions** and is located in the `sharding-evm` subdirectory.

---

## TEE & Enclave

Since the enclave can only communicate with the host through **vsock**, message forwarding via the host is required when the enclave needs to interact with blockchain shards.  
To address this, we implemented the **tee-host** program to serve as a communication proxy between the enclave and the shard network.

Inside the enclave, the **tee-enclave** program receives **CSCTxs** forwarded from the tee-host and invokes a **stateless EVM** to execute transactions.  
The stateless EVM module is implemented in the `enclave-evm` directory.

### Enclave Execution

We deploy the enclave on **Alibaba Cloud enclave-enabled instances**.  
First, we package `tee-enclave` and `enclave-evm` into a Docker image named `enclave:latest`.  
Then, we build the enclave image using **Nitro Enclave** with the following command:

```bash
sudo enclave-cli build-enclave --docker-uri enclave:latest --output-file enclave.eif

To launch the enclave, we run:

sudo enclave-cli run-enclave --cpu-count 2 --memory 1024 --eif-path enclave.eif
```