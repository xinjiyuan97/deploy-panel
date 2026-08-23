// Package scheduler runs the panel's cron jobs.
//
// Jobs live in SQLite, not in crontab. That is a deliberate trade: the panel
// loses "it keeps running if the panel is down", and gains per-run output
// capture, a timeout that actually kills the process group, run history, and an
// enable switch that does not involve editing a file with sed.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/xinjiyuan97/deployment/internal/store"
)

// keepRuns bounds the history retained per job.
const keepRuns = 50

// maxOutput caps captured stdout+stderr per run. A job that prints a gigabyte
// should not take the database with it.
const maxOutput = 256 << 10

type Scheduler struct {
	store *store.Store
	cron  *cron.Cron

	mu      sync.Mutex
	entries map[int64]cron.EntryID
	running map[int64]context.CancelFunc

	shell string
}

func New(s *store.Store, shell string) *Scheduler {
	if shell == "" {
		shell = "/bin/sh"
	}
	return &Scheduler{
		store: s,
		// Second-level precision is off: five-field cron is what operators know,
		// and "every 30 seconds" is a symptom of something that wants a daemon.
		cron:    cron.New(cron.WithLogger(cron.DiscardLogger)),
		entries: make(map[int64]cron.EntryID),
		running: make(map[int64]context.CancelFunc),
		shell:   shell,
	}
}

// ParseSchedule validates a cron expression without registering it, so the API
// can reject a bad spec at edit time rather than at midnight.
func ParseSchedule(spec string) (cron.Schedule, error) {
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)
	return parser.Parse(spec)
}

// Start loads every enabled job and begins ticking.
func (s *Scheduler) Start(ctx context.Context) error {
	if err := s.store.MarkStaleRunsFailed(ctx); err != nil {
		return err
	}
	if err := s.Reload(ctx); err != nil {
		return err
	}
	s.cron.Start()
	return nil
}

func (s *Scheduler) Stop() {
	stopCtx := s.cron.Stop()

	s.mu.Lock()
	for _, cancel := range s.running {
		cancel()
	}
	s.mu.Unlock()

	// Give in-flight jobs a moment to notice the cancellation and record a result.
	select {
	case <-stopCtx.Done():
	case <-time.After(10 * time.Second):
	}
}

// Reload rebuilds the schedule from the database. Called at startup and after
// any job create/update/delete — simpler and less error-prone than patching
// individual entries, and the job count is small.
func (s *Scheduler) Reload(ctx context.Context) error {
	jobs, err := s.store.ListCronJobs(ctx)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for id, entryID := range s.entries {
		s.cron.Remove(entryID)
		delete(s.entries, id)
	}

	var problems []string
	for _, job := range jobs {
		if !job.Enabled {
			continue
		}
		id := job.ID
		entryID, err := s.cron.AddFunc(job.Schedule, func() {
			// Re-read the job at fire time: the schedule that triggered us may be
			// stale by a few seconds, but the command must be the current one.
			bg := context.Background()
			current, err := s.store.CronJobByID(bg, id)
			if err != nil || !current.Enabled {
				return
			}
			s.execute(bg, current, "schedule")
		})
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", job.Name, err))
			continue
		}
		s.entries[job.ID] = entryID
	}

	if len(problems) > 0 {
		return fmt.Errorf("部分任务未能载入: %s", strings.Join(problems, "; "))
	}
	return nil
}

// NextRun reports when a job will next fire, or nil if it is disabled or its
// expression no longer parses.
func (s *Scheduler) NextRun(job *store.CronJob) *time.Time {
	if !job.Enabled {
		return nil
	}
	sched, err := ParseSchedule(job.Schedule)
	if err != nil {
		return nil
	}
	t := sched.Next(time.Now())
	return &t
}

// RunNow triggers a job immediately, out of band. It returns once the run
// finishes so the UI can show the output without polling.
func (s *Scheduler) RunNow(ctx context.Context, job *store.CronJob, actor string) (*store.CronRun, error) {
	if s.isRunning(job.ID) {
		return nil, errors.New("该任务正在运行中")
	}
	runID := s.execute(ctx, job, "manual:"+actor)
	if runID == 0 {
		return nil, errors.New("任务启动失败")
	}
	return s.store.LastCronRun(ctx, job.ID)
}

func (s *Scheduler) isRunning(jobID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.running[jobID]
	return ok
}

// execute runs one job to completion and records the result. Returns the run id.
func (s *Scheduler) execute(ctx context.Context, job *store.CronJob, trigger string) int64 {
	// Overlap guard: a job that takes longer than its interval should queue up
	// behind itself, not fork a second copy every tick.
	s.mu.Lock()
	if _, busy := s.running[job.ID]; busy {
		s.mu.Unlock()
		return 0
	}
	timeout := time.Duration(job.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	s.running[job.ID] = cancel
	s.mu.Unlock()

	defer func() {
		cancel()
		s.mu.Lock()
		delete(s.running, job.ID)
		s.mu.Unlock()
	}()

	runID, err := s.store.StartCronRun(context.Background(), job.ID, trigger)
	if err != nil {
		return 0
	}

	output, exitCode, status := s.runCommand(runCtx, job, timeout)

	_ = s.store.FinishCronRun(context.Background(), runID, status, exitCode, output)
	_ = s.store.TrimCronRuns(context.Background(), job.ID, keepRuns)
	s.store.Audit(context.Background(), store.AuditEntry{
		Actor: trigger, Action: "cron.run", Target: job.Name, OK: status == "success",
		Detail: fmt.Sprintf("exit=%d status=%s", exitCode, status),
	})
	return runID
}

func (s *Scheduler) runCommand(ctx context.Context, job *store.CronJob, timeout time.Duration) (output string, exitCode int, status string) {
	cmd := exec.CommandContext(ctx, s.shell, "-c", job.Command)
	if job.Workdir != "" {
		cmd.Dir = job.Workdir
	}
	cmd.Env = buildEnv(job.Env)

	// Put the child in its own process group so the timeout kills the whole tree.
	// Without this, `sh -c "sleep 999 &"` outlives its own job by design.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	var buf limitedBuffer
	buf.limit = maxOutput
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	start := time.Now()
	err := cmd.Start()
	if err != nil {
		return fmt.Sprintf("启动失败: %v", err), -1, "failed"
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err = <-done:
	case <-ctx.Done():
		// Negative pid targets the process group.
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			select {
			case err = <-done:
			case <-time.After(5 * time.Second):
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				<-done
			}
		}
		text := buf.String()
		text += fmt.Sprintf("\n[任务超时，已在 %s 后终止进程组]", timeout)
		return text, -1, "timeout"
	}

	text := buf.String()
	text += fmt.Sprintf("\n[耗时 %s]", time.Since(start).Round(time.Millisecond))

	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return text, exitErr.ExitCode(), "failed"
		}
		return text + "\n" + err.Error(), -1, "failed"
	}
	return text, 0, "success"
}

func buildEnv(raw string) []string {
	env := []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME=/root",
		"SHELL=/bin/sh",
	}
	for line := range strings.SplitSeq(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || !strings.Contains(line, "=") {
			continue
		}
		env = append(env, line)
	}
	return env
}

// limitedBuffer keeps the first `limit` bytes and counts the rest, so a runaway
// job costs a fixed amount of memory and still reports how much was dropped.
type limitedBuffer struct {
	buf     []byte
	limit   int
	dropped int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - len(b.buf); room > 0 {
		if len(p) <= room {
			b.buf = append(b.buf, p...)
		} else {
			b.buf = append(b.buf, p[:room]...)
			b.dropped += len(p) - room
		}
	} else {
		b.dropped += len(p)
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	s := string(b.buf)
	if b.dropped > 0 {
		s += fmt.Sprintf("\n[输出被截断，另有 %d 字节未记录]", b.dropped)
	}
	return s
}
