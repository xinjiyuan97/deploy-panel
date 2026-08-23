package nginxcfg

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

// AppUpstream describes the nginx side of one deployed app.
//
// Gradual rollout is done with upstream weights rather than by swapping a
// proxy_pass target: weights let traffic move in steps and, crucially, let it
// move *back* in one reload without restarting anything. The two backends are
// the app's blue and green slots, both permanently listening; only their share
// of traffic changes.
type AppUpstream struct {
	AppName      string
	UpstreamName string
	StablePort   int
	CanaryPort   int
	// CanaryWeight is the percentage of traffic sent to the canary slot, 0-100.
	CanaryWeight int
	// CanaryHeader, when set, routes requests carrying it straight to the canary
	// regardless of weight. Only effective when the panel also owns the server
	// block, because it needs a variable in proxy_pass.
	CanaryHeader string
	// Domain, when set, makes the panel generate a complete server block.
	// Otherwise it emits only the upstream and the operator wires it up.
	Domain     string
	HealthPath string
	// ProxyPassPath is the location the server block proxies; defaults to "/".
	ProxyPassPath string
}

// AppConfigPath is the single file the panel owns for an app. Everything in it
// is regenerated on every change, which is why it must not be hand-edited.
func (m *Manager) AppConfigPath(appName string) string {
	return filepath.Join(m.cfg.CanaryDir, "panel-"+sanitizeName(appName)+".conf")
}

// ApplyAppConfig regenerates and installs the app's nginx file, validating and
// reloading. On failure the previous file is restored by WriteFile.
func (m *Manager) ApplyAppConfig(ctx context.Context, u AppUpstream, actor string) (*WriteResult, error) {
	return m.WriteFile(ctx, m.AppConfigPath(u.AppName), RenderAppConfig(u), actor,
		fmt.Sprintf("应用 %s 灰度权重 %d%%", u.AppName, u.CanaryWeight), true)
}

// RemoveAppConfig deletes the generated file, e.g. when an app is deleted or
// nginx management is turned off for it.
func (m *Manager) RemoveAppConfig(ctx context.Context, appName, actor string) error {
	return m.DeleteFile(ctx, m.AppConfigPath(appName), actor)
}

// RenderAppConfig produces the whole file. It is a pure function so the UI can
// preview exactly what will be written before committing.
func RenderAppConfig(u AppUpstream) string {
	name := sanitizeName(u.AppName)
	// nginx variable names are [A-Za-z0-9_] only: `$my-app_pool` parses as the
	// variable `$my` followed by the literal `-app_pool`, which silently sends
	// every request to a non-existent upstream instead of failing at `nginx -t`.
	varName := strings.ReplaceAll(name, "-", "_")

	upstream := u.UpstreamName
	if upstream == "" {
		upstream = name + "_backend"
	}
	weight := clamp(u.CanaryWeight, 0, 100)
	stableWeight := 100 - weight

	var b strings.Builder
	b.WriteString("# ---------------------------------------------------------------\n")
	b.WriteString("# 由控制面板自动生成，请勿手动修改：下一次部署或调整灰度权重时会被覆盖。\n")
	fmt.Fprintf(&b, "# 应用: %s   灰度: %d%% -> :%d   稳定: %d%% -> :%d\n",
		u.AppName, weight, u.CanaryPort, stableWeight, u.StablePort)
	b.WriteString("# ---------------------------------------------------------------\n\n")

	// nginx rejects weight=0, so a slot with no share is marked `down` instead.
	// Keeping the line visible (rather than omitting it) means the file always
	// shows both slots and their ports.
	fmt.Fprintf(&b, "upstream %s {\n", upstream)
	b.WriteString(serverLine(u.StablePort, stableWeight, "stable"))
	b.WriteString(serverLine(u.CanaryPort, weight, "canary"))
	b.WriteString("    keepalive 32;\n")
	b.WriteString("}\n\n")

	headerVar := ""
	if u.CanaryHeader != "" {
		headerVar = "$http_" + strings.ToLower(strings.ReplaceAll(u.CanaryHeader, "-", "_"))

		fmt.Fprintf(&b, "upstream %s_canary {\n", upstream)
		fmt.Fprintf(&b, "    server 127.0.0.1:%d max_fails=3 fail_timeout=10s;\n", u.CanaryPort)
		b.WriteString("    keepalive 8;\n")
		b.WriteString("}\n\n")

		fmt.Fprintf(&b, "# 带 %s: 1 的请求强制走灰度实例，用于上线前定向验证。\n", u.CanaryHeader)
		fmt.Fprintf(&b, "map %s $%s_pool {\n", headerVar, varName)
		fmt.Fprintf(&b, "    default  %s;\n", upstream)
		fmt.Fprintf(&b, "    \"1\"      %s_canary;\n", upstream)
		fmt.Fprintf(&b, "    \"true\"   %s_canary;\n", upstream)
		fmt.Fprintf(&b, "    \"on\"     %s_canary;\n", upstream)
		b.WriteString("}\n\n")
	}

	if u.Domain == "" {
		fmt.Fprintf(&b, "# 未配置域名，面板只生成 upstream。在你自己的 server 块中使用:\n")
		fmt.Fprintf(&b, "#     proxy_pass http://%s;\n", upstream)
		return b.String()
	}

	target := "http://" + upstream
	if headerVar != "" {
		target = fmt.Sprintf("http://$%s_pool", varName)
	}
	location := u.ProxyPassPath
	if location == "" {
		location = "/"
	}

	b.WriteString("server {\n")
	b.WriteString("    listen 80;\n")
	b.WriteString("    listen [::]:80;\n")
	fmt.Fprintf(&b, "    server_name %s;\n\n", u.Domain)
	fmt.Fprintf(&b, "    access_log /var/log/nginx/%s.access.log;\n", name)
	fmt.Fprintf(&b, "    error_log  /var/log/nginx/%s.error.log;\n\n", name)
	b.WriteString("    client_max_body_size 64m;\n\n")

	fmt.Fprintf(&b, "    location %s {\n", location)
	fmt.Fprintf(&b, "        proxy_pass %s;\n", target)
	b.WriteString("        proxy_http_version 1.1;\n")
	b.WriteString("        proxy_set_header Host              $host;\n")
	b.WriteString("        proxy_set_header X-Real-IP         $remote_addr;\n")
	b.WriteString("        proxy_set_header X-Forwarded-For   $proxy_add_x_forwarded_for;\n")
	b.WriteString("        proxy_set_header X-Forwarded-Proto $scheme;\n")
	b.WriteString("        proxy_set_header Upgrade           $http_upgrade;\n")
	b.WriteString("        proxy_set_header Connection        $connection_upgrade;\n")
	b.WriteString("        proxy_connect_timeout 5s;\n")
	b.WriteString("        proxy_read_timeout    60s;\n")
	// Retrying the other backend on a connection error is what makes a canary
	// that crashes on startup invisible to users instead of a 502 storm.
	b.WriteString("        proxy_next_upstream error timeout http_502 http_503 http_504;\n")
	b.WriteString("        proxy_next_upstream_tries 2;\n")
	b.WriteString("    }\n")

	if u.HealthPath != "" {
		b.WriteString("\n    # 面板探活直连实例端口，不经过 upstream，避免被权重分流。\n")
		fmt.Fprintf(&b, "    location = /__panel_health_stable { proxy_pass http://127.0.0.1:%d%s; access_log off; }\n",
			u.StablePort, u.HealthPath)
		fmt.Fprintf(&b, "    location = /__panel_health_canary { proxy_pass http://127.0.0.1:%d%s; access_log off; }\n",
			u.CanaryPort, u.HealthPath)
	}

	b.WriteString("}\n")
	return b.String()
}

func serverLine(port, weight int, comment string) string {
	if weight <= 0 {
		// `down` rather than omitting the line: nginx has no weight=0, and a
		// removed line loses the reader's sense of which port is which slot.
		return fmt.Sprintf("    server 127.0.0.1:%d down;  # %s (0%%)\n", port, comment)
	}
	return fmt.Sprintf("    server 127.0.0.1:%d weight=%d max_fails=3 fail_timeout=10s;  # %s (%d%%)\n",
		port, weight, comment, weight)
}

// ConnectionUpgradeSnippet is the map that the generated server blocks rely on
// for WebSocket support. It has to live at http{} scope, so the panel writes it
// once into its own file rather than repeating it per app.
const ConnectionUpgradeSnippet = `# 由控制面板生成：WebSocket 升级所需的 $connection_upgrade 变量。
# 若你的 nginx.conf 中已有同名 map，请删除本文件。
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}
`

func (m *Manager) SharedSnippetPath() string {
	return filepath.Join(m.cfg.CanaryDir, "panel-shared.conf")
}

// EnsureSharedSnippet writes the shared map if it is not already present.
// Called before the first app config is installed.
func (m *Manager) EnsureSharedSnippet(ctx context.Context, actor string) error {
	path := m.SharedSnippetPath()
	if existing, err := m.ReadFile(path); err == nil && strings.Contains(existing, "connection_upgrade") {
		return nil
	}
	_, err := m.WriteFile(ctx, path, ConnectionUpgradeSnippet, actor, "写入面板共享片段", false)
	return err
}

func sanitizeName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + 32)
		case r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		return "app"
	}
	return out
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
