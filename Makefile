.PHONY: build run vet test clean

BIN := luabot

build:
	go build -tags goolm -o $(BIN) .

run: build
	./$(BIN) -config config.json

test:
	go test -tags goolm ./...

vet:
	go vet -tags goolm ./...

clean:
	rm -f $(BIN)
