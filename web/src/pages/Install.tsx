import { CheckCircle2, Download, PackageCheck, RefreshCw, ShieldAlert } from 'lucide-react'
import { useEffect, useMemo, useState } from 'react'

import { Page } from '@/components/Layout'
import { Badge, Button, Card, ErrorNote, Input, Loading, Modal, Output } from '@/components/ui'
import { api, type InstallerPackage, type InstallJob } from '@/lib/api'
import { formatRelative } from '@/lib/format'
import { useToast } from '@/lib/toast'
import { useResource } from '@/lib/useResource'

export default function InstallPage() {
  const toast = useToast()
  const resource = useResource(() => api.system.installers(), [])
  const [selected, setSelected] = useState<InstallerPackage | null>(null)
  const [confirmation, setConfirmation] = useState('')
  const [busy, setBusy] = useState(false)
  const [activeJob, setActiveJob] = useState<InstallJob | null>(null)

  const running = useMemo(
    () => resource.data?.jobs.some((job) => job.status === 'pending' || job.status === 'running'),
    [resource.data?.jobs],
  )

  useEffect(() => {
    if (!running) return
    const timer = window.setInterval(() => void resource.reload(), 2000)
    return () => window.clearInterval(timer)
  }, [running, resource.reload])

  useEffect(() => {
    if (!activeJob || !resource.data) return
    const updated = resource.data.jobs.find((job) => job.id === activeJob.id)
    if (updated) setActiveJob(updated)
  }, [resource.data, activeJob?.id])

  async function install() {
    if (!selected) return
    setBusy(true)
    try {
      const job = await api.system.install(selected.id, confirmation)
      setActiveJob(job)
      setSelected(null)
      setConfirmation('')
      toast.success(`${job.package_name} 安装任务已开始`)
      await resource.reload()
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '启动安装失败')
    } finally {
      setBusy(false)
    }
  }

  if (resource.initial) return <Loading />
  const data = resource.data

  return (
    <Page
      title="快捷安装"
      description="使用系统软件包管理器安装常用服务。每次执行前都会展示完整命令并要求手动确认。"
      actions={
        <Button size="sm" icon={<RefreshCw size={14} />} onClick={() => void resource.reload()}>
          刷新状态
        </Button>
      }
    >
      <div className="space-y-4">
        {resource.error && <ErrorNote>{resource.error}</ErrorNote>}
        {!data?.enabled && (
          <div className="flex items-start gap-2 rounded-cc-sm border border-cc-warning/30 bg-cc-warning-subtle px-3 py-3 text-xs leading-relaxed text-cc-warning">
            <ShieldAlert size={15} className="mt-px shrink-0" />
            快捷安装默认关闭。请先到「设置 → 功能开关」启用，确认 Panel 进程以 root 身份运行。
          </div>
        )}
        {!data?.manager && (
          <ErrorNote>当前系统未检测到 apt、dnf、yum 或 apk；快捷安装仅支持常见 Linux 发行版。</ErrorNote>
        )}

        <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
          {(data?.packages ?? []).map((pkg) => (
            <Card key={pkg.id} className="h-full" bodyClassName="flex h-full flex-col gap-4">
              <div className="flex items-start justify-between gap-3">
                <div>
                  <h2 className="text-sm font-medium text-cc-fg">{pkg.name}</h2>
                  <p className="mt-1 text-xs leading-relaxed text-cc-muted">{pkg.description}</p>
                </div>
                {pkg.installed ? (
                  <Badge tone="success"><CheckCircle2 size={11} />已安装</Badge>
                ) : (
                  <Badge>未检测到</Badge>
                )}
              </div>
              <code className="block break-all rounded-cc-sm bg-cc-sunken px-2.5 py-2 text-[11px] leading-relaxed text-cc-muted">
                {pkg.command || '当前系统不可用'}
              </code>
              <Button
                className="mt-auto w-full"
                variant="primary"
                icon={pkg.installed ? <PackageCheck size={14} /> : <Download size={14} />}
                disabled={!data?.enabled || !pkg.available}
                onClick={() => {
                  setSelected(pkg)
                  setConfirmation('')
                }}
              >
                {pkg.installed ? '重新安装' : '安装'}
              </Button>
            </Card>
          ))}
        </div>

        <Card title="安装记录" description="执行输出最多保留 256 KiB" bodyClassName="p-0">
          {(data?.jobs.length ?? 0) === 0 ? (
            <p className="px-4 py-10 text-center text-xs text-cc-muted">暂无安装记录</p>
          ) : (
            <div className="overflow-x-auto">
              <table className="panel-table">
                <thead><tr><th>任务</th><th>软件</th><th>状态</th><th>开始时间</th><th>退出码</th></tr></thead>
                <tbody>
                  {data?.jobs.map((job) => (
                    <tr key={job.id} className="cursor-pointer" onClick={() => setActiveJob(job)}>
                      <td className="font-mono text-xs">#{job.id}</td>
                      <td>{job.package_name}</td>
                      <td><JobBadge status={job.status} /></td>
                      <td className="text-xs text-cc-muted">{formatRelative(job.started_at ?? job.created_at)}</td>
                      <td className="font-mono text-xs">{job.exit_code ?? '—'}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Card>
      </div>

      <Modal
        open={selected !== null}
        onClose={() => !busy && setSelected(null)}
        title={`安装 ${selected?.name ?? ''}`}
        description="请核对命令，并输入下面的确认文字。安装会在后台执行。"
        footer={
          <>
            <Button variant="ghost" onClick={() => setSelected(null)} disabled={busy}>取消</Button>
            <Button variant="primary" loading={busy} disabled={confirmation !== selected?.confirm} onClick={install}>
              确认执行
            </Button>
          </>
        }
      >
        <div className="space-y-4">
          <Output text={selected?.command ?? ''} />
          <div>
            <p className="mb-1.5 text-xs text-cc-muted">输入 <code className="text-cc-fg">{selected?.confirm}</code></p>
            <Input value={confirmation} onChange={(e) => setConfirmation(e.target.value)} className="font-mono" autoFocus />
          </div>
        </div>
      </Modal>

      <Modal
        open={activeJob !== null}
        onClose={() => setActiveJob(null)}
        title={activeJob ? `${activeJob.package_name} · 任务 #${activeJob.id}` : '安装任务'}
        footer={<Button onClick={() => setActiveJob(null)}>关闭</Button>}
        width="max-w-3xl"
      >
        {activeJob && (
          <div className="space-y-3">
            <div className="flex items-center gap-2"><JobBadge status={activeJob.status} /><span className="text-xs text-cc-muted">退出码 {activeJob.exit_code ?? '—'}</span></div>
            <Output text={activeJob.output || (activeJob.status === 'running' ? '安装正在执行，等待输出…' : '暂无输出')} className="max-h-[55vh]" />
          </div>
        )}
      </Modal>
    </Page>
  )
}

function JobBadge({ status }: { status: InstallJob['status'] }) {
  const content = {
    pending: ['warning', '等待中'], running: ['accent', '执行中'], success: ['success', '成功'], failed: ['danger', '失败'],
  }[status] as ['warning' | 'accent' | 'success' | 'danger', string]
  return <Badge tone={content[0]}>{content[1]}</Badge>
}
