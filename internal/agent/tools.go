package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/xinjiyuan97/deployment/internal/deploy"
	"github.com/xinjiyuan97/deployment/internal/nginxcfg"
	"github.com/xinjiyuan97/deployment/internal/scheduler"
	"github.com/xinjiyuan97/deployment/internal/store"
)

// Risk classifies what a tool can do, which decides whether it runs
// automatically, requires the write switch, or requires an explicit click.
type Risk int

const (
	// RiskRead observes state only. Always allowed.
	RiskRead Risk = iota
	// RiskWrite changes服务 or config. Gated by Settings.AllowWrite.
	RiskWrite
	// RiskShell runs arbitrary commands. Gated by Settings.AllowShell *and*
	// requires the operator to click through a confirmation card every time.
	RiskShell
)

type Tool struct {
	Spec ToolSpec
	Risk Risk
	// Summarize renders the one-line description shown on the confirmation card.
	Summarize func(args map[string]any) string
	Run       func(ctx context.Context, tb *Toolbox, args map[string]any) (any, error)
}

// Toolbox wires the tools to the rest of the panel.
type Toolbox struct {
	Store     *store.Store
	Deploy    *deploy.Service
	Nginx     *nginxcfg.Manager
	Scheduler *scheduler.Scheduler
	Shell     string
	Actor     string
	Settings  Settings
}

// Allowed reports whether the current settings permit a given risk level.
func (tb *Toolbox) Allowed(r Risk) bool {
	switch r {
	case RiskRead:
		return true
	case RiskWrite:
		return tb.Settings.AllowWrite
	case RiskShell:
		return tb.Settings.AllowShell
	}
	return false
}

// Registry returns every tool, in a stable order so the prompt prefix stays
// byte-identical across requests and prompt caching can actually hit.
func Registry() []Tool {
	tools := []Tool{
		{
			Spec: ToolSpec{
				Name:        "list_apps",
				Description: "列出面板管理的所有应用，含蓝绿槽位端口、当前稳定槽位、灰度权重、各槽位运行状态与版本。排查任何和服务相关的问题都应该先调用它。",
				Parameters:  object(nil, nil),
			},
			Risk: RiskRead,
			Run: func(ctx context.Context, tb *Toolbox, _ map[string]any) (any, error) {
				apps, err := tb.Store.ListApps(ctx)
				if err != nil {
					return nil, err
				}
				out := make([]map[string]any, 0, len(apps))
				for i := range apps {
					view, err := tb.Deploy.View(ctx, &apps[i], true)
					if err != nil {
						return nil, err
					}
					out = append(out, summarizeApp(view))
				}
				return map[string]any{"apps": out}, nil
			},
		},
		{
			Spec: ToolSpec{
				Name:        "get_app",
				Description: "查看单个应用的详细信息：两个槽位的 systemd 状态、内存、重启次数、健康探测结果、已上传的版本列表。",
				Parameters: object(map[string]any{
					"name": prop("string", "应用名"),
				}, []string{"name"}),
			},
			Risk: RiskRead,
			Run: func(ctx context.Context, tb *Toolbox, args map[string]any) (any, error) {
				app, err := tb.appByName(ctx, str(args, "name"))
				if err != nil {
					return nil, err
				}
				view, err := tb.Deploy.View(ctx, app, true)
				if err != nil {
					return nil, err
				}
				return view, nil
			},
		},
		{
			Spec: ToolSpec{
				Name:        "service_logs",
				Description: "读取某个应用某个槽位的 journald 日志。服务起不来、502、健康检查失败时用它看原因。",
				Parameters: object(map[string]any{
					"name":  prop("string", "应用名"),
					"slot":  enumProp("槽位，blue 或 green；不填则取当前稳定槽位", "blue", "green"),
					"lines": prop("integer", "返回的行数，默认 200，最多 2000"),
				}, []string{"name"}),
			},
			Risk: RiskRead,
			Run: func(ctx context.Context, tb *Toolbox, args map[string]any) (any, error) {
				app, err := tb.appByName(ctx, str(args, "name"))
				if err != nil {
					return nil, err
				}
				slot := str(args, "slot")
				if slot == "" {
					slot = app.ActiveSlot
				}
				lines := num(args, "lines", 200)
				out, err := tb.Deploy.Logs(ctx, app, slot, lines)
				if err != nil && out == "" {
					return nil, err
				}
				return map[string]any{"slot": slot, "logs": out}, nil
			},
		},
		{
			Spec: ToolSpec{
				Name:        "nginx_list_files",
				Description: "列出面板可管理的 nginx 配置文件，附带每个文件里的 server_name / listen / upstream 摘要。",
				Parameters:  object(nil, nil),
			},
			Risk: RiskRead,
			Run: func(_ context.Context, tb *Toolbox, _ map[string]any) (any, error) {
				files, err := tb.Nginx.List()
				if err != nil {
					return nil, err
				}
				out := make([]map[string]any, 0, len(files))
				for _, f := range files {
					entry := map[string]any{"path": f.Path, "size": f.Size, "managed": f.Managed}
					if content, err := tb.Nginx.ReadFile(f.Path); err == nil {
						entry["summary"] = nginxcfg.Summarize(content)
					}
					out = append(out, entry)
				}
				return map[string]any{"files": out}, nil
			},
		},
		{
			Spec: ToolSpec{
				Name:        "nginx_read_file",
				Description: "读取一个 nginx 配置文件的完整内容。",
				Parameters: object(map[string]any{
					"path": prop("string", "配置文件绝对路径，必须在面板管理的目录内"),
				}, []string{"path"}),
			},
			Risk: RiskRead,
			Run: func(_ context.Context, tb *Toolbox, args map[string]any) (any, error) {
				content, err := tb.Nginx.ReadFile(str(args, "path"))
				if err != nil {
					return nil, err
				}
				return map[string]any{"path": str(args, "path"), "content": content}, nil
			},
		},
		{
			Spec: ToolSpec{
				Name:        "nginx_test",
				Description: "运行 nginx -t 校验当前磁盘上的配置。任何修改配置的操作之后都值得再跑一次。",
				Parameters:  object(nil, nil),
			},
			Risk: RiskRead,
			Run: func(ctx context.Context, tb *Toolbox, _ map[string]any) (any, error) {
				out, err := tb.Nginx.Test(ctx)
				return map[string]any{"ok": err == nil, "output": out}, nil
			},
		},
		{
			Spec: ToolSpec{
				Name:        "list_cron_jobs",
				Description: "列出所有定时任务及其最近一次执行结果。",
				Parameters:  object(nil, nil),
			},
			Risk: RiskRead,
			Run: func(ctx context.Context, tb *Toolbox, _ map[string]any) (any, error) {
				jobs, err := tb.Store.ListCronJobs(ctx)
				if err != nil {
					return nil, err
				}
				for i := range jobs {
					jobs[i].NextRun = tb.Scheduler.NextRun(&jobs[i])
					// The full output of the last run is usually a wall of text the
					// model does not need; the status and exit code are the signal.
					if jobs[i].LastRun != nil {
						jobs[i].LastRun.Output = truncate(jobs[i].LastRun.Output, 1000)
					}
				}
				return map[string]any{"jobs": jobs}, nil
			},
		},
		{
			Spec: ToolSpec{
				Name:        "recent_audit_log",
				Description: "查看面板最近的操作审计记录：谁在什么时候做了什么。排查“刚才是不是有人改过配置”时用。",
				Parameters: object(map[string]any{
					"limit": prop("integer", "返回条数，默认 30"),
				}, nil),
			},
			Risk: RiskRead,
			Run: func(ctx context.Context, tb *Toolbox, args map[string]any) (any, error) {
				entries, err := tb.Store.ListAudit(ctx, num(args, "limit", 30))
				if err != nil {
					return nil, err
				}
				return map[string]any{"entries": entries}, nil
			},
		},

		// ------------------------------------------------------------ write

		{
			Spec: ToolSpec{
				Name:        "set_canary_weight",
				Description: "调整某个应用的灰度权重（0-100，表示打到灰度槽位的流量百分比）。只改 nginx upstream 权重并 reload，不重启任何进程。",
				Parameters: object(map[string]any{
					"name":   prop("string", "应用名"),
					"weight": prop("integer", "灰度流量百分比，0 表示全部走稳定槽位"),
				}, []string{"name", "weight"}),
			},
			Risk: RiskWrite,
			Summarize: func(args map[string]any) string {
				return fmt.Sprintf("将 %s 的灰度权重调整为 %d%%", str(args, "name"), num(args, "weight", 0))
			},
			Run: func(ctx context.Context, tb *Toolbox, args map[string]any) (any, error) {
				app, err := tb.appByName(ctx, str(args, "name"))
				if err != nil {
					return nil, err
				}
				weight := num(args, "weight", 0)
				if err := tb.Deploy.SetCanaryWeight(ctx, app, weight, tb.Actor+" (agent)"); err != nil {
					return nil, err
				}
				return map[string]any{"ok": true, "app": app.Name, "canary_weight": weight,
					"canary_slot": app.IdleSlot(), "stable_slot": app.ActiveSlot}, nil
			},
		},
		{
			Spec: ToolSpec{
				Name:        "rollback_app",
				Description: "紧急回滚：把某个应用的灰度权重直接降到 0，全部流量回到稳定槽位。一次 reload 生效，不重启进程。",
				Parameters: object(map[string]any{
					"name": prop("string", "应用名"),
				}, []string{"name"}),
			},
			Risk: RiskWrite,
			Summarize: func(args map[string]any) string {
				return fmt.Sprintf("回滚 %s：灰度权重降到 0", str(args, "name"))
			},
			Run: func(ctx context.Context, tb *Toolbox, args map[string]any) (any, error) {
				app, err := tb.appByName(ctx, str(args, "name"))
				if err != nil {
					return nil, err
				}
				if err := tb.Deploy.Rollback(ctx, app, tb.Actor+" (agent)"); err != nil {
					return nil, err
				}
				return map[string]any{"ok": true, "app": app.Name, "canary_weight": 0}, nil
			},
		},
		{
			Spec: ToolSpec{
				Name:        "promote_app",
				Description: "把灰度槽位提升为新的稳定槽位，并将权重重置为 0。提升之后旧的稳定槽位成为下一次部署的目标。",
				Parameters: object(map[string]any{
					"name": prop("string", "应用名"),
				}, []string{"name"}),
			},
			Risk: RiskWrite,
			Summarize: func(args map[string]any) string {
				return fmt.Sprintf("将 %s 的灰度槽位提升为稳定槽位", str(args, "name"))
			},
			Run: func(ctx context.Context, tb *Toolbox, args map[string]any) (any, error) {
				app, err := tb.appByName(ctx, str(args, "name"))
				if err != nil {
					return nil, err
				}
				if err := tb.Deploy.Promote(ctx, app, tb.Actor+" (agent)"); err != nil {
					return nil, err
				}
				return map[string]any{"ok": true, "app": app.Name, "active_slot": app.ActiveSlot}, nil
			},
		},
		{
			Spec: ToolSpec{
				Name:        "restart_service",
				Description: "重启某个应用某个槽位的 systemd 服务。",
				Parameters: object(map[string]any{
					"name":   prop("string", "应用名"),
					"slot":   enumProp("槽位", "blue", "green"),
					"action": enumProp("操作，默认 restart", "start", "stop", "restart"),
				}, []string{"name", "slot"}),
			},
			Risk: RiskWrite,
			Summarize: func(args map[string]any) string {
				action := str(args, "action")
				if action == "" {
					action = "restart"
				}
				return fmt.Sprintf("对 %s 的 %s 槽位执行 %s", str(args, "name"), str(args, "slot"), action)
			},
			Run: func(ctx context.Context, tb *Toolbox, args map[string]any) (any, error) {
				app, err := tb.appByName(ctx, str(args, "name"))
				if err != nil {
					return nil, err
				}
				action := str(args, "action")
				if action == "" {
					action = "restart"
				}
				out, err := tb.Deploy.Control(ctx, app, str(args, "slot"), action, tb.Actor+" (agent)")
				if err != nil {
					return nil, fmt.Errorf("%w: %s", err, out)
				}
				return map[string]any{"ok": true, "output": out}, nil
			},
		},
		{
			Spec: ToolSpec{
				Name:        "nginx_write_file",
				Description: "写入一个 nginx 配置文件。面板会先备份原内容，写入后自动跑 nginx -t，校验不通过则回滚并返回错误。不要用它去改 panel-*.conf，那些文件由面板自动生成。",
				Parameters: object(map[string]any{
					"path":    prop("string", "配置文件绝对路径"),
					"content": prop("string", "完整的新内容，不是补丁"),
					"reload":  prop("boolean", "校验通过后是否 reload，默认 true"),
				}, []string{"path", "content"}),
			},
			Risk: RiskWrite,
			Summarize: func(args map[string]any) string {
				return fmt.Sprintf("覆盖写入 %s（%d 字节）", str(args, "path"), len(str(args, "content")))
			},
			Run: func(ctx context.Context, tb *Toolbox, args map[string]any) (any, error) {
				reload := true
				if v, ok := args["reload"].(bool); ok {
					reload = v
				}
				res, err := tb.Nginx.WriteFile(ctx, str(args, "path"), str(args, "content"),
					tb.Actor+" (agent)", "agent 修改", reload)
				if err != nil {
					return nil, err
				}
				return res, nil
			},
		},
		{
			Spec: ToolSpec{
				Name:        "nginx_reload",
				Description: "重新加载 nginx 配置（nginx -s reload）。",
				Parameters:  object(nil, nil),
			},
			Risk:      RiskWrite,
			Summarize: func(map[string]any) string { return "执行 nginx -s reload" },
			Run: func(ctx context.Context, tb *Toolbox, _ map[string]any) (any, error) {
				out, err := tb.Nginx.Reload(ctx)
				if err != nil {
					return nil, fmt.Errorf("%w: %s", err, out)
				}
				return map[string]any{"ok": true, "output": out}, nil
			},
		},
		{
			Spec: ToolSpec{
				Name:        "run_cron_job",
				Description: "立即触发一个定时任务，并等待它执行完成后返回输出。",
				Parameters: object(map[string]any{
					"name": prop("string", "任务名"),
				}, []string{"name"}),
			},
			Risk: RiskWrite,
			Summarize: func(args map[string]any) string {
				return fmt.Sprintf("立即执行定时任务 %s", str(args, "name"))
			},
			Run: func(ctx context.Context, tb *Toolbox, args map[string]any) (any, error) {
				jobs, err := tb.Store.ListCronJobs(ctx)
				if err != nil {
					return nil, err
				}
				name := str(args, "name")
				for i := range jobs {
					if jobs[i].Name == name {
						run, err := tb.Scheduler.RunNow(ctx, &jobs[i], tb.Actor+" (agent)")
						if err != nil {
							return nil, err
						}
						return run, nil
					}
				}
				return nil, fmt.Errorf("没有名为 %q 的定时任务", name)
			},
		},

		// ------------------------------------------------------------ shell

		{
			Spec: ToolSpec{
				Name: "run_command",
				Description: "在服务器上执行一条 shell 命令并返回输出。这是最高风险的工具：每次调用都需要操作者在界面上点击确认。" +
					"优先使用其他更具体的工具，只有在它们都做不到时才用它。命令会在 60 秒后超时。",
				Parameters: object(map[string]any{
					"command": prop("string", "要执行的完整命令"),
					"workdir": prop("string", "工作目录，可选"),
					"reason":  prop("string", "为什么需要执行这条命令，会展示给操作者看"),
				}, []string{"command", "reason"}),
			},
			Risk: RiskShell,
			Summarize: func(args map[string]any) string {
				return str(args, "reason")
			},
			Run: func(ctx context.Context, tb *Toolbox, args map[string]any) (any, error) {
				command := str(args, "command")
				if strings.TrimSpace(command) == "" {
					return nil, fmt.Errorf("命令为空")
				}
				runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
				defer cancel()

				cmd := exec.CommandContext(runCtx, tb.Shell, "-c", command)
				if wd := str(args, "workdir"); wd != "" {
					cmd.Dir = wd
				}
				out, err := cmd.CombinedOutput()
				result := map[string]any{
					"command":   command,
					"output":    truncate(string(out), 16000),
					"exit_code": cmd.ProcessState.ExitCode(),
				}
				tb.Store.Audit(ctx, store.AuditEntry{
					Actor: tb.Actor + " (agent)", Action: "agent.run_command", Target: command,
					OK: err == nil, Detail: truncate(string(out), 2000),
				})
				if runCtx.Err() != nil {
					result["error"] = "命令超时（60 秒）"
				} else if err != nil {
					result["error"] = err.Error()
				}
				return result, nil
			},
		},
	}

	sort.SliceStable(tools, func(i, j int) bool { return tools[i].Spec.Name < tools[j].Spec.Name })
	return tools
}

func (tb *Toolbox) appByName(ctx context.Context, name string) (*store.App, error) {
	app, err := tb.Store.AppByName(ctx, strings.TrimSpace(name))
	if err != nil {
		return nil, fmt.Errorf("没有名为 %q 的应用", name)
	}
	return app, nil
}

// summarizeApp trims the full view down to what a model needs, which is roughly
// a tenth of the bytes. Feeding it the whole struct wastes context on things
// like release SHA256 that no question will ever hinge on.
func summarizeApp(v *deploy.AppView) map[string]any {
	slots := make([]map[string]any, 0, len(v.Slots))
	for _, s := range v.Slots {
		entry := map[string]any{
			"slot":     s.Slot,
			"port":     s.Port,
			"stable":   s.IsActive,
			"weight":   s.Weight,
			"state":    s.Unit.ActiveState + "/" + s.Unit.SubState,
			"restarts": s.Unit.NRestarts,
		}
		if s.Release != nil {
			entry["version"] = s.Release.Version
		}
		if s.Healthy != nil {
			entry["healthy"] = *s.Healthy
			entry["health_msg"] = s.HealthMsg
		}
		slots = append(slots, entry)
	}
	return map[string]any{
		"name":          v.App.Name,
		"description":   v.App.Description,
		"domain":        v.App.Domain,
		"upstream":      v.App.UpstreamName,
		"stable_slot":   v.App.ActiveSlot,
		"canary_slot":   v.App.IdleSlot(),
		"canary_weight": v.App.CanaryWeight,
		"health_path":   v.App.HealthPath,
		"manage_nginx":  v.App.ManageNginx,
		"slots":         slots,
		"release_count": len(v.Releases),
	}
}

// ---------------------------------------------------------------- schema helpers

func object(props map[string]any, required []string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	schema := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func prop(kind, description string) map[string]any {
	return map[string]any{"type": kind, "description": description}
}

func enumProp(description string, values ...string) map[string]any {
	return map[string]any{"type": "string", "description": description, "enum": values}
}

// ---------------------------------------------------------------- arg helpers

func str(args map[string]any, key string) string {
	v, _ := args[key].(string)
	return strings.TrimSpace(v)
}

func num(args map[string]any, key string, def int) int {
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	case string:
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil {
			return n
		}
	}
	return def
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + fmt.Sprintf("\n…（已截断，共 %d 字节）", len(s))
}
