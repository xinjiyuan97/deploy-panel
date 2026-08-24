import { AlertTriangle, CheckCircle2, Clock, Cpu, HardDrive, Package } from 'lucide-react'
import type { ReactNode } from 'react'
import { Link } from 'react-router-dom'

import { Page } from '@/components/Layout'
import { Badge, Card, ErrorNote, Loading, Output, cn } from '@/components/ui'
import { api } from '@/lib/api'
import { formatBytes, formatDuration, formatRelative } from '@/lib/format'
import { useResource } from '@/lib/useResource'

export default function DashboardPage() {
  const overview = useResource((signal) => api.system.overview(signal), [], { pollMs: 15000 })

  if (overview.initial) return <Loading />
  if (!overview.data) {
    return (
      <Page title="总览">
        <ErrorNote>{overview.error}</ErrorNote>
      </Page>
    )
  }

  const data = overview.data

  return (
    <Page
      title="总览"
      // Uptime comes from /proc, which does not exist everywhere. "已运行 —"
      // reads like a bug; omitting the clause reads like the fact is unavailable.
      description={
        [
          data.hostname,
          `${data.platform}/${data.arch}`,
          data.uptime_seconds > 0 ? `已运行 ${formatDuration(data.uptime_seconds)}` : null,
        ]
          .filter(Boolean)
          .join(' · ')
      }
    >
      {data.warnings.length > 0 && (
        <div className="mb-4 space-y-2">
          {data.warnings.map((warning) => (
            <div
              key={warning}
              className="flex items-start gap-2 rounded-cc-sm border border-cc-warning/30 bg-cc-warning-subtle px-3 py-2 text-xs leading-relaxed text-cc-warning"
            >
              <AlertTriangle size={14} className="mt-px shrink-0" />
              <span>{warning}</span>
            </div>
          ))}
        </div>
      )}

      <div className="mb-4 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <StatTile
          icon={<Package size={15} />}
          label="应用"
          value={String(data.counts.apps ?? 0)}
          note={
            (data.counts.canarying ?? 0) > 0
              ? `${data.counts.canarying} 个正在灰度`
              : '全部流量在稳定槽位'
          }
          tone={(data.counts.canarying ?? 0) > 0 ? 'warning' : 'neutral'}
          to="/apps"
        />
        <StatTile
          icon={<Clock size={15} />}
          label="定时任务"
          value={String(data.counts.cron_jobs ?? 0)}
          note={
            (data.counts.cron_failing ?? 0) > 0
              ? `${data.counts.cron_failing} 个最近一次失败`
              : '最近一次执行均成功'
          }
          tone={(data.counts.cron_failing ?? 0) > 0 ? 'danger' : 'neutral'}
          to="/cron"
        />
        <StatTile
          icon={<Cpu size={15} />}
          label="内存"
          value={data.memory.available ? `${data.memory.percent.toFixed(0)}%` : '—'}
          note={
            data.memory.available
              ? `${formatBytes(data.memory.used_bytes)} / ${formatBytes(data.memory.total_bytes)}`
              : '当前平台不支持'
          }
          tone={data.memory.percent > 90 ? 'danger' : data.memory.percent > 75 ? 'warning' : 'neutral'}
        />
        <StatTile
          icon={<HardDrive size={15} />}
          label="磁盘"
          value={data.disk.available ? `${data.disk.percent.toFixed(0)}%` : '—'}
          note={
            data.disk.available
              ? `${formatBytes(data.disk.used_bytes)} / ${formatBytes(data.disk.total_bytes)}`
              : '无法读取'
          }
          tone={data.disk.percent > 90 ? 'danger' : data.disk.percent > 80 ? 'warning' : 'neutral'}
        />
      </div>

      <div className="grid gap-4 lg:grid-cols-2">
        <Card
          title="Nginx"
          description={data.nginx_version || '未检测到 nginx'}
          actions={
            data.nginx_ok ? (
              <Badge tone="success">
                <CheckCircle2 size={12} /> 配置正常
              </Badge>
            ) : (
              <Badge tone="danger">
                <AlertTriangle size={12} /> 配置有问题
              </Badge>
            )
          }
        >
          <Output text={data.nginx_test || '（nginx -t 无输出）'} className="max-h-40" />
          <Link
            to="/nginx/config"
            className="mt-3 inline-block text-xs text-cc-accent hover:underline"
          >
            打开配置管理 →
          </Link>
        </Card>

        <Card title="系统负载" description={`${data.cpu_count} 个 CPU 核心`}>
          {data.load_avg ? (
            <div className="grid grid-cols-3 gap-3">
              {data.load_avg.map((value, index) => (
                <div key={index} className="rounded-cc-sm bg-cc-subtle px-3 py-2.5">
                  <div className="text-xs text-cc-faint">{['1 分钟', '5 分钟', '15 分钟'][index]}</div>
                  <div
                    className={cn(
                      'mt-1 font-mono text-lg',
                      value > data.cpu_count ? 'text-cc-danger' : 'text-cc-fg',
                    )}
                  >
                    {value.toFixed(2)}
                  </div>
                </div>
              ))}
            </div>
          ) : (
            <p className="text-xs text-cc-muted">
              当前平台没有 /proc/loadavg，负载信息不可用。
            </p>
          )}
          <p className="mt-3 text-[11px] leading-relaxed text-cc-faint">
            面板进程启动于 {formatRelative(data.started_at)}，Go {data.go_version}。
          </p>
        </Card>
      </div>

      <Card
        title="最近操作"
        description="面板内所有变更都会记录，包含 Agent 代为执行的操作"
        className="mt-4"
        bodyClassName="p-0"
      >
        {data.recent_audit.length === 0 ? (
          <p className="px-4 py-8 text-center text-xs text-cc-muted">还没有任何操作记录</p>
        ) : (
          <div className="overflow-x-auto">
            <table className="panel-table">
              <thead>
                <tr>
                  <th className="w-32">时间</th>
                  <th className="w-28">操作者</th>
                  <th className="w-40">动作</th>
                  <th>对象</th>
                  <th className="w-16">结果</th>
                </tr>
              </thead>
              <tbody>
                {data.recent_audit.map((entry) => (
                  <tr key={entry.id}>
                    <td className="whitespace-nowrap text-xs text-cc-muted">
                      {formatRelative(entry.created_at)}
                    </td>
                    <td className="text-xs">{entry.actor || '—'}</td>
                    <td className="font-mono text-[11px]">{entry.action}</td>
                    <td className="max-w-0 truncate text-xs text-cc-muted" title={entry.target}>
                      {entry.target || '—'}
                    </td>
                    <td>
                      {entry.ok ? (
                        <Badge tone="success">成功</Badge>
                      ) : (
                        <Badge tone="danger">失败</Badge>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
    </Page>
  )
}

function StatTile({
  icon,
  label,
  value,
  note,
  tone = 'neutral',
  to,
}: {
  icon: ReactNode
  label: string
  value: string
  note: string
  tone?: 'neutral' | 'warning' | 'danger'
  to?: string
}) {
  const body = (
    <div className="panel-card h-full p-4 transition-colors hover:border-cc-border-strong">
      <div className="flex items-center gap-2 text-cc-muted">
        {icon}
        <span className="text-xs">{label}</span>
      </div>
      <div className="mt-2 font-mono text-2xl text-cc-fg">{value}</div>
      <div
        className={cn(
          'mt-1 text-[11px] leading-relaxed',
          tone === 'danger' ? 'text-cc-danger' : tone === 'warning' ? 'text-cc-warning' : 'text-cc-faint',
        )}
      >
        {note}
      </div>
    </div>
  )

  return to ? (
    <Link to={to} className="block">
      {body}
    </Link>
  ) : (
    body
  )
}
