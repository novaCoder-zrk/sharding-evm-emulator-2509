all: pb rpc 

pb:

	protoc -I=. --gogofaster_out=:../pb-enclave-host-go --gogofaster_opt=paths=source_relative common/*.proto


rpc:
	protoc -I=. \
		-I=${GOPATH}/pkg/mod/github.com/grpc-ecosystem/grpc-gateway@v1.16.0/third_party/googleapis \
		--gogofaster_out=plugins=grpc:../pb-enclave-host-go \
		--gogofaster_opt=paths=source_relative \
		--grpc-gateway_opt=paths=source_relative \
		--grpc-gateway_out=logtostderr=true:../pb-enclave-host-go \
		--swagger_out=logtostderr=true:../pb-enclave-host-go \
		api/*.proto


pb-dep:
	go get -u google.golang.org/grpc/cmd/protoc-gen-go-grpc
	go get -u github.com/golang/protobuf/protoc-gen-go
	go get -u google.golang.org/grpc
	go install github.com/grpc-ecosystem/grpc-gateway/protoc-gen-grpc-gateway@v1.16.0
	go install github.com/grpc-ecosystem/grpc-gateway/protoc-gen-swagger@v1.16.0
	go get -u github.com/gogo/protobuf/protoc-gen-gogofaster
