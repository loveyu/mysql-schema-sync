# 本地构建与安装：make 编译，make install 安装到 PREFIX/bin
BINARY := mysql-schema-sync
PREFIX ?= /usr/local

# 仅支持当前环境（linux/amd64），关闭 CGO 保证纯静态编译
GOOS := linux
GOARCH := amd64
CGO_ENABLED := 0

LDFLAGS := -s -w

SRC_FILES := $(shell find . -name '*.go') $(wildcard internal/assets/*)

.PHONY: all install clean

all: $(BINARY)

$(BINARY): $(SRC_FILES) go.mod
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) .

install: $(BINARY)
	install -m 755 -d $(PREFIX)/bin
	install -m 755 $(BINARY) $(PREFIX)/bin/$(BINARY)

clean:
	rm -f $(BINARY)
