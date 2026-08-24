import {
  ArrowLeft,
  ArrowUpCircle,
  Eye,
  FileCode2,
  HeartPulse,
  Play,
  RotateCcw,
  Rocket,
  ScrollText,
  Settings2,
  Square,
  Trash2,
  Upload,
} from 'lucide-react'
import { useCallback, useEffect, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'

import { CodeEditor } from '@/components/CodeEditor'
import { Page } from '@/components/Layout'
import { SLOT_COLORS, WeightBar, unitLabel, unitTone } from '@/components/SlotBits'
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
  Select,
  Textarea,
  Toggle,
  cn,
} from '@/components/ui'
import { ApiError, api, type AppView, type Deployment, type Release, type SlotView } from '@/lib/api'
import { formatBytes, formatRelative, shortHash } from '@/lib/format'
import { useToast } from '@/lib/toast'
import { useResource } from '@/lib/useResource'

// The steps the canary slider snaps to. Free-form percentages invite
// false precision; these are the increments people actually roll out in.
const WEIGHT_STEPS = [0, 1, 5, 10, 25, 50, 75, 100]

export default function AppDetailPage() {
  const { name = '' } = useParams()
  const navigate = useNavigate()
  const toast = useToast()

  const detail = useResource(() => api.apps.get(name), [name], { pollMs: 8000 })

  const [busy, setBusy] = useState<string | null>(null)
  const [showUpload, setShowUpload] = useState(false)
  const [showSettings, setShowSettings] = useState(false)
  const [showPreview, setShowPreview] = useState(false)
  const [previewContent, setPreviewContent] = useState('')
  const [logSlot, setLogSlot] = useState<'blue' | 'green' | null>(null)
  const [deployLog, setDeployLog] = useState('')

  const view = detail.data?.app
  const app = view?.app

  const act = useCallback(
    async (key: string, action: () => Promise<unknown>, successMessage: string) => {
      setBusy(key)
      try {
        await action()
        toast.success(successMessage)
        await detail.reload()
      } catch (err) {
        if (err instanceof ApiError) {
          const body = err.body as { result?: { log?: string } } | null
          if (body?.result?.log) setDeployLog(body.result.log)
        }
        toast.error(err instanceof Error ? err.message : '操作失败')
      } finally {
        setBusy(null)
      }
    },
    [detail, toast],
  )

  if (detail.initial) return <Loading />
  if (!view || !app) {
    return (
      <Page title={name}>
        <ErrorNote>{detail.error ?? '应用不存在'}</ErrorNote>
        <Link to="/apps" className="mt-3 inline-block text-xs text-cc-accent hover:underline">
          ← 返回应用列表
        </Link>
      </Page>
    )
  }

  const stable = view.slots.find((s) => s.is_active)
  const canary = view.slots.find((s) => !s.is_active)
  const canaryHasRelease = Boolean(canary?.release)

  return (
    <Page
      title={app.name}
      wide
      description={
        <>
          {app.description && <span>{app.description} · </span>}
          {app.domain ? (
            <span className="font-mono">{app.domain}</span>
          ) : (
            <span className="font-mono">upstream {app.upstream_name}</span>
          )}
        </>
      }
      actions={
        <>
          <Link to="/apps">
            <Button size="sm" icon={<ArrowLeft size={14} />}>
              返回
            </Button>
          </Link>
          <Button size="sm" icon={<Settings2 size={14} />} onClick={() => setShowSettings(true)}>
            设置
          </Button>
          <Button
            size="sm"
            variant="primary"
            icon={<Upload size={14} />}
            onClick={() => setShowUpload(true)}
          >
            上传新版本
          </Button>
        </>
      }
    >
      {detail.error && <ErrorNote>{detail.error}</ErrorNote>}

      <Card
        title="流量分配"
        description={
          app.manage_nginx
            ? '调整权重只会重写 nginx upstream 并 reload，不重启任何进程'
            : '该应用未启用 nginx 托管，权重不可调整'
        }
        actions={
          app.manage_nginx && (
            <Button
              size="sm"
              icon={<Eye size={14} />}
              onClick={async () => {
                const result = await toast.run(() =>
                  api.apps.nginxPreview(app.name, app.canary_weight),
                )
                if (result) {
                  setPreviewContent(result.content)
                  setShowPreview(true)
                }
              }}
            >
              查看生成的配置
            </Button>
          )
        }
      >
        <WeightBar
          stableSlot={app.active_slot}
          canaryWeight={app.canary_weight}
          stableVersion={stable?.release?.version}
          canaryVersion={canary?.release?.version}
        />

        {app.manage_nginx && (
          <>
            <div className="mt-4 flex flex-wrap items-center gap-1.5">
              {WEIGHT_STEPS.map((step) => (
                <Button
                  key={step}
                  size="sm"
                  variant={app.canary_weight === step ? 'primary' : 'outline'}
                  disabled={busy !== null || (!canaryHasRelease && step > 0)}
                  onClick={() =>
                    act(`weight-${step}`, () => api.apps.canary(app.name, step), `灰度权重已设为 ${step}%`)
                  }
                >
                  {step}%
                </Button>
              ))}
            </div>

            {!canaryHasRelease && (
              <p className="mt-2 text-xs text-cc-faint">
                灰度槽位（{canary?.slot}）还没有部署任何版本，先上传并部署一个版本才能切流量。
              </p>
            )}

            <div className="mt-4 flex flex-wrap gap-2 border-t border-cc-border pt-4">
              <Button
                variant="danger"
                icon={<RotateCcw size={14} />}
                disabled={app.canary_weight === 0}
                loading={busy === 'rollback'}
                onClick={() =>
                  act('rollback', () => api.apps.rollback(app.name), '已回滚，全部流量回到稳定槽位')
                }
              >
                紧急回滚
              </Button>
              <Button
                variant="primary"
                icon={<ArrowUpCircle size={14} />}
                disabled={!canaryHasRelease}
                loading={busy === 'promote'}
                onClick={() => {
                  if (
                    !window.confirm(
                      `将 ${canary?.slot} 槽位提升为新的稳定槽位？\n\n提升后灰度权重会重置为 0，下一次部署将进入 ${app.active_slot} 槽位。这个操作不会重启任何进程。`,
                    )
                  )
                    return
                  return act('promote', () => api.apps.promote(app.name), '已提升为稳定槽位')
                }}
              >
                提升灰度为稳定
              </Button>
            </div>
          </>
        )}
      </Card>

      <div className="mt-4 grid gap-3 md:grid-cols-2">
        {view.slots.map((slot) => (
          <SlotCard
            key={slot.slot}
            slot={slot}
            appName={app.name}
            busy={busy}
            onAction={act}
            onLogs={() => setLogSlot(slot.slot)}
          />
        ))}
      </div>

      <ReleasesCard
        view={view}
        busy={busy}
        onAction={act}
        onUpload={() => setShowUpload(true)}
        canarySlot={canary?.slot ?? 'green'}
      />

      <DeploymentsCard deployments={detail.data?.deployments ?? []} onShowLog={setDeployLog} />

      <UploadModal
        open={showUpload}
        appName={app.name}
        manageNginx={app.manage_nginx}
        onClose={() => setShowUpload(false)}
        onDone={async () => {
          setShowUpload(false)
          await detail.reload()
        }}
      />

      <SettingsModal
        open={showSettings}
        view={view}
        onClose={() => setShowSettings(false)}
        onSaved={async () => {
          setShowSettings(false)
          await detail.reload()
        }}
        onDeleted={() => navigate('/apps')}
      />

      <Modal
        open={showPreview}
        onClose={() => setShowPreview(false)}
        title="面板生成的 nginx 配置"
        description={view.nginx_file}
        width="max-w-3xl"
      >
        <CodeEditor value={previewContent} readOnly height="55vh" />
      </Modal>

      <LogsModal appName={app.name} slot={logSlot} onClose={() => setLogSlot(null)} />

      <Modal
        open={Boolean(deployLog)}
        onClose={() => setDeployLog('')}
        title="部署日志"
        width="max-w-3xl"
      >
        <Output text={deployLog} className="max-h-[55vh]" />
      </Modal>
    </Page>
  )
}

// ---------------------------------------------------------------- slot card

function SlotCard({
  slot,
  appName,
  busy,
  onAction,
  onLogs,
}: {
  slot: SlotView
  appName: string
  busy: string | null
  onAction: (key: string, action: () => Promise<unknown>, message: string) => Promise<void>
  onLogs: () => void
}) {
  const colors = SLOT_COLORS[slot.slot]

  return (
    <Card
      className={cn('border-l-[3px]', slot.slot === 'blue' ? 'border-l-cc-accent' : 'border-l-cc-success')}
      title={
        <span className="flex items-center gap-2">
          <span className={colors.text}>{slot.slot}</span>
          <span className="font-mono text-xs text-cc-faint">:{slot.port}</span>
          {slot.is_active ? <Badge tone="accent">稳定</Badge> : <Badge>灰度</Badge>}
        </span>
      }
      actions={<Badge tone={unitTone(slot)}>{unitLabel(slot)}</Badge>}
    >
      <dl className="grid grid-cols-[5.5rem_1fr] gap-x-3 gap-y-2 text-xs">
        <dt className="text-cc-faint">当前版本</dt>
        <dd className="font-mono text-cc-fg">
          {slot.release ? slot.release.version : <span className="text-cc-faint">未部署</span>}
        </dd>

        <dt className="text-cc-faint">承载流量</dt>
        <dd className="text-cc-fg">{slot.weight}%</dd>

        <dt className="text-cc-faint">健康检查</dt>
        <dd>
          {slot.healthy === undefined ? (
            <span className="text-cc-faint">未配置</span>
          ) : slot.healthy ? (
            <span className="inline-flex items-center gap-1 text-cc-success">
              <HeartPulse size={12} /> 正常 ({slot.health_msg})
            </span>
          ) : (
            <span className="inline-flex items-center gap-1 text-cc-danger">
              <HeartPulse size={12} /> 异常 ({slot.health_msg})
            </span>
          )}
        </dd>

        <dt className="text-cc-faint">进程</dt>
        <dd className="text-cc-fg">
          {slot.unit.main_pid > 0 ? (
            <>
              PID {slot.unit.main_pid}
              {slot.unit.memory_bytes > 0 && ` · ${formatBytes(slot.unit.memory_bytes)}`}
              {slot.unit.n_restarts > 0 && (
                <span className="ml-1 text-cc-warning">· 重启 {slot.unit.n_restarts} 次</span>
              )}
            </>
          ) : (
            <span className="text-cc-faint">—</span>
          )}
        </dd>

        <dt className="text-cc-faint">unit</dt>
        <dd className="truncate font-mono text-[11px] text-cc-muted" title={slot.unit.unit}>
          {slot.unit.unit}
        </dd>
      </dl>

      {slot.unit.error && (
        <p className="mt-2 rounded-cc-xs bg-cc-subtle px-2 py-1 text-[11px] text-cc-muted">
          {slot.unit.error}
        </p>
      )}

      <div className="mt-3 flex flex-wrap gap-1.5 border-t border-cc-border pt-3">
        <Button
          size="sm"
          icon={<Play size={13} />}
          loading={busy === `${slot.slot}-restart`}
          onClick={() =>
            onAction(
              `${slot.slot}-restart`,
              () => api.apps.control(appName, slot.slot, 'restart'),
              `${slot.slot} 已重启`,
            )
          }
        >
          重启
        </Button>
        <Button
          size="sm"
          icon={<Square size={13} />}
          loading={busy === `${slot.slot}-stop`}
          onClick={() =>
            onAction(
              `${slot.slot}-stop`,
              () => api.apps.control(appName, slot.slot, 'stop'),
              `${slot.slot} 已停止`,
            )
          }
        >
          停止
        </Button>
        <Button size="sm" icon={<ScrollText size={13} />} onClick={onLogs}>
          日志
        </Button>
      </div>
    </Card>
  )
}

// ---------------------------------------------------------------- releases

function ReleasesCard({
  view,
  busy,
  onAction,
  onUpload,
  canarySlot,
}: {
  view: AppView
  busy: string | null
  onAction: (key: string, action: () => Promise<unknown>, message: string) => Promise<void>
  onUpload: () => void
  canarySlot: 'blue' | 'green'
}) {
  const [initialWeight, setInitialWeight] = useState(0)
  const [skipHealth, setSkipHealth] = useState(false)

  if (view.releases.length === 0) {
    return (
      <Card className="mt-4" title="版本">
        <EmptyState
          icon={<Rocket size={24} />}
          title="还没有上传任何版本"
          description="上传一个可执行文件，面板会把它放进版本目录、生成 systemd unit，并部署到空闲槽位。"
          action={
            <Button variant="primary" icon={<Upload size={14} />} onClick={onUpload}>
              上传新版本
            </Button>
          }
        />
      </Card>
    )
  }

  return (
    <Card
      className="mt-4"
      title="版本"
      description={`部署会进入 ${canarySlot} 槽位（当前的灰度槽位），不影响正在服务的稳定槽位`}
      bodyClassName="p-0"
    >
      <div className="flex flex-wrap items-center gap-4 border-b border-cc-border px-4 py-3">
        <Field label="部署后初始灰度权重" className="w-48">
          <select
            className="panel-input cursor-pointer"
            value={initialWeight}
            onChange={(e) => setInitialWeight(Number(e.target.value))}
          >
            {WEIGHT_STEPS.map((step) => (
              <option key={step} value={step}>
                {step}%{step === 0 ? '（先起来，不给流量）' : ''}
              </option>
            ))}
          </select>
        </Field>
        <div className="pt-4">
          <Toggle
            checked={skipHealth}
            onChange={setSkipHealth}
            label="跳过健康检查"
            hint="默认会等新实例的健康检查通过后再切流量"
          />
        </div>
      </div>

      <div className="overflow-x-auto">
        <table className="panel-table">
          <thead>
            <tr>
              <th>版本</th>
              <th className="w-28">大小</th>
              <th className="w-40">SHA256</th>
              <th className="w-36">上传</th>
              <th className="w-52 text-right">操作</th>
            </tr>
          </thead>
          <tbody>
            {view.releases.map((release) => {
              const runningIn = view.slots.filter((s) => s.release?.id === release.id)
              return (
                <tr key={release.id}>
                  <td>
                    <div className="font-mono text-xs text-cc-fg">{release.version}</div>
                    <div className="mt-0.5 flex flex-wrap items-center gap-1">
                      <span className="text-[11px] text-cc-faint">{release.filename}</span>
                      {runningIn.map((s) => (
                        <Badge key={s.slot} tone={s.is_active ? 'accent' : 'warning'}>
                          {s.slot}
                        </Badge>
                      ))}
                    </div>
                    {release.notes && (
                      <div className="mt-0.5 text-[11px] text-cc-muted">{release.notes}</div>
                    )}
                  </td>
                  <td className="text-xs text-cc-muted">{formatBytes(release.size)}</td>
                  <td>
                    <code className="text-[10px] text-cc-faint">{shortHash(release.sha256, 16)}</code>
                  </td>
                  <td className="text-xs text-cc-muted">
                    {formatRelative(release.created_at)}
                    <div className="text-[11px] text-cc-faint">{release.uploaded_by}</div>
                  </td>
                  <td>
                    <div className="flex items-center justify-end gap-1.5">
                      <Button
                        size="sm"
                        variant="primary"
                        icon={<Rocket size={13} />}
                        loading={busy === `deploy-${release.id}`}
                        onClick={() =>
                          onAction(
                            `deploy-${release.id}`,
                            () =>
                              api.apps.deploy(view.app.name, {
                                release_id: release.id,
                                canary_weight: initialWeight,
                                skip_health_check: skipHealth,
                              }),
                            `${release.version} 已部署到 ${canarySlot}`,
                          )
                        }
                      >
                        部署
                      </Button>
                      <Button
                        size="sm"
                        variant="ghost"
                        icon={<Trash2 size={13} />}
                        disabled={runningIn.length > 0}
                        title={runningIn.length > 0 ? '该版本正在运行，无法删除' : '删除'}
                        onClick={() =>
                          onAction(
                            `del-${release.id}`,
                            () => api.apps.deleteRelease(view.app.name, release.id),
                            '版本已删除',
                          )
                        }
                        aria-label="删除版本"
                      />
                    </div>
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>
    </Card>
  )
}

// ---------------------------------------------------------------- history

function DeploymentsCard({
  deployments,
  onShowLog,
}: {
  deployments: Deployment[]
  onShowLog: (log: string) => void
}) {
  if (deployments.length === 0) return null

  return (
    <Card className="mt-4" title="部署历史" bodyClassName="p-0">
      <div className="overflow-x-auto">
        <table className="panel-table">
          <thead>
            <tr>
              <th className="w-36">时间</th>
              <th className="w-20">槽位</th>
              <th className="w-24">结果</th>
              <th className="w-32">操作者</th>
              <th className="text-right">日志</th>
            </tr>
          </thead>
          <tbody>
            {deployments.map((d) => (
              <tr key={d.id}>
                <td className="text-xs text-cc-muted">{formatRelative(d.started_at)}</td>
                <td>
                  <span className={cn('text-xs font-medium', SLOT_COLORS[d.slot as 'blue' | 'green']?.text)}>
                    {d.slot}
                  </span>
                </td>
                <td>
                  <Badge
                    tone={d.status === 'success' ? 'success' : d.status === 'running' ? 'warning' : 'danger'}
                  >
                    {d.status === 'success' ? '成功' : d.status === 'running' ? '进行中' : '失败'}
                  </Badge>
                </td>
                <td className="text-xs text-cc-muted">{d.actor}</td>
                <td className="text-right">
                  <Button size="sm" variant="ghost" onClick={() => onShowLog(d.log)} disabled={!d.log}>
                    查看
                  </Button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </Card>
  )
}

// ---------------------------------------------------------------- modals

function UploadModal({
  open,
  appName,
  manageNginx,
  onClose,
  onDone,
}: {
  open: boolean
  appName: string
  manageNginx: boolean
  onClose: () => void
  onDone: () => void | Promise<void>
}) {
  const toast = useToast()
  const [file, setFile] = useState<File | null>(null)
  const [version, setVersion] = useState('')
  const [notes, setNotes] = useState('')
  const [entrypoint, setEntrypoint] = useState('')
  const [progress, setProgress] = useState(0)
  const [mode, setMode] = useState<'upload' | 'canary' | 'full'>('upload')
  const [canaryWeight, setCanaryWeight] = useState(5)
  const [status, setStatus] = useState('')
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    if (open && !manageNginx && mode === 'canary') setMode('upload')
  }, [open, manageNginx, mode])

  async function submit() {
    if (!file) return
    setBusy(true)
    setProgress(0)
    setStatus('正在上传新版本…')
    try {
      let release: Release
      try {
        release = await api.apps.upload(
          appName,
          file,
          version.trim(),
          notes.trim(),
          setProgress,
          entrypoint.trim(),
        )
      } catch (err) {
        toast.error(err instanceof Error ? err.message : '上传失败')
        return
      }

      if (mode !== 'upload') {
        try {
          setStatus(
            mode === 'canary'
              ? `正在部署到灰度槽位，准备接入 ${canaryWeight}% 流量…`
              : '正在部署到空闲槽位并等待健康检查…',
          )
          await api.apps.deploy(appName, {
            release_id: release.id,
            canary_weight: mode === 'canary' ? canaryWeight : 0,
          })
          if (mode === 'full') {
            setStatus('健康检查已通过，正在切换为稳定版本…')
            await api.apps.promote(appName)
          }
        } catch (err) {
          resetForm()
          await onDone()
          toast.error(
            `版本已上传，但发布流程停止：${err instanceof Error ? err.message : '部署失败'}。请查看部署记录后继续处理。`,
          )
          return
        }
      }

      const message =
        mode === 'canary'
          ? `${release.version} 已进入灰度，当前流量 ${canaryWeight}%`
          : mode === 'full'
            ? `${release.version} 已发布并切换为稳定版本`
            : '上传完成'
      toast.success(message)
      resetForm()
      await onDone()
    } finally {
      setBusy(false)
      setStatus('')
    }
  }

  function resetForm() {
    setFile(null)
    setVersion('')
    setNotes('')
    setEntrypoint('')
    setProgress(0)
    setMode('upload')
    setCanaryWeight(5)
  }

  return (
    <Modal
      open={open}
      onClose={onClose}
      title="上传新版本"
      description="把上传、灰度接入和全量切换串成一次发布流程"
      footer={
        <>
          <Button onClick={onClose} disabled={busy}>
            取消
          </Button>
          <Button variant="primary" loading={busy} onClick={submit} disabled={!file}>
            {mode === 'canary' ? '上传并灰度发布' : mode === 'full' ? '上传并全量发布' : '上传'}
          </Button>
        </>
      }
    >
      <div className="space-y-4">
        <Field label="可执行文件或 ZIP 安装包 *">
          <input
            type="file"
            onChange={(e) => {
              const picked = e.target.files?.[0] ?? null
              setFile(picked)
              if (!picked?.name.toLowerCase().endsWith('.zip')) setEntrypoint('')
              // Pre-fill a timestamp version so the common case is one click.
              if (picked && !version) {
                const now = new Date()
                const pad = (n: number) => String(n).padStart(2, '0')
                setVersion(
                  `${now.getFullYear()}${pad(now.getMonth() + 1)}${pad(now.getDate())}-${pad(now.getHours())}${pad(now.getMinutes())}${pad(now.getSeconds())}`,
                )
              }
            }}
            className="w-full cursor-pointer rounded-cc-sm border border-dashed border-cc-border bg-cc-subtle px-3 py-6 text-xs text-cc-muted file:mr-3 file:rounded-cc-xs file:border-0 file:bg-cc-accent file:px-3 file:py-1.5 file:text-xs file:text-cc-accent-fg"
          />
          {file && (
            <p className="mt-1.5 text-xs text-cc-muted">
              {file.name} · {formatBytes(file.size)}
            </p>
          )}
        </Field>

        {file?.name.toLowerCase().endsWith('.zip') && (
          <Field
            label="包内入口文件"
            hint="可留空自动识别；无法识别时请填写，例如 bin/server"
          >
            <Input
              value={entrypoint}
              onChange={(e) => setEntrypoint(e.target.value)}
              placeholder="bin/server"
              className="font-mono"
            />
          </Field>
        )}

        <Field label="版本号" hint="留空则用当前时间戳。字母、数字、点、下划线、连字符">
          <Input
            value={version}
            onChange={(e) => setVersion(e.target.value)}
            placeholder="v1.2.3"
            className="font-mono"
          />
        </Field>

        <Field label="备注">
          <Input
            value={notes}
            onChange={(e) => setNotes(e.target.value)}
            placeholder="修复了订单重复提交"
          />
        </Field>

        <Field label="发布方式" hint="上传成功后按选择继续执行；任何一步失败都会停止后续切流">
          <div className="grid gap-2 sm:grid-cols-3">
            {([
              ['upload', '仅上传', '保存到版本列表，稍后手动发布'],
              ['canary', '灰度发布', '部署并接入一部分线上流量'],
              ['full', '自动全量', '健康检查通过后切换稳定版本'],
            ] as const).map(([value, label, hint]) => {
              const disabled = value === 'canary' && !manageNginx
              return (
                <button
                  key={value}
                  type="button"
                  disabled={disabled || busy}
                  onClick={() => setMode(value)}
                  className={cn(
                    'rounded-cc-sm border p-3 text-left transition-colors',
                    mode === value
                      ? 'border-cc-accent bg-cc-accent-subtle'
                      : 'border-cc-border bg-cc-panel hover:border-cc-border-strong',
                    disabled && 'cursor-not-allowed opacity-45',
                  )}
                >
                  <span className="block text-xs font-medium text-cc-fg">{label}</span>
                  <span className="mt-1 block text-[11px] leading-relaxed text-cc-muted">
                    {disabled ? '需要开启 nginx 托管' : hint}
                  </span>
                </button>
              )
            })}
          </div>
        </Field>

        {mode === 'canary' && (
          <Field label="初始灰度流量" hint="发布完成后可继续在应用详情逐步调整并最终提升">
            <Select
              value={canaryWeight}
              onChange={(event) => setCanaryWeight(Number(event.target.value))}
            >
              {[1, 5, 10, 25, 50].map((weight) => (
                <option key={weight} value={weight}>
                  {weight}%
                </option>
              ))}
            </Select>
          </Field>
        )}

        {mode !== 'upload' && (
          <ol className="grid grid-cols-3 gap-2 rounded-cc-sm border border-cc-border bg-cc-subtle p-3">
            {[
              ['1', '上传版本'],
              ['2', '部署并探活'],
              ['3', mode === 'canary' ? `接入 ${canaryWeight}% 流量` : '切换稳定版本'],
            ].map(([number, label]) => (
              <li key={number} className="flex min-w-0 items-center gap-2">
                <span className="flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-cc-accent text-[10px] font-medium text-cc-accent-fg">
                  {number}
                </span>
                <span className="truncate text-[11px] text-cc-muted">{label}</span>
              </li>
            ))}
          </ol>
        )}

        {busy && (
          <div>
            <div className="h-1.5 overflow-hidden rounded-full bg-cc-sunken">
              <div
                className="h-full bg-cc-accent transition-all"
                style={{ width: `${progress}%` }}
              />
            </div>
            <p className="mt-1 text-xs text-cc-muted">
              {status === '正在上传新版本…' ? `已上传 ${progress}%` : status}
            </p>
          </div>
        )}
      </div>
    </Modal>
  )
}

function SettingsModal({
  open,
  view,
  onClose,
  onSaved,
  onDeleted,
}: {
  open: boolean
  view: AppView
  onClose: () => void
  onSaved: () => void | Promise<void>
  onDeleted: () => void
}) {
  const toast = useToast()
  const { app } = view
  const [busy, setBusy] = useState(false)
  const [form, setForm] = useState({
    description: app.description,
    domain: app.domain,
    exec_args: app.exec_args,
    env: app.env,
    workdir: app.workdir,
    port_env: app.port_env,
    health_path: app.health_path,
    upstream_name: app.upstream_name,
    canary_header: app.canary_header,
    manage_nginx: app.manage_nginx,
  })

  // Reopening the dialog after a save elsewhere should show current values.
  useEffect(() => {
    if (!open) return
    setForm({
      description: app.description,
      domain: app.domain,
      exec_args: app.exec_args,
      env: app.env,
      workdir: app.workdir,
      port_env: app.port_env,
      health_path: app.health_path,
      upstream_name: app.upstream_name,
      canary_header: app.canary_header,
      manage_nginx: app.manage_nginx,
    })
  }, [open, app])

  const set = <K extends keyof typeof form,>(key: K, value: (typeof form)[K]) =>
    setForm((prev) => ({ ...prev, [key]: value }))

  async function save() {
    setBusy(true)
    try {
      const result = await api.apps.update(app.name, form)
      if (result.nginx_warning) toast.error('配置已保存，但 nginx 更新失败', result.nginx_warning)
      else toast.success('已保存。下次部署时生效于 unit 文件')
      await onSaved()
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '保存失败')
    } finally {
      setBusy(false)
    }
  }

  async function remove() {
    const purge = window.confirm(
      `删除应用 ${app.name}？\n\n会停止并移除两个槽位的 systemd unit，以及面板生成的 nginx 配置。\n\n点击"确定"同时删除已上传的二进制文件，点击"取消"则保留它们。`,
    )
    if (!window.confirm(`最后确认：真的要删除 ${app.name} 吗？`)) return

    setBusy(true)
    try {
      const result = await api.apps.remove(app.name, purge)
      if (result.warning) toast.error('应用已删除，但清理时有问题', result.warning)
      else toast.success('应用已删除')
      onDeleted()
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '删除失败')
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={`${app.name} 设置`}
      description={`蓝槽位 :${app.blue_port} · 绿槽位 :${app.green_port}（端口固定，不可更改）`}
      width="max-w-2xl"
      footer={
        <>
          <Button variant="danger" onClick={remove} disabled={busy} className="mr-auto">
            删除应用
          </Button>
          <Button onClick={onClose}>取消</Button>
          <Button variant="primary" loading={busy} onClick={save}>
            保存
          </Button>
        </>
      }
    >
      <div className="grid gap-4 sm:grid-cols-2">
        <Field label="描述">
          <Input value={form.description} onChange={(e) => set('description', e.target.value)} />
        </Field>
        <Field label="域名">
          <Input
            value={form.domain}
            onChange={(e) => set('domain', e.target.value)}
            className="font-mono"
          />
        </Field>
        <Field label="upstream 名称">
          <Input
            value={form.upstream_name}
            onChange={(e) => set('upstream_name', e.target.value)}
            className="font-mono"
          />
        </Field>
        <Field label="端口环境变量">
          <Input
            value={form.port_env}
            onChange={(e) => set('port_env', e.target.value)}
            className="font-mono"
          />
        </Field>
        <Field label="健康检查路径">
          <Input
            value={form.health_path}
            onChange={(e) => set('health_path', e.target.value)}
            className="font-mono"
          />
        </Field>
        <Field label="灰度请求头">
          <Input
            value={form.canary_header}
            onChange={(e) => set('canary_header', e.target.value)}
            className="font-mono"
          />
        </Field>
        <Field label="启动参数" className="sm:col-span-2">
          <Input
            value={form.exec_args}
            onChange={(e) => set('exec_args', e.target.value)}
            className="font-mono"
          />
        </Field>
        <Field label="工作目录" className="sm:col-span-2">
          <Input
            value={form.workdir}
            onChange={(e) => set('workdir', e.target.value)}
            className="font-mono"
          />
        </Field>
        <Field
          label="环境变量"
          hint="每行一个 KEY=VALUE。修改后需要重启对应槽位才会生效"
          className="sm:col-span-2"
        >
          <Textarea value={form.env} onChange={(e) => set('env', e.target.value)} rows={5} />
        </Field>
        <div className="sm:col-span-2">
          <Toggle
            checked={form.manage_nginx}
            onChange={(v) => set('manage_nginx', v)}
            label="由面板托管 nginx 配置"
            hint={view.nginx_file ? `文件：${view.nginx_file}` : undefined}
          />
        </div>
      </div>
    </Modal>
  )
}

function LogsModal({
  appName,
  slot,
  onClose,
}: {
  appName: string
  slot: 'blue' | 'green' | null
  onClose: () => void
}) {
  const [lines, setLines] = useState(300)
  const logs = useResource(
    () => api.apps.logs(appName, slot ?? 'blue', lines),
    [appName, slot, lines],
    { enabled: slot !== null, pollMs: 5000 },
  )

  return (
    <Modal
      open={slot !== null}
      onClose={onClose}
      title={`${appName} · ${slot} 日志`}
      description="来自 journald，每 5 秒自动刷新"
      width="max-w-4xl"
    >
      <div className="mb-3 flex items-center gap-2">
        {[100, 300, 1000, 3000].map((n) => (
          <Button
            key={n}
            size="sm"
            variant={lines === n ? 'primary' : 'outline'}
            onClick={() => setLines(n)}
          >
            {n} 行
          </Button>
        ))}
        <FileCode2 size={13} className="ml-auto text-cc-faint" />
      </div>
      {logs.initial ? (
        <Loading />
      ) : (
        <>
          {logs.data?.error && <ErrorNote>{logs.data.error}</ErrorNote>}
          <Output text={logs.data?.logs || '（暂无日志）'} className="max-h-[55vh]" />
        </>
      )}
    </Modal>
  )
}
