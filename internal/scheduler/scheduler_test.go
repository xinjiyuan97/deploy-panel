package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xinjiyuan97/deployment/internal/store"
)

func newTestScheduler(t *testing.T) (*Scheduler, *store.Store) {
	t.Helper()

	db, err := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	return New(db, "/bin/sh"), db
}

func mustJob(t *testing.T, db *store.Store, j *store.CronJob) *store.CronJob {
	t.Helper()
	if j.TimeoutSec == 0 {
		j.TimeoutSec = 10
	}
	created, err := db.CreateCronJob(context.Background(), j)
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func TestParseSchedule(t *testing.T) {
	valid := []string{"* * * * *", "*/5 * * * *", "0 3 * * 1", "@daily", "@every 1h"}
	for _, spec := range valid {
		if _, err := ParseSchedule(spec); err != nil {
			t.Errorf("%q 应该是合法表达式: %v", spec, err)
		}
	}

	// Six-field specs are the classic mistake: people paste a seconds-precision
	// expression and it silently never fires if the parser accepts it.
	invalid := []string{"", "not a cron", "* * *", "0 0 0 0 0 0", "60 * * * *"}
	for _, spec := range invalid {
		if _, err := ParseSchedule(spec); err == nil {
			t.Errorf("%q 应该被拒绝", spec)
		}
	}
}

func TestRunNowCapturesOutputAndExitCode(t *testing.T) {
	s, db := newTestScheduler(t)
	ctx := context.Background()

	job := mustJob(t, db, &store.CronJob{
		Name: "ok", Schedule: "0 3 * * *",
		Command: "echo to-stdout; echo to-stderr >&2", Enabled: true,
	})

	run, err := s.RunNow(ctx, job, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "success" || run.ExitCode != 0 {
		t.Fatalf("应成功执行: %+v", run)
	}
	// Both streams matter: a job that fails usually says why on stderr.
	if !strings.Contains(run.Output, "to-stdout") || !strings.Contains(run.Output, "to-stderr") {
		t.Errorf("stdout 与 stderr 都应被记录: %q", run.Output)
	}
}

func TestRunNowRecordsFailure(t *testing.T) {
	s, db := newTestScheduler(t)
	job := mustJob(t, db, &store.CronJob{
		Name: "fail", Schedule: "0 3 * * *", Command: "echo boom >&2; exit 7", Enabled: true,
	})

	run, err := s.RunNow(context.Background(), job, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "failed" {
		t.Errorf("状态应为 failed: %+v", run)
	}
	if run.ExitCode != 7 {
		t.Errorf("退出码应为 7，实际 %d", run.ExitCode)
	}
}

// The timeout has to kill the whole process group. `sh -c "sleep 60 &"` returns
// immediately but leaves a child holding the pipes; without Setpgid + a negative
// kill, the run never actually stops.
func TestRunNowTimesOutAndKillsProcessGroup(t *testing.T) {
	s, db := newTestScheduler(t)
	job := mustJob(t, db, &store.CronJob{
		Name: "slow", Schedule: "0 3 * * *", Command: "sleep 30", TimeoutSec: 1, Enabled: true,
	})

	start := time.Now()
	run, err := s.RunNow(context.Background(), job, "tester")
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)

	if run.Status != "timeout" {
		t.Errorf("状态应为 timeout: %+v", run)
	}
	if elapsed > 10*time.Second {
		t.Errorf("超时后应立刻终止，实际耗时 %s", elapsed)
	}
	if !strings.Contains(run.Output, "超时") {
		t.Errorf("输出应说明超时原因: %q", run.Output)
	}
}

func TestRunNowRejectsConcurrentRun(t *testing.T) {
	s, db := newTestScheduler(t)
	job := mustJob(t, db, &store.CronJob{
		Name: "slow", Schedule: "0 3 * * *", Command: "sleep 2", TimeoutSec: 10, Enabled: true,
	})

	started := make(chan struct{})
	go func() {
		close(started)
		_, _ = s.RunNow(context.Background(), job, "tester")
	}()
	<-started
	time.Sleep(300 * time.Millisecond)

	if _, err := s.RunNow(context.Background(), job, "tester"); err == nil {
		t.Error("同一任务并发触发应被拒绝")
	}
}

func TestEnvIsolatesJobEnvironment(t *testing.T) {
	s, db := newTestScheduler(t)
	t.Setenv("PANEL_SHOULD_NOT_LEAK", "leaked")

	job := mustJob(t, db, &store.CronJob{
		Name: "env", Schedule: "0 3 * * *",
		Command: `printf 'custom=%s leak=%s path=%.4s\n' "$MY_VAR" "${PANEL_SHOULD_NOT_LEAK:-none}" "$PATH"`,
		Env:     "MY_VAR=hello\n# a comment\nBROKEN_LINE\n",
		Enabled: true,
	})

	run, err := s.RunNow(context.Background(), job, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(run.Output, "custom=hello") {
		t.Errorf("任务自定义环境变量未生效: %q", run.Output)
	}
	// The panel's own environment can hold API keys; jobs get a clean one.
	if !strings.Contains(run.Output, "leak=none") {
		t.Errorf("面板进程的环境变量不应泄漏给任务: %q", run.Output)
	}
	if !strings.Contains(run.Output, "path=/usr") {
		t.Errorf("应提供一个可用的 PATH: %q", run.Output)
	}
}

func TestWorkdirIsApplied(t *testing.T) {
	s, db := newTestScheduler(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "marker"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	job := mustJob(t, db, &store.CronJob{
		Name: "cwd", Schedule: "0 3 * * *", Command: "ls", Workdir: dir, Enabled: true,
	})

	run, err := s.RunNow(context.Background(), job, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(run.Output, "marker") {
		t.Errorf("命令应在指定工作目录执行: %q", run.Output)
	}
}

func TestReloadSkipsDisabledJobsAndReportsBadSpecs(t *testing.T) {
	s, db := newTestScheduler(t)
	ctx := context.Background()

	mustJob(t, db, &store.CronJob{Name: "on", Schedule: "*/5 * * * *", Command: "true", Enabled: true})
	mustJob(t, db, &store.CronJob{Name: "off", Schedule: "*/5 * * * *", Command: "true", Enabled: false})

	if err := s.Reload(ctx); err != nil {
		t.Fatalf("正常任务不应报错: %v", err)
	}
	if len(s.entries) != 1 {
		t.Errorf("停用的任务不应被注册，实际注册 %d 条", len(s.entries))
	}

	// A job whose expression was valid at save time but is not now (a hand-edited
	// database, a downgrade) must be reported, not silently dropped.
	bad := mustJob(t, db, &store.CronJob{Name: "bad", Schedule: "*/5 * * * *", Command: "true", Enabled: true})
	bad.Schedule = "definitely not cron"
	if _, err := db.DB().ExecContext(ctx, `UPDATE cron_jobs SET schedule = ? WHERE id = ?`, bad.Schedule, bad.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Reload(ctx); err == nil {
		t.Error("非法表达式应在 Reload 时被报告")
	}
}

func TestNextRunNilForDisabled(t *testing.T) {
	s, _ := newTestScheduler(t)

	enabled := &store.CronJob{Schedule: "*/5 * * * *", Enabled: true}
	if s.NextRun(enabled) == nil {
		t.Error("启用的任务应有下次执行时间")
	}

	disabled := &store.CronJob{Schedule: "*/5 * * * *", Enabled: false}
	if s.NextRun(disabled) != nil {
		t.Error("停用的任务不应有下次执行时间")
	}
}

func TestTrimCronRunsBoundsHistory(t *testing.T) {
	_, db := newTestScheduler(t)
	ctx := context.Background()
	job := mustJob(t, db, &store.CronJob{Name: "j", Schedule: "*/5 * * * *", Command: "true", Enabled: true})

	for i := 0; i < 8; i++ {
		id, err := db.StartCronRun(ctx, job.ID, "test")
		if err != nil {
			t.Fatal(err)
		}
		if err := db.FinishCronRun(ctx, id, "success", 0, "out"); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.TrimCronRuns(ctx, job.ID, 3); err != nil {
		t.Fatal(err)
	}

	runs, err := db.ListCronRuns(ctx, job.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 3 {
		t.Fatalf("应只保留 3 条记录，实际 %d", len(runs))
	}
}

func TestLimitedBufferTruncatesAndReports(t *testing.T) {
	var b limitedBuffer
	b.limit = 10

	if _, err := b.Write([]byte("0123456789ABCDEF")); err != nil {
		t.Fatal(err)
	}
	out := b.String()

	if !strings.HasPrefix(out, "0123456789") {
		t.Errorf("应保留前 limit 个字节: %q", out)
	}
	// Silently dropping output makes a truncated log look like a complete one.
	if !strings.Contains(out, "6 字节未记录") {
		t.Errorf("应报告被丢弃的字节数: %q", out)
	}
}

// A run still marked "running" at startup belongs to a process that no longer
// exists; leaving it that way blocks the overlap guard forever.
func TestMarkStaleRunsFailed(t *testing.T) {
	_, db := newTestScheduler(t)
	ctx := context.Background()
	job := mustJob(t, db, &store.CronJob{Name: "j", Schedule: "*/5 * * * *", Command: "true", Enabled: true})

	if _, err := db.StartCronRun(ctx, job.ID, "schedule"); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkStaleRunsFailed(ctx); err != nil {
		t.Fatal(err)
	}

	last, err := db.LastCronRun(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if last.Status != "failed" {
		t.Errorf("重启后遗留的 running 记录应标记为 failed，实际 %q", last.Status)
	}
	if last.FinishedAt == nil {
		t.Error("应补上结束时间")
	}
}
