# vsock-rpc

grpc  with vsock

```go
conn, err := grpc.Dial(
		"",
		grpc.WithInsecure(),
		grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
			return vsock.Dial(cid, port, nil)
		}),
	)
	if err != nil {
		log.Fatalf("Failed to connect: %v", err)
	}
	defer conn.Close()

	client := api.NewRpcClient(conn)

	request := &common.AddNumRequest{
		Num1: 5,
		Num2: 3,
	}
	resp, err := client.AddNum(context.Background(), request)
	if err != nil {
		log.Fatalf("Error calling AddNum: %v", err)
	}

	fmt.Printf("Response from AddNum: %v\n", resp)
```



```go

func (s *RPCServer) Start() error {
	var (
		err error
	)
	s.ctx, s.cancel = context.WithCancel(context.Background())

	s.isShutdown = false

	if err = s.RegisterHandler(); err != nil {
		return fmt.Errorf("register handler failed, %s", err.Error())
	}
	listener, err := vsock.Listen(5000, nil)
	fmt.Println("rpc server starting listen on vsock port", 5000)
	if err != nil {
		return fmt.Errorf("failed to listen on vsock port %d: %v", 5000, err)
	}

	go func() {
		err = s.grpcServer.Serve(listener)
		if err != nil {
			s.log.Errorf("gRPC Serve failed, %s", err.Error())
		}
	}()

	s.log.Infof("gRPC server listening on vsock port %d", 5000)

	return nil
}
```