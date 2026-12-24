BIN := bin/easy-agent-launcher
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.0.1)

.PHONY: build test install clean
build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(BIN) ./cmd/easy-agent-launcher

test:
	CGO_ENABLED=0 go test ./...

install: build
	install -Dm755 $(BIN) $(DESTDIR)/usr/local/bin/easy-agent-launcher

clean:
	rm -rf bin
