.PHONY: gen
gen:
	go -C ./pkg/rest-api run -mod=mod github.com/ogen-go/ogen/cmd/ogen@v1.20.1 --config ../../ogen.yml --package restapi --target . --clean ../../api/api-server.yaml
	go -C ./pkg/rest-api mod tidy

.PHONY: test
test:
	go test ./...
