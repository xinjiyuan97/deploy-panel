import { Clock, History, Pencil, Play, Plus, Trash2 } from 'lucide-react'
import { useState } from 'react'

import { Page } from '@/components/Layout'
import {
  Badge,
  Button,
  Card,
  EmptyState,
  ErrorNote,
  Field,
  Input,
  Loading,
  Modal,
  Output,
  Textarea,
  Toggle,
  cn,
} from '@/components/ui'
import { api, type CronJob, type CronRun } from '@/lib/api'
import { formatRelative, formatTime } from '@/lib/format'
import { useToast } from '@/lib/toast'
import { useResource } from '@/lib/useResource'

// The expressions people actually reach for, spelled out. Cron syntax is the
// kind of thing everyone re-derives from a web page every time.
const PRESETS: Array<{ label: string; value: string }> = [
  { label: '每分钟', value: '* * * * *' },
  { label: '每 5 分钟', value: '*/5 * * * *' },
  { label: '每小时整点', value: '0 * * * *' },
  { label: '每天凌晨 3 点', value: '0 3 * * *' },
  { label: '每周一凌晨 4 点', value: '0 4 * * 1' },
  { label: '每月 1 号凌晨 5 点', value: '0 5 1 * *' },
]

const emptyForm = {
  name: '',
  schedule: '0 3 * * *',
  command: '',
  workdir: '',
  env: '',
  timeout_sec: 300,
  enabled: true,
}

export default function CronPage() {
  const toast = useToast()
  const jobs = useResource(() => api.cron.list(), [], { pollMs: 15000 })

  const [editing, setEditing] = useState<CronJob | null>(null)
  const [creating, setCreating] = useState(false)
  const [historyJob, setHistoryJob] = useState<CronJob | null>(null)
  const [runOutput, setRunOutput] = useState<CronRun | null>(null)
  const [busy, setBusy] = useState<number | null>(null)

  if (jobs.initial) return <Loading />
  const list = jobs.data?.jobs ?? []

  async function runNow(job: CronJob) {
    setBusy(job.id)
    try {
      const run = await api.cron.run(job.id)
      setRunOutput(run)
      if (run.status === 'success') toast.success(`${job.name} 执行成功`)
      else toast.error(`${job.name} 执行${run.status === 'timeout' ? '超时' : '失败'}`)
      await jobs.reload()
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '执行失败')
    } finally {
      setBusy(null)
    }
  }

  async function remove(job: CronJob) {
    if (!window.confirm(`删除定时任务 ${job.name}？执行历史也会一并删除。`)) return
    const ok = await toast.run(() => api.cron.remove(job.id), '已删除')
    if (ok) await jobs.reload()
  }

  async function toggle(job: CronJob) {
    const ok = await toast.run(
      () => api.cron.update(job.id, { ...job, enabled: !job.enabled }),
      job.enabled ? '已停用' : '已启用',
    )
    if (ok) await jobs.reload()
  }

  return (
    <Page
      title="定时任务"
      wide
      description="任务由面板自己调度，输出会完整记录下来；超时会连同子进程一起终止。"
      actions={
        <Button variant="primary" icon={<Plus size={14} />} onClick={() => setCreating(true)}>
          新建任务
        </Button>
      }
    >
      {jobs.error && <ErrorNote>{jobs.error}</ErrorNote>}

      {list.length === 0 ? (
        <Card>
          <EmptyState
            icon={<Clock size={26} />}
            title="还没有定时任务"
            description="比起 crontab，这里多了执行历史、输出记录、超时终止和一键手动触发。"
            action={
              <Button variant="primary" icon={<Plus size={14} />} onClick={() => setCreating(true)}>
                新建任务
              </Button>
            }
          />
        </Card>
      ) : (
        <Card bodyClassName="p-0">
          <div className="overflow-x-auto">
            <table className="panel-table">
              <thead>
                <tr>
                  <th>任务</th>
                  <th className="w-36">计划</th>
                  <th className="w-32">下次执行</th>
                  <th className="w-40">最近一次</th>
                  <th className="w-52 text-right">操作</th>
                </tr>
              </thead>
              <tbody>
                {list.map((job) => (
                  <tr key={job.id} className={cn(!job.enabled && 'opacity-55')}>
                    <td>
                      <div className="flex items-center gap-2">
                        <span className="text-sm text-cc-fg">{job.name}</span>
                        {!job.enabled && <Badge>已停用</Badge>}
                      </div>
                      <code className="mt-0.5 block max-w-md truncate text-[11px] text-cc-muted">
                        {job.command}
                      </code>
                    </td>
                    <td>
                      <code className="text-[11px] text-cc-fg">{job.schedule}</code>
                      <div className="text-[10px] text-cc-faint">超时 {job.timeout_sec}s</div>
                    </td>
                    <td className="text-xs text-cc-muted">
                      {job.enabled ? formatRelative(job.next_run) : '—'}
                    </td>
                    <td>
                      {job.last_run ? (
                        <>
                          <RunBadge status={job.last_run.status} exitCode={job.last_run.exit_code} />
                          <div className="mt-0.5 text-[10px] text-cc-faint">
                            {formatRelative(job.last_run.started_at)}
                          </div>
                        </>
                      ) : (
                        <span className="text-xs text-cc-faint">从未执行</span>
                      )}
                    </td>
                    <td>
                      <div className="flex items-center justify-end gap-1">
                        <Button
                          size="sm"
                          icon={<Play size={13} />}
                          loading={busy === job.id}
                          onClick={() => void runNow(job)}
                        >
                          立即执行
                        </Button>
                        <Button
                          size="sm"
                          variant="ghost"
                          icon={<History size={13} />}
                          onClick={() => setHistoryJob(job)}
                          aria-label="执行历史"
                        />
                        <Button
                          size="sm"
                          variant="ghost"
                          icon={<Pencil size={13} />}
                          onClick={() => setEditing(job)}
                          aria-label="编辑"
                        />
                        <Button
                          size="sm"
                          variant="ghost"
                          onClick={() => void toggle(job)}
                          aria-label={job.enabled ? '停用' : '启用'}
                          title={job.enabled ? '停用' : '启用'}
                        >
                          <span className="text-[11px]">{job.enabled ? '停用' : '启用'}</span>
                        </Button>
                        <Button
                          size="sm"
                          variant="ghost"
                          icon={<Trash2 size={13} className="text-cc-danger" />}
                          onClick={() => void remove(job)}
                          aria-label="删除"
                        />
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Card>
      )}

      <JobModal
        open={creating || editing !== null}
        job={editing}
        onClose={() => {
          setCreating(false)
          setEditing(null)
        }}
        onSaved={async () => {
          setCreating(false)
          setEditing(null)
          await jobs.reload()
        }}
      />

      <HistoryModal job={historyJob} onClose={() => setHistoryJob(null)} />

      <Modal
        open={runOutput !== null}
        onClose={() => setRunOutput(null)}
        title="执行结果"
        description={
          runOutput
            ? `${runOutput.status} · 退出码 ${runOutput.exit_code} · ${formatTime(runOutput.started_at)}`
            : undefined
        }
        width="max-w-3xl"
      >
        <Output text={runOutput?.output || '（无输出）'} className="max-h-[55vh]" />
      </Modal>
    </Page>
  )
}

function RunBadge({ status, exitCode }: { status: string; exitCode: number }) {
  if (status === 'success') return <Badge tone="success">成功</Badge>
  if (status === 'running') return <Badge tone="warning">执行中</Badge>
  if (status === 'timeout') return <Badge tone="danger">超时</Badge>
  return <Badge tone="danger">失败 (exit {exitCode})</Badge>
}

function JobModal({
  open,
  job,
  onClose,
  onSaved,
}: {
  open: boolean
  job: CronJob | null
  onClose: () => void
  onSaved: () => void | Promise<void>
}) {
  const toast = useToast()
  const [busy, setBusy] = useState(false)
  const [form, setForm] = useState(emptyForm)
  const [lastJobId, setLastJobId] = useState<number | null>(null)

  // Sync from props without an effect: an effect here would fight the user's
  // typing every time the parent re-polls the job list.
  const targetId = job?.id ?? null
  if (open && targetId !== lastJobId) {
    setLastJobId(targetId)
    setForm(
      job
        ? {
            name: job.name,
            schedule: job.schedule,
            command: job.command,
            workdir: job.workdir,
            env: job.env,
            timeout_sec: job.timeout_sec,
            enabled: job.enabled,
          }
        : emptyForm,
    )
  }

  const set = <K extends keyof typeof form,>(key: K, value: (typeof form)[K]) =>
    setForm((prev) => ({ ...prev, [key]: value }))

  async function save() {
    setBusy(true)
    try {
      if (job) await api.cron.update(job.id, form)
      else await api.cron.create(form)
      toast.success(job ? '已保存' : '任务已创建')
      await onSaved()
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '保存失败')
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={job ? `编辑 ${job.name}` : '新建定时任务'}
      width="max-w-2xl"
      footer={
        <>
          <Button onClick={onClose}>取消</Button>
          <Button
            variant="primary"
            loading={busy}
            onClick={save}
            disabled={!form.name.trim() || !form.command.trim()}
          >
            保存
          </Button>
        </>
      }
    >
      <div className="space-y-4">
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label="任务名 *">
            <Input value={form.name} onChange={(e) => set('name', e.target.value)} autoFocus />
          </Field>
          <Field label="超时（秒）" hint="超时会向整个进程组发送 SIGTERM，5 秒后 SIGKILL">
            <Input
              type="number"
              value={form.timeout_sec}
              onChange={(e) => set('timeout_sec', Number(e.target.value))}
              min={1}
              max={86400}
            />
          </Field>
        </div>

        <Field label="cron 表达式 *" hint="标准五段：分 时 日 月 周。也支持 @daily 这类描述符">
          <Input
            value={form.schedule}
            onChange={(e) => set('schedule', e.target.value)}
            className="font-mono"
          />
          <div className="mt-2 flex flex-wrap gap-1.5">
            {PRESETS.map((preset) => (
              <button
                key={preset.value}
                type="button"
                onClick={() => set('schedule', preset.value)}
                className={cn(
                  'rounded-cc-xs px-2 py-1 text-[11px] transition-colors',
                  form.schedule === preset.value
                    ? 'bg-cc-accent text-cc-accent-fg'
                    : 'bg-cc-subtle text-cc-muted hover:text-cc-fg',
                )}
              >
                {preset.label}
              </button>
            ))}
          </div>
        </Field>

        <Field label="命令 *" hint="通过 sh -c 执行，可以写管道和多条命令">
          <Textarea
            value={form.command}
            onChange={(e) => set('command', e.target.value)}
            rows={3}
            placeholder="/usr/bin/pg_dump mydb | gzip > /backup/mydb-$(date +%F).sql.gz"
          />
        </Field>

        <div className="grid gap-4 sm:grid-cols-2">
          <Field label="工作目录">
            <Input
              value={form.workdir}
              onChange={(e) => set('workdir', e.target.value)}
              placeholder="/var/lib/myapp"
              className="font-mono"
            />
          </Field>
          <Field label="环境变量" hint="每行一个 KEY=VALUE">
            <Textarea value={form.env} onChange={(e) => set('env', e.target.value)} rows={3} />
          </Field>
        </div>

        <Toggle
          checked={form.enabled}
          onChange={(v) => set('enabled', v)}
          label="启用"
          hint="停用后不会按计划触发，但仍可手动执行"
        />
      </div>
    </Modal>
  )
}

function HistoryModal({ job, onClose }: { job: CronJob | null; onClose: () => void }) {
  const runs = useResource(() => api.cron.runs(job?.id ?? 0), [job?.id], {
    enabled: job !== null,
  })
  const [expanded, setExpanded] = useState<number | null>(null)

  return (
    <Modal
      open={job !== null}
      onClose={onClose}
      title={`${job?.name ?? ''} 执行历史`}
      description="最多保留最近 50 次"
      width="max-w-3xl"
    >
      {runs.initial ? (
        <Loading />
      ) : (runs.data?.runs.length ?? 0) === 0 ? (
        <p className="py-6 text-center text-xs text-cc-muted">还没有执行记录</p>
      ) : (
        <ul className="space-y-1.5">
          {runs.data?.runs.map((run) => (
            <li key={run.id} className="rounded-cc-sm border border-cc-border">
              <button
                type="button"
                onClick={() => setExpanded(expanded === run.id ? null : run.id)}
                className="flex w-full items-center gap-3 px-3 py-2 text-left hover:bg-cc-subtle"
              >
                <RunBadge status={run.status} exitCode={run.exit_code} />
                <span className="text-xs text-cc-fg">{formatTime(run.started_at)}</span>
                <span className="ml-auto text-[11px] text-cc-faint">{run.trigger}</span>
              </button>
              {expanded === run.id && (
                <div className="border-t border-cc-border p-2">
                  <Output text={run.output || '（无输出）'} className="max-h-72" />
                </div>
              )}
            </li>
          ))}
        </ul>
      )}
    </Modal>
  )
}
