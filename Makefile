BINARY      ?= panel
VERSION     ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
GOFLAGS     ?=
LDFLAGS     := -s -w -X main.version=$(VERSION)
NPM         ?= npm

# Cross-compilation targets for `make release`.
PLATFORMS := linux/amd64 linux/arm64

.DEFAULT_GOAL := build

.PHONY: help
help: ## 显示所有可用目标
	@grep -hE '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}'

# ---------------------------------------------------------------- frontend

.PHONY: deps
deps: ## 拉取子模块并安装前端依赖
	git submodule update --init --recursive
	$(NPM) --prefix web ci

web/node_modules: web/package-lock.json
	$(NPM) --prefix web ci
	@touch web/node_modules

.PHONY: web
web: web/node_modules ## 构建前端（产物在 web/dist，会被 go:embed 打进二进制）
	$(NPM) --prefix web run build

.PHONY: web-typecheck
web-typecheck: web/node_modules ## 前端类型检查
	$(NPM) --prefix web run typecheck

# ---------------------------------------------------------------- backend

.PHONY: build
build: web ## 构建包含前端的单文件二进制
	CGO_ENABLED=0 go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/panel
	@echo "已生成 ./$(BINARY)  ($(VERSION))"

.PHONY: build-go
build-go: ## 只重新编译 Go 部分，复用已有的 web/dist
	CGO_ENABLED=0 go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/panel

.PHONY: release
release: web ## 交叉编译 Linux amd64 / arm64 到 dist/
	@mkdir -p dist
	@for platform in $(PLATFORMS); do \
		os=$${platform%/*}; arch=$${platform#*/}; \
		echo "  building $$os/$$arch"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch \
			go build -ldflags "$(LDFLAGS)" -o dist/$(BINARY)-$$os-$$arch ./cmd/panel || exit 1; \
	done
	@ls -lh dist/

# ---------------------------------------------------------------- dev

.PHONY: dev
dev: ## 本地开发：后端 :8088，Vite :5173 并代理 /api
	@echo "后端将监听 127.0.0.1:8088，前端请另开一个终端跑 make dev-web"
	PANEL_DATA_DIR=$(PWD)/.dev-data \
	PANEL_LISTEN=127.0.0.1:8088 \
	PANEL_COOKIE_SECURE=false \
	go run ./cmd/panel -config $(PWD)/panel.dev.json

.PHONY: dev-web
dev-web: web/node_modules ## 启动 Vite 开发服务器（http://localhost:5173）
	$(NPM) --prefix web run dev

# ---------------------------------------------------------------- quality

.PHONY: test
test: ## 运行 Go 测试
	go test ./...

.PHONY: test-race
test-race: ## 带竞态检测运行测试
	go test -race ./...

.PHONY: cover
cover: ## 生成覆盖率报告
	go test -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out | tail -1
	@echo "详细报告: go tool cover -html=coverage.out"

.PHONY: vet
vet: ## go vet
	go vet ./...

.PHONY: fmt
fmt: ## 格式化 Go 代码
	gofmt -w -s $$(git ls-files '*.go' 2>/dev/null || find . -name '*.go' -not -path './web/*')

.PHONY: check
check: vet test web-typecheck ## 提交前跑一遍

# ---------------------------------------------------------------- install

PREFIX      ?= /usr/local
DATA_DIR    ?= /var/lib/panel
CONFIG_DIR  ?= /etc/panel

.PHONY: install
install: build ## 安装到系统并配置 systemd（需要 root）
	install -d $(DESTDIR)$(PREFIX)/bin $(DESTDIR)$(CONFIG_DIR) $(DESTDIR)$(DATA_DIR)
	install -m 0755 $(BINARY) $(DESTDIR)$(PREFIX)/bin/$(BINARY)
	@if [ ! -f $(DESTDIR)$(CONFIG_DIR)/config.json ]; then \
		install -m 0640 deploy/config.example.json $(DESTDIR)$(CONFIG_DIR)/config.json; \
		echo "已写入默认配置 $(CONFIG_DIR)/config.json"; \
	else \
		echo "$(CONFIG_DIR)/config.json 已存在，保持不变"; \
	fi
	install -m 0644 deploy/panel.service $(DESTDIR)/etc/systemd/system/panel.service
	@echo
	@echo "接下来："
	@echo "  systemctl daemon-reload"
	@echo "  systemctl enable --now panel"
	@echo "  然后浏览器打开面板完成首次初始化"

.PHONY: clean
clean: ## 清理构建产物
	# web/dist 不在清理范围内：里面有一个已提交的占位 index.html，删掉之后
	# go:embed 会直接编译失败。要重建前端产物用 `make web`（Vite 自己会清空目录）。
	rm -rf $(BINARY) dist coverage.out .dev-data

.PHONY: distclean
distclean: clean ## 连同前端产物与依赖一起清理（之后必须先 make web 才能 go build）
	rm -rf web/dist web/node_modules
	@echo "web/dist 已删除；重新构建前请先运行 make deps && make web"
