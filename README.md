# Panel

一个面向单机和小规模服务器的轻量级控制面板：用一个 Go 二进制管理 Web 终端、Nginx、蓝绿部署、定时任务、常用软件安装和运维 Agent。

前端由 React 构建并通过 `go:embed` 打包，运行时只需要一个可执行文件和一个数据目录。状态、审计记录与配置备份保存在 SQLite 中，无需额外数据库。

> [!WARNING]
> Panel 可以修改 nginx、控制 systemd 服务并打开服务器终端。请只在可信环境中使用，保持默认的本地监听，并通过带 TLS 和访问控制的反向代理对外提供服务。

## 核心能力

| 模块 | 能力 |
| --- | --- |
| 应用部署 | 上传二进制或 ZIP、blue/green 双槽、健康检查、按权重灰度、完整发布流程与快速回滚 |
| 面板更新 | 上传新版 Panel、平台与架构校验、自动替换和重启、启动失败自动回滚 |
| Nginx | 可视化与源码编辑、写前备份、`nginx -t` 失败自动恢复、运行状态与 access/error/journal 日志监控 |
| 快捷安装 | 通过 apt、dnf、yum 或 apk 安装 Nginx、Docker、MySQL、PostgreSQL、Redis |
| Web 终端 | 服务端 PTY 会话、断线继续运行、重连回放、多客户端共享、会话自动回收 |
| 定时任务 | Cron 调度、手动触发、超时终止整个进程组、输出与执行历史 |
| 运维 Agent | Anthropic 或 OpenAI 兼容接口、SSE 流式对话、图片与文本附件、只读/变更/命令三级权限 |
| 外部接入 | 飞书、钉钉、标准 OAuth2 登录，SMTP/STARTTLS/隐式 TLS 邮件配置与发送测试 |
| 安全与审计 | bcrypt、TOTP 2FA、HttpOnly 会话、CSRF、OAuth state、登录限流、操作审计 |

Panel 更适合个人服务器或小团队的少量 Linux 主机；它不是多租户 PaaS，也不提供 Kubernetes 编排。

## 工作方式

每个应用有 blue 和 green 两个长期存在的 systemd 服务。新版本先部署到空闲槽位，健康检查通过后，再由 nginx 按权重逐步放量。

```text
                         nginx upstream
请求 ──────────────────┬───────────────────────────────
                       ├── blue  :19000  weight=90  v1.2.0
                       └── green :19001  weight=10  v1.3.0
                                      ▲
                                      └─ 调整权重并 reload，无需重启应用
```

上传新版本时可以选择“仅上传”“灰度发布”或“自动全量”。一次完整的灰度发布流程是：

1. 上传新版本，部署到当前空闲槽位。
2. 等待可选的 HTTP 健康检查通过。
3. 从 1% 或指定权重开始观察日志与监控。
4. 继续放量并提升为稳定版本，或者把权重降为 0 立即回滚。

ZIP 安装包可以显式填写包内启动文件；留空时 Panel 会优先查找与应用同名的文件或唯一可执行文件。解压会拒绝绝对路径、目录穿越、符号链接、异常条目数量和超限的展开体积。

业务程序只需监听 Panel 注入的端口环境变量（默认 `PORT`）。建议同时提供一个返回 2xx/3xx 的健康检查地址。

```go
port := os.Getenv("PORT")
http.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
})
log.Fatal(http.ListenAndServe(":"+port, nil))
```

## 快速开始

### 环境要求

- Linux 与 systemd（真实应用部署所必需）
- nginx
- Go 1.25.5 或更高版本
- Node.js 20 或更高版本
- GNU Make、Git

### 构建与安装

```bash
git clone --recurse-submodules https://github.com/xinjiyuan97/deploy-panel.git
cd deploy-panel

make deps
make build
sudo make install

sudo systemctl daemon-reload
sudo systemctl enable --now panel
```

默认安装内容：

```text
/usr/local/bin/panel        可执行文件
/etc/panel/config.json      配置文件
/var/lib/panel/             SQLite、上传版本与 nginx 备份
```

Panel 默认监听 `127.0.0.1:8088`。首次访问会进入初始化页面，用于创建第一个管理员账号。自动化安装也可以在首次启动时传入 `PANEL_ADMIN_USER` 和 `PANEL_ADMIN_PASSWORD`；账号创建后应移除这两个环境变量。

### 配置 HTTPS 反向代理

先在 nginx 的 `http` 块中定义 WebSocket 连接映射：

```nginx
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}
```

再创建站点配置：

```nginx
server {
    listen 443 ssl;
    server_name panel.example.com;

    ssl_certificate     /etc/letsencrypt/live/panel.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/panel.example.com/privkey.pem;

    # 建议在这里增加 IP 白名单、VPN 或额外身份认证。
    location / {
        proxy_pass http://127.0.0.1:8088;
        proxy_http_version 1.1;

        proxy_set_header Host              $host;
        proxy_set_header X-Real-IP         $remote_addr;
        proxy_set_header X-Forwarded-For   $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Upgrade           $http_upgrade;
        proxy_set_header Connection        $connection_upgrade;

        # WebSocket 与 Agent SSE 都是长连接。
        proxy_buffering off;
        proxy_read_timeout 3600s;
    }
}
```

应用配置后访问 `https://panel.example.com`。生产环境应保持 `cookie_secure: true`。

## 配置

完整示例见 [`deploy/config.example.json`](deploy/config.example.json)。配置文件默认位于 `/etc/panel/config.json`，修改后重启 Panel 生效。

常用环境变量：

| 变量 | 用途 |
| --- | --- |
| `PANEL_CONFIG` | 配置文件路径 |
| `PANEL_LISTEN` | HTTP 监听地址 |
| `PANEL_DATA_DIR` | 数据目录 |
| `PANEL_NGINX_BIN` / `PANEL_NGINX_CONF` / `PANEL_NGINX_DIRS` | nginx 程序、主配置、受管目录 |
| `PANEL_SYSTEMD_DIR` / `PANEL_DEPLOY_ROOT` | systemd unit 目录、应用版本目录 |
| `PANEL_TERMINAL_ENABLED` / `PANEL_TERMINAL_SHELL` | Web 终端开关与 shell |
| `PANEL_TERMINAL_MAX_SESSIONS` | 最大终端会话数 |
| `PANEL_COOKIE_SECURE` | 是否仅通过 HTTPS 发送会话 cookie |
| `PANEL_LOG_LEVEL` | `debug`、`info`、`warn` 或 `error` |

查看合并默认值和环境变量后的最终配置：

```bash
panel -config /etc/panel/config.json -print-config
```

重置管理员密码并使该用户现有会话全部失效：

```bash
sudo panel -config /etc/panel/config.json -reset-password admin
```

### 终端会话

浏览器断开不会结束 PTY，会话会在重新连接时回放最近的原始输出。默认情况下，无客户端且无输出超过 24 小时的会话会被回收；Panel 进程退出时会清理所有 PTY。

如果终端需要跨 Panel 重启继续存在，可以让 Panel attach 到 tmux：

```json
{
  "terminal": {
    "shell": "tmux",
    "args": ["new-session", "-A", "-s", "panel-{{session}}"]
  }
}
```

### 快捷安装

「系统工具 → 快捷安装」提供 Nginx、Docker、MySQL、PostgreSQL 和 Redis 的发行版软件包安装。它只使用本机已有的 apt、dnf、yum 或 apk，不执行远程 `curl | sh` 脚本。

这项能力默认关闭。启用后，每次安装仍会先展示完整命令，并要求输入类似 `INSTALL nginx` 的确认文字。任务在后台运行，同一软件不会并发安装，结果、退出码和截断后的输出会保存在 SQLite 与审计日志中。快捷安装要求 Panel 以 root 身份运行。

### 更新 Panel 自身

「设置 → 面板更新」可以上传当前 Linux/CPU 架构对应的新版 Panel 单文件程序。后端会核对可执行格式，并实际运行 `panel -version` 完成身份和版本校验。校验通过后，独立更新助手会：

1. 将当前程序备份到数据目录的 `updates/panel.previous`；
2. 原子替换 Panel 可执行文件并重启 `panel.service`；
3. 通过本机健康接口确认新版本已经启动；
4. 启动失败时恢复备份并再次重启旧版本。

自动更新要求使用仓库提供的 systemd unit，其中 `KillMode=process` 能让更新助手在主进程重启期间继续完成健康检查和回滚。面板更新只会重启 Panel 自身，不会停止它托管的业务服务。

### OAuth、SMTP 与 2FA

运行时集成统一在「设置」的二级页面管理：

- OAuth 支持飞书、钉钉和标准 OAuth2 Authorization Code 流程；Client Secret 只在服务端保存，读取接口仅返回是否已配置；
- 第三方身份不会自动创建管理员，配置的用户名字段必须映射到一个现有、未禁用的本地账号；
- OAuth 登录使用一次性 state 并绑定 HttpOnly Cookie；启用了 TOTP 的本地账号在 OAuth 回调后仍需通过动态验证码；
- SMTP 支持 STARTTLS、隐式 TLS 和明文连接，可在页面中发送测试邮件；密码不会返回浏览器；
- TOTP 密钥需要先用验证器生成的有效验证码确认，关闭 2FA 需要同时提供当前密码和动态验证码。

生产环境建议在配置文件中设置公开的 `base_url`，确保 OAuth 回调地址稳定：

```json
{
  "base_url": "https://panel.example.com"
}
```

### 非 root 运行

默认 systemd unit 以 root 运行，因为 Panel 需要写 nginx 配置、创建 systemd unit 和打开高权限终端。若要降低权限，请：

- 为 Panel 用户授予受管 nginx 目录、部署目录和 systemd unit 目录的必要写权限；
- 通过 `nginx.test_cmd`、`nginx.reload_cmd` 和受限的 `systemctl` wrapper 只放行明确命令；
- 如果不需要服务器 shell，将 `terminal.enabled` 设为 `false`。

不要给 Panel 用户配置无限制的 `sudo`，否则非 root 运行不会形成有效的安全边界。

## 安全边界

Panel 按“获得管理员会话即获得服务器管理能力”的模型设计。现有保护包括：

- 会话 cookie 使用 HttpOnly、SameSite=Strict，并支持 Secure；所有写请求额外校验 CSRF token；
- WebSocket 握手同时校验登录会话、CSRF token 和 Origin；
- nginx 文件访问在解析 `..` 与符号链接后，仍必须落在配置的受管目录内；
- 配置写入使用临时文件与原子替换，`nginx -t` 失败时自动恢复；
- 上传文件有大小限制并记录 SHA-256；Panel 自更新还会校验操作系统、CPU 架构与版本输出，并保留可回滚备份；定时任务超时会终止整个进程组；
- Agent 的变更工具默认关闭，任意命令还需要用户逐条确认；
- 快捷安装、OAuth 登录和邮件通知总开关默认关闭，安装命令来自固定白名单；
- OAuth 和 SMTP 密钥不会通过读取接口返回，空白密钥字段表示保留原值；
- TOTP 2FA 同时保护密码登录与 OAuth 登录；
- SQLite 文件会被收紧为 `0600`；其中仍包含 OAuth、SMTP、Agent 与 TOTP 密钥，备份时应按敏感数据保护；
- 重要操作写入 SQLite 审计日志。

当前未内置 IP 白名单和多用户细粒度 RBAC。请在 Nginx、VPN 或零信任网关层补充网络访问控制。

如发现安全问题，请不要公开可利用细节，优先通过仓库所有者可用的私密渠道报告。

## 本地开发

仓库通过 git submodule 引入聊天 UI，因此 clone 时需要 `--recurse-submodules`；已有仓库可运行 `make deps` 补齐。

```bash
# 终端 1：Go API，监听 127.0.0.1:8088
make dev

# 终端 2：Vite，监听 127.0.0.1:5173 并代理 API/WebSocket
make dev-web
```

打开 <http://localhost:5173>。开发配置会把 nginx 和 systemd 操作替换为无副作用命令，因此也可以在 macOS 上运行界面。

提交前建议执行：

```bash
make check       # go vet、Go 测试、前端类型检查
make test-race   # Go 竞态检测
```

主要目录：

```text
cmd/panel/          程序入口与服务装配
internal/api/       HTTP 与 WebSocket API
internal/auth/      登录、会话、CSRF 与限流
internal/deploy/    systemd、版本与蓝绿发布编排
internal/installer/ 固定软件目录、后台安装任务与输出限制
internal/nginxcfg/  nginx 解析、验证、备份和灰度配置
internal/terminal/  PTY 与 WebSocket 会话
internal/scheduler/ 定时任务调度
internal/selfupdate/ Panel 自更新、健康确认与失败回滚
internal/agent/     模型适配、工具与对话循环
internal/store/     SQLite schema 与数据访问
internal/systemsettings/ 功能开关、OAuth、SMTP 配置与邮件测试
web/                React 前端
deploy/             配置示例与 systemd unit
```

## 已知限制

- 真实部署仅支持 Linux + systemd；macOS 等平台仅适合本地开发。
- 灰度请求头仅在 Panel 托管完整 nginx `server` 块时生效。
- 定时任务依赖 Panel 进程存活；关键系统任务仍应使用 systemd timer 或 cron。
- 每个应用固定为两个槽位，不支持三个以上版本同时接收流量。

## License

[MIT](LICENSE)
