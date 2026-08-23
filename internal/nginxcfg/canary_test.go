package nginxcfg

import (
	"regexp"
	"strings"
	"testing"
)

func baseUpstream() AppUpstream {
	return AppUpstream{
		AppName:      "demo-api",
		UpstreamName: "demo-api_backend",
		StablePort:   19000,
		CanaryPort:   19001,
		CanaryWeight: 25,
		Domain:       "demo.example.com",
		HealthPath:   "/healthz",
	}
}

// nginx variable names are [A-Za-z0-9_] only. An app named "demo-api" that
// produced `$demo-api_pool` would parse as the variable `$demo` followed by the
// literal text `-api_pool` — nginx -t passes, and every request goes to an
// upstream that does not exist.
func TestRenderAppConfigVariableNamesHaveNoHyphen(t *testing.T) {
	u := baseUpstream()
	u.CanaryHeader = "X-Canary"

	out := RenderAppConfig(u)

	varRE := regexp.MustCompile(`\$[A-Za-z_][A-Za-z0-9_]*`)
	for _, match := range regexp.MustCompile(`\$[^\s;{}]+`).FindAllString(out, -1) {
		if varRE.FindString(match) != match {
			t.Errorf("变量名含有非法字符: %q\n%s", match, out)
		}
	}

	if !strings.Contains(out, "map $http_x_canary $demo_api_pool {") {
		t.Errorf("未生成预期的 map 指令:\n%s", out)
	}
	if !strings.Contains(out, "proxy_pass http://$demo_api_pool;") {
		t.Errorf("proxy_pass 未使用 map 变量:\n%s", out)
	}
}

// nginx rejects `weight=0`. A slot with no share must be marked `down` instead,
// or the config fails to load and takes the site with it.
func TestRenderAppConfigNeverEmitsZeroWeight(t *testing.T) {
	for _, weight := range []int{0, 1, 50, 99, 100} {
		u := baseUpstream()
		u.CanaryWeight = weight
		out := RenderAppConfig(u)

		if strings.Contains(out, "weight=0") {
			t.Errorf("weight=%d 生成了非法的 weight=0:\n%s", weight, out)
		}

		switch weight {
		case 0:
			if !strings.Contains(out, "server 127.0.0.1:19001 down;") {
				t.Errorf("0%% 时灰度节点应标记 down:\n%s", out)
			}
			if !strings.Contains(out, "server 127.0.0.1:19000 weight=100") {
				t.Errorf("0%% 时稳定节点应为 weight=100:\n%s", out)
			}
		case 100:
			if !strings.Contains(out, "server 127.0.0.1:19000 down;") {
				t.Errorf("100%% 时稳定节点应标记 down:\n%s", out)
			}
			if !strings.Contains(out, "server 127.0.0.1:19001 weight=100") {
				t.Errorf("100%% 时灰度节点应为 weight=100:\n%s", out)
			}
		}
	}
}

func TestRenderAppConfigClampsWeight(t *testing.T) {
	u := baseUpstream()
	u.CanaryWeight = 250
	if !strings.Contains(RenderAppConfig(u), "server 127.0.0.1:19001 weight=100") {
		t.Error("超出范围的权重应被夹到 100")
	}

	u.CanaryWeight = -5
	if !strings.Contains(RenderAppConfig(u), "server 127.0.0.1:19001 down;") {
		t.Error("负权重应被夹到 0")
	}
}

// Without a domain the panel must not invent a server block: the operator has
// their own, and a second one listening on :80 for the same name would either
// be ignored or produce a conflicting-server_name warning.
func TestRenderAppConfigWithoutDomainEmitsUpstreamOnly(t *testing.T) {
	u := baseUpstream()
	u.Domain = ""
	out := RenderAppConfig(u)

	if strings.Contains(out, "server {") {
		t.Errorf("未配置域名时不应生成 server 块:\n%s", out)
	}
	if !strings.Contains(out, "upstream demo-api_backend {") {
		t.Errorf("应生成 upstream:\n%s", out)
	}
	if !strings.Contains(out, "proxy_pass http://demo-api_backend;") {
		t.Errorf("应在注释里给出用法提示:\n%s", out)
	}
}

// Without a canary header there is no map, so proxy_pass must name the upstream
// directly rather than a variable that was never defined.
func TestRenderAppConfigWithoutHeaderUsesDirectUpstream(t *testing.T) {
	out := RenderAppConfig(baseUpstream())

	if strings.Contains(out, "map ") {
		t.Errorf("未配置灰度请求头时不应生成 map:\n%s", out)
	}
	if !strings.Contains(out, "proxy_pass http://demo-api_backend;") {
		t.Errorf("应直接 proxy_pass 到 upstream:\n%s", out)
	}
}

func TestSanitizeName(t *testing.T) {
	cases := map[string]string{
		"demo-api": "demo-api",
		"Demo_API": "demo_api",
		"my app!":  "my_app_",
		"":         "app",
		"订单服务":     "____",
	}
	for input, want := range cases {
		if got := sanitizeName(input); got != want {
			t.Errorf("sanitizeName(%q) = %q, 期望 %q", input, got, want)
		}
	}
}
