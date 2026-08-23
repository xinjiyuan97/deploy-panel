export function formatBytes(bytes: number, digits = 1): string {
  if (!Number.isFinite(bytes) || bytes < 0) return '—'
  if (bytes === 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB']
  const exp = Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), units.length - 1)
  const value = bytes / 1024 ** exp
  // Whole bytes never need a decimal point, and "1.0 B" reads like a rounding bug.
  return `${value.toFixed(exp === 0 ? 0 : digits)} ${units[exp]}`
}

export function formatDuration(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) return '—'
  const d = Math.floor(seconds / 86400)
  const h = Math.floor((seconds % 86400) / 3600)
  const m = Math.floor((seconds % 3600) / 60)
  const s = Math.floor(seconds % 60)
  if (d > 0) return `${d} 天 ${h} 小时`
  if (h > 0) return `${h} 小时 ${m} 分`
  if (m > 0) return `${m} 分 ${s} 秒`
  return `${s} 秒`
}

const zeroTime = '0001-01-01T00:00:00Z'

export function formatTime(value: string | null | undefined): string {
  if (!value || value === zeroTime) return '—'
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return '—'
  return date.toLocaleString('zh-CN', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hour12: false,
  })
}

/** Relative time, for lists where the absolute timestamp is noise. */
export function formatRelative(value: string | null | undefined): string {
  if (!value || value === zeroTime) return '—'
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return '—'

  const diff = (Date.now() - date.getTime()) / 1000
  if (Math.abs(diff) < 45) return '刚刚'
  if (diff < 0) {
    // Future timestamps are normal here: a cron job's next run.
    const ahead = -diff
    if (ahead < 3600) return `${Math.round(ahead / 60)} 分钟后`
    if (ahead < 86400) return `${Math.round(ahead / 3600)} 小时后`
    return `${Math.round(ahead / 86400)} 天后`
  }
  if (diff < 3600) return `${Math.round(diff / 60)} 分钟前`
  if (diff < 86400) return `${Math.round(diff / 3600)} 小时前`
  if (diff < 2592000) return `${Math.round(diff / 86400)} 天前`
  return formatTime(value)
}

export function shortHash(hash: string, length = 12): string {
  return hash ? hash.slice(0, length) : '—'
}
