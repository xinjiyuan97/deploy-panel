import { Activity, FileText, Pause, Play, RefreshCw, RotateCw } from 'lucide-react'
import { useCallback, useEffect, useState } from 'react'

import { Page } from '@/components/Layout'
import { Badge, Button, Card, ErrorNote, Loading, Output, Select } from '@/components/ui'
import { api, type NginxLogs } from '@/lib/api'
import { formatBytes, formatRelative } from '@/lib/format'
import { useResource } from '@/lib/useResource'

export default function NginxMonitorPage() {
  const status = useResource(() => api.nginx.status(), [])
  const [kind, setKind] = useState<NginxLogs['kind']>('error')
  const [lines, setLines] = useState(200)
  const [logs, setLogs] = useState<NginxLogs | null>(null)
  const [logError, setLogError] = useState('')
  const [live, setLive] = useState(true)
  const [loadingLogs, setLoadingLogs] = useState(false)

  const loadLogs = useCallback(async () => {
    setLoadingLogs(true)
    try {
      setLogs(await api.nginx.logs(kind, lines))
      setLogError('')
    } catch (err) {
      setLogError(err instanceof Error ? err.message : '读取日志失败')
    } finally {
      setLoadingLogs(false)
    }
  }, [kind, lines])

  useEffect(() => { void loadLogs() }, [loadLogs])
  useEffect(() => {
    if (!live) return
    const timer = window.setInterval(() => {
      void status.reload()
      void loadLogs()
    }, 5000)
    return () => window.clearInterval(timer)
  }, [live, loadLogs, status.reload])

  if (status.initial) return <Loading />
  const data = status.data
  const running = data?.active_state === 'active'

  return (
    <Page
      title="Nginx 运行监控"
      description="查看 systemd 运行状态、配置校验结果，以及 access/error/journal 日志。"
      wide
      actions={
        <>
          <Button size="sm" icon={live ? <Pause size={14} /> : <Play size={14} />} onClick={() => setLive((value) => !value)}>
            {live ? '暂停轮询' : '继续轮询'}
          </Button>
          <Button size="sm" icon={<RefreshCw size={14} />} onClick={() => { void status.reload(); void loadLogs() }}>
            立即刷新
          </Button>
        </>
      }
    >
      <div className="space-y-4">
        {status.error && <ErrorNote>{status.error}</ErrorNote>}
        <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
          <Metric title="服务状态" value={running ? '运行中' : data?.active_state || '未知'} badge={running ? 'success' : 'danger'} hint={data?.sub_state || data?.error} />
          <Metric title="配置校验" value={data?.config_ok ? '通过' : '失败'} badge={data?.config_ok ? 'success' : 'danger'} hint={data?.version || '未检测到 nginx'} />
          <Metric title="主进程" value={data?.main_pid ? String(data.main_pid) : '—'} hint={`重启次数 ${data?.restarts ?? 0}`} />
          <Metric title="内存" value={data?.memory_bytes ? formatBytes(data.memory_bytes) : '—'} hint={data?.checked_at ? `${formatRelative(data.checked_at)}检查` : undefined} />
        </div>

        {data?.config_test && <Card title="nginx -t"><Output text={data.config_test} /></Card>}

        <Card
          title={<span className="flex items-center gap-2"><FileText size={14} />日志</span>}
          description={logs?.source || '日志路径固定在 nginx 默认目录，接口不接受任意文件路径'}
          actions={
            <div className="flex items-center gap-2">
              <Select value={kind} onChange={(e) => setKind(e.target.value as NginxLogs['kind'])} className="h-8 w-28 text-xs">
                <option value="error">error.log</option><option value="access">access.log</option><option value="journal">journal</option>
              </Select>
              <Select value={lines} onChange={(e) => setLines(Number(e.target.value))} className="h-8 w-24 text-xs">
                <option value={100}>100 行</option><option value={200}>200 行</option><option value={500}>500 行</option><option value={1000}>1000 行</option>
              </Select>
              <Button size="sm" variant="ghost" icon={<RotateCw size={13} className={loadingLogs ? 'animate-spin' : ''} />} onClick={() => void loadLogs()} aria-label="刷新日志" />
            </div>
          }
        >
          {logError ? <ErrorNote>{logError}</ErrorNote> : (
            <Output text={logs?.content || '暂无日志'} className="h-[32rem] max-h-[60vh]" />
          )}
        </Card>
      </div>
    </Page>
  )
}

function Metric({ title, value, hint, badge }: { title: string; value: string; hint?: string; badge?: 'success' | 'danger' }) {
  return (
    <Card bodyClassName="space-y-1.5">
      <div className="flex items-center justify-between text-xs text-cc-muted"><span>{title}</span><Activity size={13} /></div>
      <div className="flex items-center gap-2 text-base font-semibold text-cc-fg">{value}{badge && <Badge tone={badge}>{badge === 'success' ? '正常' : '异常'}</Badge>}</div>
      {hint && <p className="truncate text-[11px] text-cc-faint" title={hint}>{hint}</p>}
    </Card>
  )
}
