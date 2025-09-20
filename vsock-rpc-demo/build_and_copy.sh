docker build -t vsock-rpc-app:latest .

docker save -o vsock-rpc-app.tar vsock-rpc-app:latest

scp ./vsock-rpc-app.tar root@121.89.95.133:/root