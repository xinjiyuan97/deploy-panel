import { FitAddon } from '@xterm/addon-fit'
import { WebLinksAddon } from '@xterm/addon-web-links'
import { Terminal } from '@xterm/xterm'
import '@xterm/xterm/css/xterm.css'
import { Circle, Plus, RotateCw, TerminalSquare, Trash2, Users, X } from 'lucide-react'
import { useCallback, useEffect, useRef, useState } from 'react'

import { Page } from '@/components/Layout'
import { Badge, Button, EmptyState, ErrorNote, Loading, cn } from '@/components/ui'
import { api, getCsrfToken, type TerminalSession } from '@/lib/api'
import { formatRelative } from '@/lib/format'
import { useToast } from '@/lib/toast'
import { useResource } from '@/lib/useResource'

type Status = 'idle' | 'connecting' | 'open' | 'closed' | 'error'

// The last session the user looked at, so a page reload lands back where they
// were instead of on whichever session happens to sort first.
const LAST_SESSION_KEY = 'panel-terminal-session'

// Two palettes, because xterm bakes colours into the canvas and cannot read CSS
// variables. These track the design tokens closely enough to look native.
const LIGHT_THEME = {
  background: '#ffffff',
  foreground: '#2b2b2f',
  cursor: '#3b5bdb',
  selectionBackground: '#c7d2fe',
  black: '#2b2b2f',
  red: '#c0392b',
  green: '#2f8f4e',
  yellow: '#a37312',
  blue: '#2f5fd0',
  magenta: '#8e44ad',
  cyan: '#0e7490',
  white: '#e4e4e7',
}

const DARK_THEME = {
  background: '#161618',
  foreground: '#e4e4e7',
  cursor: '#8fa6ff',
  selectionBackground: '#3b4a7a',
  black: '#3f3f46',
  red: '#f87171',
  green: '#4ade80',
  yellow: '#fbbf24',
  blue: '#8fa6ff',
  magenta: '#d8b4fe',
  cyan: '#67e8f9',
  white: '#fafafa',
}

export default function TerminalPage() {
  const toast = useToast()
  // Sessions are polled so the client count and "已退出" state stay honest when
  // the same session is open in another tab.
  const sessions = useResource(() => api.terminal.sessions(), [], { pollMs: 5000 })

  const [activeId, setActiveId] = useState<string | null>(null)
  const [status, setStatus] = useState<Status>('idle')
  const [notice, setNotice] = useState('')
  const [creating, setCreating] = useState(false)

  const hostRef = useRef<HTMLDivElement>(null)
  const termRef = useRef<Terminal | null>(null)
  const fitRef = useRef<FitAddon | null>(null)
  const socketRef = useRef<WebSocket | null>(null)
  // Bumped to force a reconnect without changing the session.
  const [generation, setGeneration] = useState(0)

  const list = sessions.data?.sessions ?? []
  const active = list.find((s) => s.id === activeId) ?? null

  // Pick a session once the list arrives: the remembered one, else the newest.
  useEffect(() => {
    if (activeId !== null || list.length === 0) return
    let remembered: string | null = null
    try {
      remembered = localStorage.getItem(LAST_SESSION_KEY)
    } catch {
      // private browsing
    }
    const pick = list.find((s) => s.id === remembered) ?? list[list.length - 1]
    setActiveId(pick.id)
  }, [list, activeId])

  useEffect(() => {
    if (!activeId) return
    try {
      localStorage.setItem(LAST_SESSION_KEY, activeId)
    } catch {
      // private browsing
    }
  }, [activeId])

  // The terminal container only exists once there is at least one session; the
  // empty state takes its place otherwise.
  const hasSessions = list.length > 0

  // ---- create the xterm instance whenever the container appears
  //
  // Keyed on hasSessions rather than [] : with an empty dependency list this
  // effect runs once, on the very first render, when the host div does not
  // exist yet — so creating the first session would show a terminal that never
  // got an xterm attached to it.
  useEffect(() => {
    if (!hostRef.current) return

    const dark = document.documentElement.classList.contains('dark')
    const term = new Terminal({
      fontFamily: 'ui-monospace, SFMono-Regular, "SF Mono", Menlo, Consolas, monospace',
      fontSize: 13,
      lineHeight: 1.3,
      cursorBlink: true,
      // The server replays a bounded byte buffer on attach; this is the client's
      // own scroll history on top of whatever it has received since.
      scrollback: 10000,
      theme: dark ? DARK_THEME : LIGHT_THEME,
      allowProposedApi: true,
    })

    const fit = new FitAddon()
    term.loadAddon(fit)
    term.loadAddon(new WebLinksAddon())
    term.open(hostRef.current)
    fit.fit()

    termRef.current = term
    fitRef.current = fit

    term.onData((data) => {
      const socket = socketRef.current
      if (socket?.readyState === WebSocket.OPEN) {
        socket.send(JSON.stringify({ type: 'input', data }))
      }
    })

    term.onResize(({ cols, rows }) => {
      const socket = socketRef.current
      if (socket?.readyState === WebSocket.OPEN) {
        socket.send(JSON.stringify({ type: 'resize', cols, rows }))
      }
    })

    const observer = new ResizeObserver(() => {
      try {
        fit.fit()
      } catch {
        // fit() throws while the element is display:none (e.g. mid route change).
      }
    })
    observer.observe(hostRef.current)

    return () => {
      observer.disconnect()
      term.dispose()
      termRef.current = null
      fitRef.current = null
    }
  }, [hasSessions])

  // ---- attach to the selected session
  useEffect(() => {
    const term = termRef.current
    if (!term || !activeId) return

    // The server replays the whole screen on attach, so start from a clean
    // terminal. Without the reset, switching sessions would paint the new
    // session's replay on top of the previous one's output.
    term.reset()
    setNotice('')
    setStatus('connecting')

    const protocol = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
    // The CSRF token travels in the query string because the browser WebSocket
    // API cannot set request headers; the server checks Origin as well.
    const url =
      `${protocol}//${window.location.host}/api/terminal/ws` +
      `?session=${encodeURIComponent(activeId)}&csrf=${encodeURIComponent(getCsrfToken())}`

    const socket = new WebSocket(url)
    socket.binaryType = 'arraybuffer'
    socketRef.current = socket

    socket.onopen = () => {
      setStatus('open')
      fitRef.current?.fit()
      socket.send(JSON.stringify({ type: 'resize', cols: term.cols, rows: term.rows }))
      term.focus()
    }

    socket.onmessage = (event) => {
      if (event.data instanceof ArrayBuffer) {
        term.write(new Uint8Array(event.data))
        return
      }
      try {
        const payload = JSON.parse(String(event.data)) as { type: string; message?: string }
        if (payload.type === 'exit') {
          setNotice(payload.message || '会话已结束')
          void sessions.reload()
        }
      } catch {
        term.write(String(event.data))
      }
    }

    socket.onerror = () => setStatus('error')

    socket.onclose = () => {
      setStatus((prev) => (prev === 'error' ? prev : 'closed'))
    }

    return () => {
      socketRef.current = null
      socket.close()
    }
    // hasSessions is in here because it is what recreates the xterm instance:
    // without it, a rebuilt terminal would be left with a socket still writing
    // into the disposed one.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [activeId, generation, hasSessions])

  const createSession = useCallback(async () => {
    setCreating(true)
    try {
      const created = await api.terminal.create('')
      await sessions.reload()
      setActiveId(created.id)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '创建会话失败')
    } finally {
      setCreating(false)
    }
  }, [sessions, toast])

  async function killSession(session: TerminalSession) {
    const running = session.clients > 0 ? '（当前有人正在使用）' : ''
    if (!window.confirm(`关闭会话「${session.name}」${running}？\n\n里面正在运行的命令会被一并终止。`))
      return

    const ok = await toast.run(() => api.terminal.kill(session.id), '会话已关闭')
    if (!ok) return

    const remaining = list.filter((s) => s.id !== session.id)
    if (session.id === activeId) {
      setActiveId(remaining.length > 0 ? remaining[remaining.length - 1].id : null)
      termRef.current?.reset()
    }
    await sessions.reload()
  }

  async function renameSession(session: TerminalSession) {
    const name = window.prompt('会话名称', session.name)
    if (name === null || name.trim() === '' || name === session.name) return
    const ok = await toast.run(() => api.terminal.rename(session.id, name.trim()))
    if (ok) await sessions.reload()
  }

  if (sessions.initial) return <Loading />

  if (sessions.data && !sessions.data.enabled) {
    return (
      <Page title="终端">
        <ErrorNote>
          web 终端已在配置中禁用。要启用它，把配置文件里的 terminal.enabled 设为 true 后重启面板。
        </ErrorNote>
      </Page>
    )
  }

  return (
    <Page
      title="终端"
      wide
      description="会话在服务端常驻：关掉标签页、刷新、断网都不会中断里面正在跑的命令，重新打开会回到原来的画面。"
      actions={
        <>
          {active && <ConnectionBadge status={status} session={active} />}
          <Button
            size="sm"
            icon={<RotateCw size={14} />}
            onClick={() => setGeneration((n) => n + 1)}
            disabled={!activeId}
          >
            重新连接
          </Button>
          <Button
            size="sm"
            variant="primary"
            icon={<Plus size={14} />}
            loading={creating}
            onClick={createSession}
          >
            新建会话
          </Button>
        </>
      }
    >
      {sessions.error && <ErrorNote>{sessions.error}</ErrorNote>}

      {list.length === 0 ? (
        <div className="panel-card">
          <EmptyState
            icon={<TerminalSquare size={26} />}
            title="还没有终端会话"
            description="会话会一直运行在服务端，直到你主动关闭它，或者长时间无人连接后被自动回收。"
            action={
              <Button variant="primary" icon={<Plus size={14} />} loading={creating} onClick={createSession}>
                新建会话
              </Button>
            }
          />
        </div>
      ) : (
        <>
          <div className="mb-2 flex flex-wrap items-center gap-1.5">
            {list.map((session) => (
              <SessionTab
                key={session.id}
                session={session}
                active={session.id === activeId}
                onSelect={() => setActiveId(session.id)}
                onRename={() => void renameSession(session)}
                onKill={() => void killSession(session)}
              />
            ))}
          </div>

          {notice && (
            <div className="mb-2 rounded-cc-sm border border-cc-warning/30 bg-cc-warning-subtle px-3 py-2 text-xs text-cc-warning">
              {notice}
            </div>
          )}

          {status === 'closed' && !notice && (
            <div className="mb-2 flex items-center justify-between gap-3 rounded-cc-sm border border-cc-border bg-cc-subtle px-3 py-2 text-xs text-cc-muted">
              <span>连接已断开。会话仍在服务端运行，重新连接即可回到原来的画面。</span>
              <Button size="sm" onClick={() => setGeneration((n) => n + 1)}>
                重新连接
              </Button>
            </div>
          )}

          <div
            className="panel-card overflow-hidden"
            style={{ height: 'calc(100vh - 15rem)', minHeight: '22rem' }}
          >
            <div ref={hostRef} className="h-full w-full" />
          </div>

          <p className="mt-3 text-[11px] leading-relaxed text-cc-faint">
            粘贴用 ⌘/Ctrl+V，中断用 Ctrl+C。同一个会话可以在多个浏览器里同时打开，
            画面共享，尺寸取其中最小的那个窗口。
          </p>
        </>
      )}
    </Page>
  )
}

function ConnectionBadge({ status, session }: { status: Status; session: TerminalSession }) {
  if (session.exited) return <Badge tone="danger">已结束</Badge>
  if (status === 'open') {
    return (
      <Badge tone="success">
        <Circle size={7} className="fill-current" strokeWidth={0} />
        已连接
        {session.clients > 1 && (
          <span className="ml-0.5 inline-flex items-center gap-0.5">
            <Users size={10} />
            {session.clients}
          </span>
        )}
      </Badge>
    )
  }
  if (status === 'connecting') return <Badge tone="warning">连接中</Badge>
  return <Badge tone="danger">已断开</Badge>
}

function SessionTab({
  session,
  active,
  onSelect,
  onRename,
  onKill,
}: {
  session: TerminalSession
  active: boolean
  onSelect: () => void
  onRename: () => void
  onKill: () => void
}) {
  return (
    <div
      className={cn(
        'group flex items-center gap-1.5 rounded-cc-sm border px-2.5 py-1.5 text-xs transition-colors',
        active
          ? 'border-cc-accent bg-cc-accent-subtle text-cc-accent'
          : 'border-cc-border bg-cc-surface text-cc-muted hover:bg-cc-subtle',
      )}
    >
      <button
        type="button"
        onClick={onSelect}
        onDoubleClick={onRename}
        className="flex items-center gap-1.5"
        title={
          session.exited
            ? session.exit_message
            : `${session.clients} 个连接 · 最后活动 ${formatRelative(session.last_activity)} · 双击重命名`
        }
      >
        {/* Filled dot = someone is watching, hollow = detached but running. */}
        <Circle
          size={7}
          strokeWidth={session.clients > 0 ? 0 : 1.5}
          className={cn(
            session.exited
              ? 'text-cc-faint'
              : session.clients > 0
                ? 'fill-current text-cc-success'
                : 'text-cc-muted',
          )}
        />
        <span className={cn(session.exited && 'line-through opacity-60')}>{session.name}</span>
      </button>

      <button
        type="button"
        onClick={onKill}
        aria-label={`关闭 ${session.name}`}
        className="opacity-0 transition-opacity hover:text-cc-danger group-hover:opacity-60"
      >
        {session.exited ? <Trash2 size={11} /> : <X size={12} />}
      </button>
    </div>
  )
}
