BIN := bin/easy-agent-launcher
# Wails build tags: "desktop production"; on Linux with webkit2gtk-4.1 add webkit2_41
DESKTOP_TAGS ?= desktop production webkit2_41
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.0.1)

.PHONY: build build-desktop test install clean
build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(BIN) ./cmd/easy-agent-launcher

# Desktop shell (Wails): needs a CGO toolchain + system WebView dev packages
# (Linux: libgtk-3-dev libwebkit2gtk-4.1-dev; macOS: Xcode CLT; Windows: MSVC).
build-desktop:
	CGO_ENABLED=1 go build -tags "$(DESKTOP_TAGS)" -o bin/easy-agent-desktop ./desktop

test:
	CGO_ENABLED=0 go test ./cmd/... ./internal/...

install: build
	install -Dm755 $(BIN) $(DESTDIR)/usr/local/bin/easy-agent-launcher

clean:
	rm -rf bin
