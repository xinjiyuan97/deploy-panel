package nginxcfg

import (
	"strings"
	"testing"
)

const sampleConf = `# 站点配置
upstream api_backend {
    server 127.0.0.1:8080 weight=3;
    server 127.0.0.1:8081 down;
    keepalive 32;
}

server {
    listen 443 ssl;
    server_name api.example.com www.api.example.com;
    ssl_certificate /etc/ssl/api.pem;

    location / {
        proxy_pass http://api_backend;
        proxy_set_header Host $host;
    }

    location = /health {
        return 200 "ok";
    }
}
`

func TestParseProducesTree(t *testing.T) {
	res := Parse(sampleConf)
	if res.Error != "" {
		t.Fatalf("解析失败: %s", res.Error)
	}
	if len(res.Nodes) != 2 {
		t.Fatalf("期望 2 个顶层节点，实际 %d", len(res.Nodes))
	}

	upstream := res.Nodes[0]
	if upstream.Name != "upstream" || !upstream.HasBlock {
		t.Fatalf("第一个节点应为 upstream 块，实际 %+v", upstream)
	}
	if len(upstream.Params) != 1 || upstream.Params[0] != "api_backend" {
		t.Fatalf("upstream 名称解析错误: %+v", upstream.Params)
	}
	if len(upstream.Block) != 3 {
		t.Fatalf("upstream 内应有 3 条指令，实际 %d", len(upstream.Block))
	}

	server := res.Nodes[1]
	locations := 0
	for _, child := range server.Block {
		if child.Name == "location" {
			locations++
		}
	}
	if locations != 2 {
		t.Fatalf("server 内应有 2 个 location，实际 %d", locations)
	}
}

// The round trip has to survive a re-parse: the form editor renders the tree
// and hands the text straight to nginx, so a renderer that loses a brace or a
// semicolon breaks the config with no warning.
func TestRenderRoundTrip(t *testing.T) {
	first := Parse(sampleConf)
	if first.Error != "" {
		t.Fatalf("解析失败: %s", first.Error)
	}

	rendered := Render(first.Nodes)
	second := Parse(rendered)
	if second.Error != "" {
		t.Fatalf("重新解析渲染结果失败: %s\n---\n%s", second.Error, rendered)
	}

	if len(second.Nodes) != len(first.Nodes) {
		t.Fatalf("节点数不一致: %d -> %d\n%s", len(first.Nodes), len(second.Nodes), rendered)
	}

	// Directives without a block must keep their semicolon, and blocks their braces.
	for _, want := range []string{
		"upstream api_backend {",
		"server 127.0.0.1:8080 weight=3;",
		"listen 443 ssl;",
		"location = /health {",
		`return 200 "ok";`,
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("渲染结果缺少 %q:\n%s", want, rendered)
		}
	}
}

// gonginx's Upstream wrapper keeps `server` lines in a separate slice and
// returns them after everything else. Without a fix, opening a file in the form
// editor and saving it reorders directives the operator never touched.
func TestParsePreservesDirectiveOrderInUpstream(t *testing.T) {
	const conf = `upstream api {
    server 127.0.0.1:8080 weight=3;
    keepalive 32;
    server 127.0.0.1:8081;
    least_conn;
}
`
	res := Parse(conf)
	if res.Error != "" {
		t.Fatalf("解析失败: %s", res.Error)
	}

	got := make([]string, 0, 4)
	for _, child := range res.Nodes[0].Block {
		got = append(got, strings.Join(append([]string{child.Name}, child.Params...), " "))
	}
	want := []string{
		"server 127.0.0.1:8080 weight=3",
		"keepalive 32",
		"server 127.0.0.1:8081",
		"least_conn",
	}
	if strings.Join(got, " | ") != strings.Join(want, " | ") {
		t.Errorf("指令顺序被改变:\n实际 %v\n期望 %v", got, want)
	}

	// And the rendered file must match too, since that is what gets written.
	rendered := Render(res.Nodes)
	serverIdx := strings.Index(rendered, "server 127.0.0.1:8080")
	keepaliveIdx := strings.Index(rendered, "keepalive 32")
	if serverIdx < 0 || keepaliveIdx < 0 || serverIdx > keepaliveIdx {
		t.Errorf("渲染结果顺序不正确:\n%s", rendered)
	}
}

func TestParsePreservesOrderInServerBlock(t *testing.T) {
	const conf = `server {
    listen 80;
    location /a { return 200; }
    server_name example.com;
    location /b { return 200; }
    root /var/www;
}
`
	res := Parse(conf)
	if res.Error != "" {
		t.Fatalf("解析失败: %s", res.Error)
	}

	var names []string
	for _, child := range res.Nodes[0].Block {
		names = append(names, child.Name)
	}
	want := "listen,location,server_name,location,root"
	if strings.Join(names, ",") != want {
		t.Errorf("server 块内顺序被改变: %v", names)
	}
}

// An empty block is `location / {}`, not `location /;` — dropping the braces
// changes what the directive means.
func TestRenderKeepsEmptyBlocks(t *testing.T) {
	nodes := []Node{{Name: "location", Params: []string{"/"}, HasBlock: true}}
	out := Render(nodes)
	if !strings.Contains(out, "location / {") || !strings.Contains(out, "}") {
		t.Fatalf("空块应保留花括号:\n%s", out)
	}
	if strings.Contains(out, "location / ;") {
		t.Fatalf("空块不应渲染成普通指令:\n%s", out)
	}
}

func TestRenderPreservesComments(t *testing.T) {
	nodes := []Node{{
		Name:     "listen",
		Params:   []string{"80"},
		Comments: []string{"仅内网访问"},
	}}
	out := Render(nodes)
	if !strings.Contains(out, "# 仅内网访问") {
		t.Fatalf("注释应被保留:\n%s", out)
	}
}

// Unknown directives come from third-party modules. Refusing to parse a file
// because of one would make the visual editor useless on the servers that need
// it most.
func TestParseAcceptsUnknownDirectives(t *testing.T) {
	res := Parse("server {\n    more_set_headers \"Server: hidden\";\n    brotli on;\n}\n")
	if res.Error != "" {
		t.Fatalf("不认识的指令不应导致解析失败: %s", res.Error)
	}
	if len(res.Nodes) != 1 || len(res.Nodes[0].Block) != 2 {
		t.Fatalf("未知指令应被保留: %+v", res.Nodes)
	}
}

func TestSummarize(t *testing.T) {
	s := Summarize(sampleConf)

	if len(s.Upstreams) != 1 || s.Upstreams[0] != "api_backend" {
		t.Errorf("upstream 摘要错误: %+v", s.Upstreams)
	}
	if len(s.Servers) != 1 {
		t.Fatalf("期望 1 个 server 摘要，实际 %d", len(s.Servers))
	}

	srv := s.Servers[0]
	if !srv.SSL {
		t.Error("listen 443 ssl 应被识别为 SSL")
	}
	if len(srv.ServerName) != 2 {
		t.Errorf("server_name 应有 2 个: %+v", srv.ServerName)
	}
	if len(srv.Locations) != 2 {
		t.Errorf("location 应有 2 个: %+v", srv.Locations)
	}
}

// `server 127.0.0.1:8080;` inside an upstream shares its name with a virtual
// host block. Counting it as a server would report phantom sites.
func TestSummarizeIgnoresUpstreamServerLines(t *testing.T) {
	s := Summarize("upstream a {\n  server 127.0.0.1:1;\n  server 127.0.0.1:2;\n}\n")
	if len(s.Servers) != 0 {
		t.Fatalf("upstream 内的 server 行不应计入 server 块: %+v", s.Servers)
	}
}

func TestValidateRejectsStructuralBreakage(t *testing.T) {
	if err := Validate([]Node{{Name: "  "}}); err == nil {
		t.Error("空指令名应被拒绝")
	}
	if err := Validate([]Node{{Name: "listen", Params: []string{"80; } evil {"}}}); err == nil {
		t.Error("参数中的花括号/分号应被拒绝")
	}
	if err := Validate([]Node{{Name: "listen", Params: []string{"80"}}}); err != nil {
		t.Errorf("正常指令不应被拒绝: %v", err)
	}
}
