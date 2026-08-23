import { FitAddon } from '@xterm/addon-fit'
import { WebLinksAddon } from '@xterm/addon-web-links'
import { Terminal } from '@xterm/xterm'
import '@xterm/xterm/css/xterm.css'
import { Plug, RotateCw, Trash2 } from 'lucide-react'
import { useCallback, useEffect, useRef, useState } from 'react'

import { Page } from '@/components/Layout'
import { Badge, Button } from '@/components/ui'
import { getCsrfToken } from '@/lib/api'

type Status = 'connecting' | 'open' | 'closed' | 'error'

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
  const hostRef = useRef<HTMLDivElement>(null)
  const termRef = useRef<Terminal | null>(null)
  const fitRef = useRef<FitAddon | null>(null)
  const socketRef = useRef<WebSocket | null>(null)

  const [status, setStatus] = useState<Status>('connecting')
  const [message, setMessage] = useState('')
  const [generation, setGeneration] = useState(0)

  const connect = useCallback(() => {
    const term = termRef.current
    if (!term) return

    const protocol = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
    // The CSRF token travels in the query string because the browser WebSocket
    // API cannot set request headers; the server checks Origin as well.
    const url = `${protocol}//${window.location.host}/api/terminal/ws?csrf=${encodeURIComponent(getCsrfToken())}`

    const socket = new WebSocket(url)
    socket.binaryType = 'arraybuffer'
    socketRef.current = socket
    setStatus('connecting')
    setMessage('')

    socket.onopen = () => {
      setStatus('open')
      // Tell the PTY how big it is before the shell draws its first prompt,
      // otherwise the initial output wraps at 80 columns.
      fitRef.current?.fit()
      sendResize(socket, term)
      term.focus()
    }

    socket.onmessage = (event) => {
      if (event.data instanceof ArrayBuffer) {
        term.write(new Uint8Array(event.data))
        return
      }
      try {
        const payload = JSON.parse(String(event.data)) as { type: string; message?: string }
        if (payload.type === 'timeout' || payload.type === 'error') {
          setMessage(payload.message ?? '')
        }
      } catch {
        term.write(String(event.data))
      }
    }

    socket.onerror = () => {
      setStatus('error')
      setMessage((prev) => prev || '连接失败。请确认面板配置里 terminal.enabled 为 true。')
    }

    socket.onclose = () => {
      setStatus((prev) => (prev === 'error' ? prev : 'closed'))
      term.write('\r\n\x1b[90m[会话已结束]\x1b[0m\r\n')
    }
  }, [])

  useEffect(() => {
    if (!hostRef.current) return

    const dark = document.documentElement.classList.contains('dark')
    const term = new Terminal({
      fontFamily: 'ui-monospace, SFMono-Regular, "SF Mono", Menlo, Consolas, monospace',
      fontSize: 13,
      lineHeight: 1.3,
      cursorBlink: true,
      // A generous scrollback: the most common use of this terminal is reading
      // logs, and 1000 lines is one `journalctl` away from being useless.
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

    connect()

    return () => {
      observer.disconnect()
      socketRef.current?.close()
      socketRef.current = null
      term.dispose()
      termRef.current = null
    }
  }, [connect, generation])

  const connected = status === 'open'

  return (
    <Page
      title="终端"
      wide
      description="直接在服务器上打开一个 shell。所有会话的开启和关闭都会记入审计日志。"
      actions={
        <>
          <Badge tone={connected ? 'success' : status === 'connecting' ? 'warning' : 'danger'}>
            <Plug size={12} />
            {connected ? '已连接' : status === 'connecting' ? '连接中' : '已断开'}
          </Badge>
          <Button
            size="sm"
            icon={<Trash2 size={14} />}
            onClick={() => termRef.current?.clear()}
            disabled={!connected}
          >
            清屏
          </Button>
          <Button
            size="sm"
            variant="primary"
            icon={<RotateCw size={14} />}
            onClick={() => setGeneration((n) => n + 1)}
          >
            重新连接
          </Button>
        </>
      }
    >
      {message && (
        <div className="mb-3 rounded-cc-sm border border-cc-warning/30 bg-cc-warning-subtle px-3 py-2 text-xs text-cc-warning">
          {message}
        </div>
      )}

      <div
        className="panel-card overflow-hidden"
        style={{ height: 'calc(100vh - 12rem)', minHeight: '24rem' }}
      >
        <div ref={hostRef} className="h-full w-full" />
      </div>

      <p className="mt-3 text-[11px] leading-relaxed text-cc-faint">
        提示：粘贴用 ⌘/Ctrl+V，中断用 Ctrl+C。空闲超过配置的时长后会话会自动关闭。
      </p>
    </Page>
  )
}

function sendResize(socket: WebSocket, term: Terminal) {
  socket.send(JSON.stringify({ type: 'resize', cols: term.cols, rows: term.rows }))
}
