package deploy

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xinjiyuan97/deployment/internal/config"
	"github.com/xinjiyuan97/deployment/internal/nginxcfg"
	"github.com/xinjiyuan97/deployment/internal/store"
)

type testZIPFile struct {
	name    string
	content string
	mode    os.FileMode
}

func makeTestZIP(t *testing.T, files ...testZIPFile) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, file := range files {
		header := &zip.FileHeader{Name: file.name, Method: zip.Deflate}
		if file.mode != 0 {
			header.SetMode(file.mode)
		}
		part, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte(file.content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func newTestService(t *testing.T) (*Service, *store.Store, string) {
	t.Helper()

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	confDir := filepath.Join(dir, "conf.d")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatal(err)
	}

	nginxMgr := nginxcfg.New(config.NginxConfig{
		Bin:         "/usr/bin/true",
		ManagedDirs: []string{confDir},
		CanaryDir:   confDir,
		// /usr/bin/true stands in for nginx, so the write path can run on a
		// machine with no nginx installed.
		TestCmd:   []string{"/usr/bin/true"},
		ReloadCmd: []string{"/usr/bin/true"},
	}, db)

	svc := New(config.DeployConfig{
		Root:           filepath.Join(dir, "apps"),
		SystemdDir:     filepath.Join(dir, "systemd"),
		SystemctlBin:   "/usr/bin/true",
		JournalctlBin:  "/bin/echo",
		MaxUploadBytes: 1 << 20,
		PortRangeStart: 19700,
		PortRangeEnd:   19800,
	}, db, nginxMgr)

	return svc, db, dir
}

func mustCreateApp(t *testing.T, svc *Service, name string) *store.App {
	t.Helper()
	app, err := svc.CreateApp(context.Background(), CreateAppInput{
		Name:        name,
		HealthPath:  "/healthz",
		PortEnv:     "PORT",
		Env:         "LOG_LEVEL=info",
		ManageNginx: true,
		Domain:      "example.test",
	}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func TestCreateAppAllocatesDistinctPorts(t *testing.T) {
	svc, _, _ := newTestService(t)

	a := mustCreateApp(t, svc, "app-one")
	b := mustCreateApp(t, svc, "app-two")

	if a.BluePort == a.GreenPort {
		t.Error("同一应用的两个槽位不能共用端口")
	}
	for _, port := range []int{a.BluePort, a.GreenPort, b.BluePort, b.GreenPort} {
		if port < 19700 || port > 19800 {
			t.Errorf("端口 %d 超出配置的范围", port)
		}
	}
	// A second app must not be handed a port the first one already holds.
	used := map[int]bool{a.BluePort: true, a.GreenPort: true}
	if used[b.BluePort] || used[b.GreenPort] {
		t.Errorf("端口分配冲突: %+v vs %d/%d", used, b.BluePort, b.GreenPort)
	}
}

func TestCreateAppRejectsBadNames(t *testing.T) {
	svc, _, _ := newTestService(t)

	for _, name := range []string{"", "A", "-leading", "has space", "9starts-with-digit", "订单"} {
		if _, err := svc.CreateApp(context.Background(), CreateAppInput{Name: name}, "tester"); err == nil {
			t.Errorf("应用名 %q 应被拒绝", name)
		}
	}
}

func TestCreateAppRejectsDuplicate(t *testing.T) {
	svc, _, _ := newTestService(t)
	mustCreateApp(t, svc, "dup")

	if _, err := svc.CreateApp(context.Background(), CreateAppInput{Name: "dup"}, "tester"); err == nil {
		t.Error("重名应用应被拒绝")
	}
}

func TestSaveReleaseHashesAndRejectsDuplicateVersion(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	app := mustCreateApp(t, svc, "demo")

	release, err := svc.SaveRelease(ctx, app, "v1", "server", "首个版本", "tester",
		strings.NewReader("#!/bin/sh\necho hi\n"))
	if err != nil {
		t.Fatal(err)
	}

	if release.SHA256 == "" || len(release.SHA256) != 64 {
		t.Errorf("应记录 sha256: %q", release.SHA256)
	}
	info, err := os.Stat(release.Path)
	if err != nil {
		t.Fatalf("二进制未落盘: %v", err)
	}
	// The file is about to become an ExecStart target; without the exec bit
	// systemd fails with a 203/EXEC that reads like a missing file.
	if info.Mode().Perm()&0o111 == 0 {
		t.Errorf("上传的文件应可执行，实际权限 %v", info.Mode().Perm())
	}

	if _, err := svc.SaveRelease(ctx, app, "v1", "server", "", "tester",
		strings.NewReader("x")); err == nil {
		t.Error("重复版本号应被拒绝")
	}
}

func TestSaveReleaseRejectsEmptyUpload(t *testing.T) {
	svc, _, _ := newTestService(t)
	app := mustCreateApp(t, svc, "demo")

	if _, err := svc.SaveRelease(context.Background(), app, "v1", "server", "", "tester",
		strings.NewReader("")); err == nil {
		t.Error("空文件应被拒绝")
	}
}

func TestSaveReleaseExtractsZIPAndUsesRequestedEntrypoint(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	app := mustCreateApp(t, svc, "demo")
	archive := makeTestZIP(t,
		testZIPFile{name: "bin/server", content: "#!/bin/sh\necho ok\n", mode: 0o644},
		testZIPFile{name: "config/app.yml", content: "port: 8080\n", mode: 0o644},
	)

	release, err := svc.SaveReleaseWithEntrypoint(ctx, app, "v1", "bundle.zip", "bin/server", "ZIP 版本", "tester", bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	if release.Filename != "bundle.zip" {
		t.Errorf("应保留安装包文件名，实际 %q", release.Filename)
	}
	if !strings.HasSuffix(release.Path, filepath.Join("package", "bin", "server")) {
		t.Errorf("版本路径应指向解压后的入口文件，实际 %q", release.Path)
	}
	content, err := os.ReadFile(release.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "#!/bin/sh\necho ok\n" {
		t.Errorf("入口内容不正确: %q", content)
	}
	info, err := os.Stat(release.Path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Errorf("ZIP 入口文件应被设置为可执行: %v", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(filepath.Dir(release.Path)), "config", "app.yml")); err != nil {
		t.Errorf("ZIP 内的配套文件也应被解压: %v", err)
	}
}

func TestSaveReleaseInfersZIPEntrypointFromAppName(t *testing.T) {
	svc, _, _ := newTestService(t)
	app := mustCreateApp(t, svc, "demo")
	archive := makeTestZIP(t,
		testZIPFile{name: "demo", content: "binary", mode: 0o644},
		testZIPFile{name: "config.yml", content: "mode: prod", mode: 0o644},
	)

	release, err := svc.SaveRelease(context.Background(), app, "v1", "release.ZIP", "", "tester", bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(release.Path) != "demo" {
		t.Errorf("应优先选择与应用同名的根文件，实际 %s", release.Path)
	}
}

func TestSaveReleaseRejectsUnsafeZIPPaths(t *testing.T) {
	tests := []struct {
		name string
		path string
	}{
		{name: "parent traversal", path: "../../escape"},
		{name: "absolute path", path: "/tmp/escape"},
		{name: "windows traversal", path: `..\..\escape`},
		{name: "windows absolute path", path: `C:\escape.exe`},
	}

	for index, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			svc, _, _ := newTestService(t)
			app := mustCreateApp(t, svc, "demo")
			archive := makeTestZIP(t, testZIPFile{name: test.path, content: "bad", mode: 0o755})
			version := fmt.Sprintf("v%d", index)
			if _, err := svc.SaveRelease(context.Background(), app, version, "bundle.zip", "", "tester", bytes.NewReader(archive)); err == nil {
				t.Fatalf("危险路径 %q 应被拒绝", test.path)
			}
			if _, err := os.Stat(filepath.Join(svc.releasesDir(app.Name), version)); !os.IsNotExist(err) {
				t.Error("失败的 ZIP 上传应清理版本目录")
			}
		})
	}
}

func TestSaveReleaseRejectsZIPSymlinkAndAmbiguousEntrypoint(t *testing.T) {
	t.Run("symlink", func(t *testing.T) {
		svc, _, _ := newTestService(t)
		app := mustCreateApp(t, svc, "demo")
		archive := makeTestZIP(t, testZIPFile{name: "server", content: "/etc/passwd", mode: os.ModeSymlink | 0o777})
		if _, err := svc.SaveRelease(context.Background(), app, "v1", "bundle.zip", "", "tester", bytes.NewReader(archive)); err == nil {
			t.Fatal("ZIP 中的符号链接应被拒绝")
		}
	})

	t.Run("ambiguous", func(t *testing.T) {
		svc, _, _ := newTestService(t)
		app := mustCreateApp(t, svc, "demo")
		archive := makeTestZIP(t,
			testZIPFile{name: "server-a", content: "a", mode: 0o755},
			testZIPFile{name: "server-b", content: "b", mode: 0o755},
		)
		_, err := svc.SaveRelease(context.Background(), app, "v1", "bundle.zip", "", "tester", bytes.NewReader(archive))
		if err == nil || !strings.Contains(err.Error(), "入口") {
			t.Fatalf("多个可执行文件且未指定入口时应给出明确错误，实际 %v", err)
		}
	})
}

func TestSaveReleaseRejectsZIPBombByUncompressedSize(t *testing.T) {
	svc, _, _ := newTestService(t)
	svc.cfg.MaxUploadBytes = 1024
	app := mustCreateApp(t, svc, "demo")
	archive := makeTestZIP(t, testZIPFile{name: "demo", content: strings.Repeat("x", 5000), mode: 0o755})
	if int64(len(archive)) >= svc.cfg.MaxUploadBytes {
		t.Fatalf("测试 ZIP 应小于上传限制，实际 %d", len(archive))
	}
	if _, err := svc.SaveRelease(context.Background(), app, "v1", "bundle.zip", "", "tester", bytes.NewReader(archive)); err == nil {
		t.Fatal("解压尺寸超过限制的 ZIP 应被拒绝")
	}
}

func TestDeleteReleaseRemovesEntireZIPVersionDirectory(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	app := mustCreateApp(t, svc, "demo")
	archive := makeTestZIP(t,
		testZIPFile{name: "bin/server", content: "server", mode: 0o755},
		testZIPFile{name: "config/app.yml", content: "mode: prod", mode: 0o644},
	)
	release, err := svc.SaveReleaseWithEntrypoint(ctx, app, "v1", "bundle.zip", "bin/server", "", "tester", bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	versionDir := filepath.Join(svc.releasesDir(app.Name), release.Version)
	if err := svc.DeleteRelease(ctx, app, release, "tester"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(versionDir); !os.IsNotExist(err) {
		t.Errorf("删除 ZIP 版本后不应残留解压文件: %v", err)
	}
}

// A version directory left behind by a failed upload would block re-uploading
// the same version forever.
func TestSaveReleaseCleansUpOnOversizeUpload(t *testing.T) {
	svc, _, _ := newTestService(t)
	svc.cfg.MaxUploadBytes = 16
	app := mustCreateApp(t, svc, "demo")

	if _, err := svc.SaveRelease(context.Background(), app, "v1", "server", "", "tester",
		strings.NewReader(strings.Repeat("x", 128))); err == nil {
		t.Fatal("超过上限的上传应失败")
	}

	dir := filepath.Join(svc.releasesDir("demo"), "v1")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("失败的上传应清理掉版本目录")
	}
}

func TestDeployWritesUnitEnvAndSymlink(t *testing.T) {
	svc, db, dir := newTestService(t)
	ctx := context.Background()
	app := mustCreateApp(t, svc, "demo")

	release, err := svc.SaveRelease(ctx, app, "v1", "server", "", "tester",
		strings.NewReader("#!/bin/sh\n"))
	if err != nil {
		t.Fatal(err)
	}

	result, err := svc.Deploy(ctx, app, release, DeployOptions{
		CanaryWeight: 10, SkipHealthCheck: true,
	}, "tester")
	if err != nil {
		t.Fatalf("部署失败: %v\n%s", err, result.Log)
	}
	if result.Status != "success" {
		t.Fatalf("部署状态应为 success: %+v", result)
	}
	// A fresh app is stable=blue, so the deploy must land in green.
	if result.Slot != store.SlotGreen {
		t.Errorf("应部署到空闲槽位 green，实际 %s", result.Slot)
	}

	unit, err := os.ReadFile(filepath.Join(dir, "systemd", "panel-demo-green.service"))
	if err != nil {
		t.Fatalf("未生成 unit 文件: %v", err)
	}
	unitText := string(unit)
	if !strings.Contains(unitText, "ExecStart="+filepath.Join(svc.slotDir("demo", "green"), "current")) {
		t.Errorf("ExecStart 应指向 current 符号链接:\n%s", unitText)
	}
	// StartLimit* were moved to [Unit] in systemd v229 and are ignored under
	// [Service], which silently disables the crash-loop backstop.
	unitSection, serviceSection, _ := strings.Cut(unitText, "[Service]")
	if !strings.Contains(unitSection, "StartLimitBurst") {
		t.Errorf("StartLimitBurst 应位于 [Unit] 段:\n%s", unitText)
	}
	if strings.Contains(serviceSection, "StartLimitBurst") {
		t.Errorf("StartLimitBurst 不应出现在 [Service] 段:\n%s", unitText)
	}

	envFile, err := os.ReadFile(filepath.Join(svc.slotDir("demo", "green"), "env"))
	if err != nil {
		t.Fatalf("未生成环境变量文件: %v", err)
	}
	envText := string(envFile)
	if !strings.Contains(envText, "PORT=") || !strings.Contains(envText, "LOG_LEVEL=info") {
		t.Errorf("环境变量文件内容不正确:\n%s", envText)
	}

	target, err := os.Readlink(svc.currentLink("demo", "green"))
	if err != nil {
		t.Fatalf("current 应为符号链接: %v", err)
	}
	if target != release.Path {
		t.Errorf("current 应指向本次版本，实际 %s", target)
	}

	states, err := db.SlotStates(ctx, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if states[store.SlotGreen].Release == nil || states[store.SlotGreen].Release.Version != "v1" {
		t.Errorf("槽位版本未记录: %+v", states)
	}

	reloaded, _ := db.AppByID(ctx, app.ID)
	if reloaded.CanaryWeight != 10 {
		t.Errorf("灰度权重应为 10，实际 %d", reloaded.CanaryWeight)
	}
}

// Redeploying the stable slot must not move traffic away from what was just
// deployed — the weight argument refers to the *canary* slot.
func TestDeployIntoStableSlotKeepsWeight(t *testing.T) {
	svc, db, _ := newTestService(t)
	ctx := context.Background()
	app := mustCreateApp(t, svc, "demo")

	release, _ := svc.SaveRelease(ctx, app, "v1", "server", "", "tester", strings.NewReader("x"))
	if err := svc.SetCanaryWeight(ctx, app, 30, "tester"); err != nil {
		t.Fatal(err)
	}

	result, err := svc.Deploy(ctx, app, release, DeployOptions{
		Slot: app.ActiveSlot, CanaryWeight: 90, SkipHealthCheck: true,
	}, "tester")
	if err != nil {
		t.Fatalf("部署失败: %v\n%s", err, result.Log)
	}

	reloaded, _ := db.AppByID(ctx, app.ID)
	if reloaded.CanaryWeight != 30 {
		t.Errorf("部署到稳定槽位时权重应保持不变，期望 30，实际 %d", reloaded.CanaryWeight)
	}
	if !strings.Contains(result.Log, "保持灰度权重") {
		t.Errorf("日志应说明权重未被改动:\n%s", result.Log)
	}
}

func TestPromoteFlipsSlotAndResetsWeight(t *testing.T) {
	svc, db, _ := newTestService(t)
	ctx := context.Background()
	app := mustCreateApp(t, svc, "demo")

	release, _ := svc.SaveRelease(ctx, app, "v1", "server", "", "tester", strings.NewReader("x"))
	if _, err := svc.Deploy(ctx, app, release, DeployOptions{CanaryWeight: 50, SkipHealthCheck: true}, "tester"); err != nil {
		t.Fatal(err)
	}

	if err := svc.Promote(ctx, app, "tester"); err != nil {
		t.Fatalf("提升失败: %v", err)
	}

	reloaded, _ := db.AppByID(ctx, app.ID)
	if reloaded.ActiveSlot != store.SlotGreen {
		t.Errorf("稳定槽位应变为 green，实际 %s", reloaded.ActiveSlot)
	}
	if reloaded.CanaryWeight != 0 {
		t.Errorf("提升后权重应重置为 0，实际 %d", reloaded.CanaryWeight)
	}

	// The generated config must now put 100% on what used to be the canary.
	conf, err := os.ReadFile(svc.nginx.AppConfigPath("demo"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(conf), "127.0.0.1:"+itoa(reloaded.GreenPort)+" weight=100") {
		t.Errorf("提升后 green 应承载全部流量:\n%s", conf)
	}
}

func TestPromoteRefusesEmptySlot(t *testing.T) {
	svc, _, _ := newTestService(t)
	app := mustCreateApp(t, svc, "demo")

	if err := svc.Promote(context.Background(), app, "tester"); err == nil {
		t.Error("空槽位不应被提升为稳定槽位")
	}
}

func TestPromoteRestoresAppStateWhenNginxSwitchFails(t *testing.T) {
	svc, db, dir := newTestService(t)
	ctx := context.Background()
	app := mustCreateApp(t, svc, "demo")
	release, _ := svc.SaveRelease(ctx, app, "v1", "server", "", "tester", strings.NewReader("x"))
	if _, err := svc.Deploy(ctx, app, release, DeployOptions{CanaryWeight: 25, SkipHealthCheck: true}, "tester"); err != nil {
		t.Fatal(err)
	}

	confDir := filepath.Join(dir, "conf.d")
	svc.nginx = nginxcfg.New(config.NginxConfig{
		Bin:         "/usr/bin/false",
		ManagedDirs: []string{confDir},
		CanaryDir:   confDir,
		TestCmd:     []string{"/usr/bin/false"},
		ReloadCmd:   []string{"/usr/bin/true"},
	}, db)
	if err := svc.Promote(ctx, app, "tester"); err == nil {
		t.Fatal("nginx 校验失败时提升应失败")
	}

	reloaded, err := db.AppByID(ctx, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.ActiveSlot != store.SlotBlue || reloaded.CanaryWeight != 25 {
		t.Errorf("提升失败后应恢复原槽位与权重，实际 slot=%s weight=%d", reloaded.ActiveSlot, reloaded.CanaryWeight)
	}
}

func TestSetCanaryWeightValidatesRange(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	app := mustCreateApp(t, svc, "demo")

	for _, weight := range []int{-1, 101, 1000} {
		if err := svc.SetCanaryWeight(ctx, app, weight, "tester"); err == nil {
			t.Errorf("权重 %d 应被拒绝", weight)
		}
	}
	if err := svc.SetCanaryWeight(ctx, app, 100, "tester"); err != nil {
		t.Errorf("100 应被接受: %v", err)
	}
}

func TestSetCanaryWeightRequiresNginxManagement(t *testing.T) {
	svc, db, _ := newTestService(t)
	ctx := context.Background()
	app := mustCreateApp(t, svc, "demo")

	app.ManageNginx = false
	if err := db.UpdateApp(ctx, app); err != nil {
		t.Fatal(err)
	}

	if err := svc.SetCanaryWeight(ctx, app, 10, "tester"); err == nil {
		t.Error("未托管 nginx 时不应允许调整权重")
	}
}

func TestRollbackZeroesWeight(t *testing.T) {
	svc, db, _ := newTestService(t)
	ctx := context.Background()
	app := mustCreateApp(t, svc, "demo")

	if err := svc.SetCanaryWeight(ctx, app, 75, "tester"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Rollback(ctx, app, "tester"); err != nil {
		t.Fatal(err)
	}

	reloaded, _ := db.AppByID(ctx, app.ID)
	if reloaded.CanaryWeight != 0 {
		t.Errorf("回滚后权重应为 0，实际 %d", reloaded.CanaryWeight)
	}
}

// Deleting a release that a slot is still running would leave ExecStart pointing
// at a path that no longer exists — the service dies on its next restart.
func TestDeleteReleaseRefusesWhenRunning(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	app := mustCreateApp(t, svc, "demo")

	release, _ := svc.SaveRelease(ctx, app, "v1", "server", "", "tester", strings.NewReader("x"))
	if _, err := svc.Deploy(ctx, app, release, DeployOptions{SkipHealthCheck: true}, "tester"); err != nil {
		t.Fatal(err)
	}

	if err := svc.DeleteRelease(ctx, app, release, "tester"); err == nil {
		t.Error("正在运行的版本不应被删除")
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}
