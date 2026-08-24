import { ArrowRight, FileArchive, Package, Plus } from 'lucide-react'
import { useState } from 'react'
import { Link } from 'react-router-dom'

import { Page } from '@/components/Layout'
import { SlotBadge, WeightBar } from '@/components/SlotBits'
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
  Textarea,
  Toggle,
} from '@/components/ui'
import { api, type AppView, type Release } from '@/lib/api'
import { formatBytes } from '@/lib/format'
import { useToast } from '@/lib/toast'
import { useResource } from '@/lib/useResource'

export default function AppsPage() {
  const apps = useResource(() => api.apps.list(), [], { pollMs: 10000 })
  const [showCreate, setShowCreate] = useState(false)

  if (apps.initial) return <Loading />

  const list = apps.data?.apps ?? []

  return (
    <Page
      title="服务部署"
      wide
      description="每个应用有蓝绿两个槽位常驻运行，新版本先部署到空闲槽位，再按百分比把流量切过去。"
      actions={
        <Button variant="primary" icon={<Plus size={14} />} onClick={() => setShowCreate(true)}>
          新建应用
        </Button>
      }
    >
      {apps.error && <ErrorNote>{apps.error}</ErrorNote>}

      {list.length === 0 ? (
        <Card>
          <EmptyState
            icon={<Package size={26} />}
            title="还没有应用"
            description="新建一个应用后，面板会为它分配蓝绿两个端口、生成 systemd unit，并托管对应的 nginx upstream。"
            action={
              <Button variant="primary" icon={<Plus size={14} />} onClick={() => setShowCreate(true)}>
                新建应用
              </Button>
            }
          />
        </Card>
      ) : (
        <div className="grid gap-3">
          {list.map((view) => (
            <AppRow key={view.app.id} view={view} />
          ))}
        </div>
      )}

      <CreateAppModal
        open={showCreate}
        onClose={() => setShowCreate(false)}
        onCreated={async () => {
          setShowCreate(false)
          await apps.reload()
        }}
      />
    </Page>
  )
}

function AppRow({ view }: { view: AppView }) {
  const { app, slots } = view
  const canary = slots.find((s) => !s.is_active)
  const stable = slots.find((s) => s.is_active)

  return (
    <Link
      to={`/apps/${encodeURIComponent(app.name)}`}
      className="panel-card block p-4 transition-colors hover:border-cc-border-strong"
    >
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <div className="flex items-center gap-2">
            <span className="text-sm font-medium text-cc-fg">{app.name}</span>
            {app.canary_weight > 0 && <Badge tone="warning">灰度中 {app.canary_weight}%</Badge>}
            {!app.manage_nginx && <Badge>未托管 nginx</Badge>}
          </div>
          <p className="mt-0.5 truncate text-xs text-cc-muted">
            {app.description || app.domain || `upstream ${app.upstream_name}`}
          </p>
        </div>
        <ArrowRight size={15} className="mt-1 shrink-0 text-cc-faint" />
      </div>

      <div className="mt-3">
        <WeightBar
          stableSlot={app.active_slot}
          canaryWeight={app.canary_weight}
          stableVersion={stable?.release?.version}
          canaryVersion={canary?.release?.version}
        />
      </div>

      <div className="mt-3 flex flex-wrap gap-2">
        {slots.map((slot) => (
          <SlotBadge key={slot.slot} slot={slot} />
        ))}
      </div>
    </Link>
  )
}

function CreateAppModal({
  open,
  onClose,
  onCreated,
}: {
  open: boolean
  onClose: () => void
  onCreated: () => void | Promise<void>
}) {
  const toast = useToast()
  const [busy, setBusy] = useState(false)
  const [file, setFile] = useState<File | null>(null)
  const [version, setVersion] = useState('')
  const [entrypoint, setEntrypoint] = useState('')
  const [progress, setProgress] = useState(0)
  const [autoStart, setAutoStart] = useState(false)
  const [status, setStatus] = useState('')
  const [form, setForm] = useState({
    name: '',
    description: '',
    domain: '',
    exec_args: '',
    env: '',
    workdir: '',
    port_env: 'PORT',
    health_path: '/healthz',
    upstream_name: '',
    canary_header: 'X-Canary',
    manage_nginx: true,
  })

  const set = <K extends keyof typeof form,>(key: K, value: (typeof form)[K]) =>
    setForm((prev) => ({ ...prev, [key]: value }))

  async function submit() {
    setBusy(true)
    setProgress(0)
    setStatus('正在创建应用…')
    try {
      try {
        await api.apps.create(form)
      } catch (err) {
        toast.error(err instanceof Error ? err.message : '创建失败')
        return
      }

      if (file) {
        let release: Release
        try {
          setStatus('正在上传首个版本…')
          release = await api.apps.upload(
            form.name.trim().toLowerCase(),
            file,
            version.trim(),
            '创建应用时上传',
            setProgress,
            entrypoint.trim(),
          )
        } catch (err) {
          await onCreated()
          toast.error(
            `应用已创建，但安装包上传失败：${err instanceof Error ? err.message : '上传失败'}`,
          )
          return
        }

        if (autoStart) {
          try {
            setStatus('正在启动首个版本并等待健康检查…')
            await api.apps.deploy(form.name.trim().toLowerCase(), {
              release_id: release.id,
              canary_weight: 0,
            })
            setStatus('正在设置为稳定版本…')
            await api.apps.promote(form.name.trim().toLowerCase())
          } catch (err) {
            await onCreated()
            toast.error(
              `应用和版本已创建，但自动启动失败：${err instanceof Error ? err.message : '部署失败'}。请在应用详情查看部署记录。`,
            )
            return
          }
        }
      }

      await onCreated()
      toast.success(
        file
          ? autoStart
            ? '应用已创建，首个版本已启动'
            : '应用和安装包已创建'
          : '应用已创建',
      )
      setFile(null)
      setVersion('')
      setEntrypoint('')
      setProgress(0)
      setAutoStart(false)
    } finally {
      setBusy(false)
      setStatus('')
    }
  }

  return (
    <Modal
      open={open}
      onClose={onClose}
      title="新建应用"
      description="面板会自动分配两个空闲端口作为蓝绿槽位"
      width="max-w-2xl"
      footer={
        <>
          <Button onClick={onClose} disabled={busy}>
            取消
          </Button>
          <Button variant="primary" loading={busy} onClick={submit} disabled={!form.name.trim()}>
            {file ? (autoStart ? '创建并启动' : '创建并上传') : '创建'}
          </Button>
        </>
      }
    >
      <div className="grid gap-4 sm:grid-cols-2">
        <Field
          label="应用名 *"
          hint="小写字母、数字、连字符；会用于 systemd unit 名和 nginx 文件名"
        >
          <Input
            value={form.name}
            onChange={(e) => set('name', e.target.value)}
            placeholder="my-api"
            className="font-mono"
            autoFocus
          />
        </Field>

        <Field label="描述">
          <Input
            value={form.description}
            onChange={(e) => set('description', e.target.value)}
            placeholder="订单服务"
          />
        </Field>

        <div className="sm:col-span-2 rounded-cc-sm border border-cc-border bg-cc-subtle p-3">
          <div className="mb-3 flex items-start gap-2">
            <FileArchive size={16} className="mt-0.5 shrink-0 text-cc-accent" />
            <div>
              <p className="text-xs font-medium text-cc-fg">ZIP 安装包（可选）</p>
              <p className="mt-0.5 text-xs leading-relaxed text-cc-muted">
                创建完成后直接上传为首个版本；可只保存版本，也可以自动启动。
              </p>
            </div>
          </div>
          <input
            type="file"
            accept=".zip,application/zip,application/x-zip-compressed"
            disabled={busy}
            onChange={(event) => {
              const picked = event.target.files?.[0] ?? null
              setFile(picked)
              if (picked && !version) setVersion(timestampVersion())
              if (!picked) {
                setProgress(0)
                setAutoStart(false)
              }
            }}
            className="w-full cursor-pointer rounded-cc-sm border border-dashed border-cc-border bg-cc-panel px-3 py-4 text-xs text-cc-muted file:mr-3 file:rounded-cc-xs file:border-0 file:bg-cc-accent file:px-3 file:py-1.5 file:text-xs file:text-cc-accent-fg disabled:cursor-not-allowed disabled:opacity-60"
          />
          {file && (
            <p className="mt-1.5 text-xs text-cc-muted">
              {file.name} · {formatBytes(file.size)}
            </p>
          )}

          {file && (
            <div className="mt-3 grid gap-3 sm:grid-cols-2">
              <Field label="首个版本号" hint="留空则使用当前时间戳">
                <Input
                  value={version}
                  onChange={(event) => setVersion(event.target.value)}
                  placeholder="v1.0.0"
                  className="font-mono"
                />
              </Field>
              <Field label="包内入口文件" hint="可留空自动识别；无法识别时会提示">
                <Input
                  value={entrypoint}
                  onChange={(event) => setEntrypoint(event.target.value)}
                  placeholder="bin/server"
                  className="font-mono"
                />
              </Field>
            </div>
          )}

          {file && (
            <div className="mt-3 border-t border-cc-border pt-3">
              <Toggle
                checked={autoStart}
                onChange={setAutoStart}
                label="上传后自动启动首个版本"
                hint="部署到空闲槽位，健康检查通过后设置为稳定版本"
              />
            </div>
          )}

          {busy && file && (
            <div className="mt-3">
              <div className="h-1.5 overflow-hidden rounded-full bg-cc-sunken">
                <div
                  className="h-full bg-cc-accent transition-all"
                  style={{ width: `${progress}%` }}
                />
              </div>
              <p className="mt-1 text-xs text-cc-muted">
                {status === '正在上传首个版本…' ? `已上传 ${progress}%` : status}
              </p>
            </div>
          )}
        </div>

        <Field label="域名" hint="填了就由面板生成完整的 server 块；留空则只生成 upstream">
          <Input
            value={form.domain}
            onChange={(e) => set('domain', e.target.value)}
            placeholder="api.example.com"
            className="font-mono"
          />
        </Field>

        <Field label="upstream 名称" hint="留空则用 <应用名>_backend">
          <Input
            value={form.upstream_name}
            onChange={(e) => set('upstream_name', e.target.value)}
            placeholder="自动生成"
            className="font-mono"
          />
        </Field>

        <Field
          label="端口环境变量"
          hint="面板把分配到的端口通过这个变量传给你的程序"
        >
          <Input
            value={form.port_env}
            onChange={(e) => set('port_env', e.target.value)}
            className="font-mono"
          />
        </Field>

        <Field label="健康检查路径" hint="留空则部署后不做探活，直接切流量">
          <Input
            value={form.health_path}
            onChange={(e) => set('health_path', e.target.value)}
            placeholder="/healthz"
            className="font-mono"
          />
        </Field>

        <Field label="启动参数" hint="追加在二进制路径之后">
          <Input
            value={form.exec_args}
            onChange={(e) => set('exec_args', e.target.value)}
            placeholder="--config /etc/my-api.yaml"
            className="font-mono"
          />
        </Field>

        <Field label="工作目录" hint="留空则用二进制所在目录">
          <Input
            value={form.workdir}
            onChange={(e) => set('workdir', e.target.value)}
            placeholder="/var/lib/my-api"
            className="font-mono"
          />
        </Field>

        <Field
          label="环境变量"
          hint="每行一个 KEY=VALUE，会写入 systemd 的 EnvironmentFile"
          className="sm:col-span-2"
        >
          <Textarea
            value={form.env}
            onChange={(e) => set('env', e.target.value)}
            rows={4}
            placeholder={'LOG_LEVEL=info\nDATABASE_URL=postgres://…'}
          />
        </Field>

        <Field
          label="灰度请求头"
          hint="带上这个头的请求会强制打到灰度实例，方便上线前定向验证。仅在面板托管 server 块时生效"
        >
          <Input
            value={form.canary_header}
            onChange={(e) => set('canary_header', e.target.value)}
            placeholder="X-Canary"
            className="font-mono"
          />
        </Field>

        <div className="flex items-end pb-1">
          <Toggle
            checked={form.manage_nginx}
            onChange={(v) => set('manage_nginx', v)}
            label="由面板托管 nginx 配置"
            hint="关闭后不会生成 upstream，也就无法调整灰度权重"
          />
        </div>
      </div>
    </Modal>
  )
}

function timestampVersion() {
  const now = new Date()
  const pad = (value: number) => String(value).padStart(2, '0')
  return `${now.getFullYear()}${pad(now.getMonth() + 1)}${pad(now.getDate())}-${pad(now.getHours())}${pad(now.getMinutes())}${pad(now.getSeconds())}`
}
