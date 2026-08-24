# 服务器控制面板

一个单文件的轻量级服务器控制面板：Web 终端、可视化 nginx 配置、二进制服务上传部署（带 nginx 灰度发布）、定时任务，以及一个能通过对话操作这台机器的 Agent。

Go 后端 + React 前端，前端用 `go:embed` 打进二进制。部署产物就是**一个可执行文件加一个数据目录**。

```
./panel                    16 MB，无外部依赖（SQLite 是纯 Go 实现）
/var/lib/panel/            SQLite、上传的版本、nginx 备份
```

---

## 它解决什么问题

单机或几台机器的小规模部署里，发布通常是：`scp` 一个二进制上去、`systemctl restart`、祈祷它能起来。出问题的时候没有中间状态可退，只能再 `scp` 一次旧的。

这个面板把这件事变成蓝绿 + 权重灰度：

- 每个应用有 **blue / green 两个槽位**，各自监听一个固定端口，**两个都长期运行**。
- nginx 的 upstream 里两个槽位都在，按 `weight` 分配流量。
- 新版本部署进**空闲那个槽位**，健康检查通过后才开始给流量。
- 灰度就是改权重 + `nginx -s reload`：**不重启任何进程**。
- 回滚是把权重降回 0，一次 reload 生效，**通常在一秒内**。
- 确认没问题后「提升」，灰度槽位变成新的稳定槽位，权重重置为 0，下次发布进入另一个槽位。

```
         ┌──────────────────────────────────┐
 请求 ──▶│ nginx  upstream demo_backend      │
         │   127.0.0.1:19000  weight=90 ────┼──▶ blue  (稳定, v1.2.0)
         │   127.0.0.1:19001  weight=10 ────┼──▶ green (灰度, v1.3.0)
         └──────────────────────────────────┘
                    ▲
                    │ 面板重写这个文件并 reload
```

带上灰度请求头（默认 `X-Canary: 1`）的请求会被强制打到灰度实例，用于上线前定向验证——这一条需要面板托管 server 块才生效。

---

## 功能

| 模块 | 说明 |
| --- | --- |
| **登录** | 本地账号 + bcrypt(cost 12)，会话 cookie 为 HttpOnly + SameSite=Strict，写请求另需 CSRF token；登录失败按 `IP + 用户名` 限流 |
| **终端** | tmux 式常驻会话：PTY 活在服务端，关标签页/刷新/断网都不中断里面的命令，重连自动回放画面。多标签、可共享、可整体关闭 |
| **Nginx** | 表单化编辑常用指令 + 原文编辑兜底。写入前备份到数据库、写入后 `nginx -t`，**不通过自动回滚**；50 个历史版本可一键恢复 |
| **服务部署** | 上传二进制 → 生成 systemd unit → 部署到空闲槽位 → 健康检查 → 按权重放量。含 SHA256、部署日志、journald 日志查看 |
| **定时任务** | 面板自己调度（不是 crontab）：完整输出记录、超时连同**整个进程组**终止、一键手动触发、执行历史 |
| **Agent** | SSE 流式对话，可调用面板的工具查状态、调灰度、读日志。支持 Anthropic 与任意 OpenAI 兼容端点 |
| **审计** | 所有变更操作（含 Agent 代为执行的）都记录操作者、对象、结果、来源 IP |

---

## 快速开始

### 从源码构建

```bash
git clone --recurse-submodules https://github.com/xinjiyuan97/deployment
cd deployment

make deps     # 子模块 + npm ci
make build    # 前端构建 + go build，产出 ./panel
```

需要 Go ≥ 1.24 与 Node ≥ 20。已经 clone 过但没带 `--recurse-submodules` 的话，`make deps` 会补上。

### 安装到服务器

```bash
sudo make install
sudo systemctl daemon-reload
sudo systemctl enable --now panel
```

面板默认监听 `127.0.0.1:8088`。**不要直接把它暴露到公网** —— 用它管理的那个 nginx 反代一层，加上 TLS：

```nginx
server {
    listen 443 ssl;
    server_name panel.example.com;

    ssl_certificate     /etc/letsencrypt/live/panel.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/panel.example.com/privkey.pem;

    # 面板能开 root 终端。至少限制一下来源。
    allow 203.0.113.0/24;
    deny  all;

    location / {
        proxy_pass http://127.0.0.1:8088;
        proxy_http_version 1.1;
        proxy_set_header Host              $host;
        proxy_set_header X-Real-IP         $remote_addr;
        proxy_set_header X-Forwarded-For   $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;

        # 终端是 WebSocket，Agent 是 SSE，两者都不能被缓冲。
        proxy_set_header Upgrade    $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
        proxy_buffering off;
        proxy_read_timeout 3600s;
    }
}
```

首次访问会直接进入初始化页面，创建第一个管理员账号。要在自动化安装里跳过这一步，给 systemd unit 加上 `PANEL_ADMIN_USER` / `PANEL_ADMIN_PASSWORD`（建好账号后记得删掉）。

忘记密码：

```bash
sudo panel -config /etc/panel/config.json -reset-password admin
```

会打印一个新密码，并让该用户的所有会话立即失效。

---

## 发布一个服务

面板不对你的程序做任何要求，只有两条约定：

1. **监听环境变量给出的端口**。默认变量名是 `PORT`，可以在应用设置里改成 `LISTEN_ADDR`、`HTTP_PORT` 之类。
2. （可选但强烈建议）**提供一个健康检查路径**，返回 2xx/3xx 即视为就绪。没有它，面板部署完就直接放流量。

一个最小的例子：

```go
port := os.Getenv("PORT")
http.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
    w.WriteHeader(http.StatusOK)
})
log.Fatal(http.ListenAndServe(":"+port, nil))
```

然后：

1. **新建应用** —— 面板分配两个空闲端口，生成 upstream。填了域名就顺带生成完整的 server 块。
2. **上传二进制** —— 记录 SHA256，存进版本目录，不会自动部署。
3. **部署** —— 写入 unit 和环境变量文件、原子替换 `current` 符号链接、`systemctl restart`、等健康检查、按选择的初始权重放量。
4. **放量** —— 1% → 5% → 25% → 100%，每次一个 reload。看着日志和监控走。
5. **提升或回滚** —— 提升让灰度成为新的稳定；回滚一键把权重打回 0。

磁盘上长这样：

```
/var/lib/panel/apps/demo-api/
├── releases/
│   ├── v1.2.0/demo-api
│   └── v1.3.0/demo-api
├── blue/
│   ├── current -> ../releases/v1.2.0/demo-api
│   └── env
└── green/
    ├── current -> ../releases/v1.3.0/demo-api
    └── env

/etc/systemd/system/panel-demo-api-blue.service
/etc/systemd/system/panel-demo-api-green.service
/etc/nginx/conf.d/panel-demo-api.conf     ← 面板全权生成，别手改
```

业务 unit 独立于面板自身的 cgroup（`KillMode=process`），所以**面板重启、升级、崩溃都不会影响正在跑的业务进程**。

---

## 终端会话

会话是**服务端的对象**，不是连接的附属品。PTY 和读取它的协程属于会话，浏览器只是attach/detach：

- 关掉标签页、刷新、笔记本合盖、网断了 —— 里面的命令照常跑。
- 重新打开，服务端把最近 256KB 的原始输出回放给你，画面恢复到断开前的样子。
- 同一个会话可以在多个浏览器里同时打开，画面共享。终端尺寸取**最小**的那个窗口（和 tmux 一样：按最大的画，小窗口那边就会是乱码）。
- 每个会话一个标签页，双击标签重命名。

回收规则：一个会话在**无人连接且无输出**超过 `detached_timeout`（默认 24 小时）后被关闭。持久化必须有上界，否则一个被遗忘的标签页就等于永久泄漏一个 root shell。

**面板重启会关掉所有会话。** 这是刻意的：会话是用 `Setsid` 起的，不主动清理的话它们会变成谁也 attach 不上的孤儿进程，外加一个悬空的 PTY —— 那是泄漏，不是持久化。

如果你需要 shell 连面板重启都活下来，把 shell 换成 tmux：

```json
"terminal": {
  "shell": "tmux",
  "args": ["new-session", "-A", "-s", "panel-{{session}}"]
}
```

`{{session}}` 会被替换成面板的会话 id，保证每个标签页对应一个独立的 tmux 会话；少了它，所有标签页会抢同一个 tmux 会话。

---

## Agent

一个对话窗口，没有历史会话列表 —— 这是运维控制台，不是聊天产品。当前对话会跨刷新保留（id 存在 localStorage），「清空对话」连服务端记录一起删。

设置 → Agent 里选 provider：

- **anthropic** —— Claude Messages API，默认 `claude-opus-5`，走 adaptive thinking，思考过程会在对话里折叠展示
- **openai** —— 任何 OpenAI 兼容端点：官方、DeepSeek、vLLM、本地 Ollama、各种网关
- **mock** —— 不接模型，用来把界面跑通

API Key 只存在服务端的 SQLite 里，接口永远不会把它返回给浏览器。

### 权限是两级开关，默认都关

| 开关 | 打开后 Agent 能做什么 |
| --- | --- |
| 默认（都关） | 只读：看应用与槽位状态、读 journald、检查 nginx 配置、看定时任务与审计 |
| **允许执行变更** | 调灰度权重、提升/回滚、重启服务、写 nginx 配置、触发定时任务 |
| **允许执行命令** | 额外开放 `run_command`，但**每一条命令都要你在对话里点确认**才会执行 |

没打开的工具**根本不会出现在模型可见的工具列表里** —— 提供一个工具再拒绝每次调用，只是白白浪费一轮对话，还会让模型学会「失败是正常的」。

确认卡片走 A2UI 协议：模型输出一段 JSON spec，前端用白名单组件渲染，**不 eval、不执行模型写的任何东西**。

聊天界面用的是 [ChatUIComponent](https://github.com/xinjiyuan97/ChatUIComponent)，以 git 子模块引入（它没发到 npm，包之间用 `workspace:*` 互相引用，无法直接从 git URL 安装）。Vite 直接 alias 到它的 TypeScript 源码，跳过 tsup 构建那一层。

---

## 配置

配置文件默认在 `/etc/panel/config.json`，完整示例见 [deploy/config.example.json](deploy/config.example.json)。常用环境变量覆盖：

| 变量 | 说明 |
| --- | --- |
| `PANEL_CONFIG` | 配置文件路径 |
| `PANEL_LISTEN` | 监听地址 |
| `PANEL_DATA_DIR` | 数据目录 |
| `PANEL_NGINX_BIN` / `PANEL_NGINX_CONF` / `PANEL_NGINX_DIRS` | nginx 可执行文件 / 主配置 / 受管目录（逗号分隔） |
| `PANEL_SYSTEMD_DIR` / `PANEL_DEPLOY_ROOT` | unit 目录 / 版本存放目录 |
| `PANEL_TERMINAL_ENABLED` / `PANEL_TERMINAL_SHELL` | 终端开关与 shell |
| `PANEL_TERMINAL_MAX_SESSIONS` | 并发终端会话上限 |
| `PANEL_COOKIE_SECURE` | 仅在 HTTPS 下才能为 true |

`panel -print-config` 打印最终生效的配置，用来确认覆盖是否按预期生效。

### 以非 root 运行

把需要特权的两类命令换成 sudoers 白名单里的具体命令：

```json
{
  "nginx": {
    "test_cmd":   ["sudo", "-n", "/usr/sbin/nginx", "-t"],
    "reload_cmd": ["sudo", "-n", "/usr/sbin/nginx", "-s", "reload"]
  },
  "deploy": { "systemctl_bin": "/usr/local/bin/panel-systemctl" }
}
```

对应的 sudoers（`visudo -f /etc/sudoers.d/panel`）：

```
panel ALL=(root) NOPASSWD: /usr/sbin/nginx -t, /usr/sbin/nginx -s reload
panel ALL=(root) NOPASSWD: /bin/systemctl restart panel-*, /bin/systemctl start panel-*, \
                           /bin/systemctl stop panel-*, /bin/systemctl daemon-reload
```

还要保证 `panel` 用户对受管的 nginx 目录和 `/etc/systemd/system` 有写权限。

---

## 安全边界

写在前面：**这个面板能重启服务、改 nginx、开 root 终端。** 拿到一个有效会话基本等于拿到这台机器。据此设计：

- 会话 cookie 是 HttpOnly + SameSite=Strict + Secure；写请求额外要求 CSRF token（SameSite 历史上被绕过太多次，不适合作为唯一防线）
- WebSocket 升级校验 Origin 与 CSRF token（浏览器不允许给握手加请求头，所以 token 走 query）
- nginx 路径先 `filepath.Clean` 再解析符号链接，然后与受管目录比对 —— `../../etc/shadow` 和事先埋好的符号链接都出不去
- 上传的二进制先写临时文件再原子改名，截断的上传不会变成可部署的版本
- 定时任务在独立进程组里执行，超时杀整组；环境变量是干净的一套，**面板自己的环境不会泄漏给任务**
- CSP 不允许 `unsafe-eval`；A2UI 渲染器不 eval，模型输出的 spec 按不可信输入处理

**没做的**：多用户细粒度权限、TOTP、IP 白名单。前两个的位置在数据库结构里留好了；IP 白名单请在前面那层 nginx 上做。

---

## 开发

```bash
make dev        # 后端 :8088，用 panel.dev.json（nginx/systemctl 都被替换成 /usr/bin/true）
make dev-web    # 另开一个终端，Vite :5173，代理 /api 与 WebSocket
```

浏览器开 http://localhost:5173。`panel.dev.json` 让整个界面在没装 nginx、没有 systemd 的机器（比如 macOS）上也能点一遍。

```bash
make check      # go vet + go test + 前端类型检查
make test-race  # 带竞态检测
make cover      # 覆盖率
```

### 代码结构

```
cmd/panel/            main：装配、首次初始化、优雅退出
internal/
  config/             配置加载与默认值
  store/              SQLite：schema、模型、查询
  auth/               密码、会话、CSRF 中间件、登录限流
  api/                路由与各模块 handler
  nginxcfg/           解析 / 渲染 / 校验 / 备份回滚 / 灰度配置生成
  deploy/             应用、版本、槽位、systemd unit、灰度编排
  scheduler/          定时任务调度与执行
  terminal/           PTY ↔ WebSocket
  agent/              SSE 事件、provider 适配、工具注册表、对话循环
  webui/              SPA 静态资源服务
web/                  React 前端（vendor/ 下是 ChatUIComponent 子模块）
```

依赖刻意保持得少：`modernc.org/sqlite`（纯 Go，无需 cgo）、`gorilla/websocket`、`creack/pty`、`robfig/cron`、`tufanbarisyildirim/gonginx`、`golang.org/x/crypto`。

---

## 已知限制

- **仅支持 Linux + systemd** 做真实部署。其他平台面板能起来、界面能用，但服务托管相关的功能会报错（总览页会给出提示）。
- **灰度请求头**只在面板托管 server 块时生效，因为它需要在 `proxy_pass` 里用变量。你自己写的 server 块里，权重照常起作用。
- **定时任务依赖面板进程存活**。换来的是输出记录、超时终止和执行历史；需要「面板挂了也要跑」的任务，请仍旧放 crontab。
- **一次只有一个稳定槽位**，不支持三个及以上的并行版本。这是刻意的：蓝绿两槽已经覆盖了绝大多数单机发布场景。

## License

MIT
