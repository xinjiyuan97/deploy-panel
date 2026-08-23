import { AlertTriangle, CheckCircle2, Info, X } from 'lucide-react'
import {
  createContext,
  useCallback,
  useContext,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from 'react'

import { cn } from '@/components/ui'

type ToastTone = 'success' | 'error' | 'info'

type Toast = {
  id: number
  tone: ToastTone
  message: string
  detail?: string
}

type ToastApi = {
  success: (message: string, detail?: string) => void
  error: (message: string, detail?: string) => void
  info: (message: string, detail?: string) => void
  /** Runs an async action, showing a toast for whichever way it ends. */
  run: <T,>(action: () => Promise<T>, successMessage?: string) => Promise<T | undefined>
}

const ToastContext = createContext<ToastApi | null>(null)

const TONES: Record<ToastTone, { icon: ReactNode; className: string }> = {
  success: {
    icon: <CheckCircle2 size={15} />,
    className: 'border-cc-success/30 bg-cc-success-subtle text-cc-success',
  },
  error: {
    icon: <AlertTriangle size={15} />,
    className: 'border-cc-danger/30 bg-cc-danger-subtle text-cc-danger',
  },
  info: {
    icon: <Info size={15} />,
    className: 'border-cc-border bg-cc-surface text-cc-fg',
  },
}

export function ToastProvider({ children }: { children: ReactNode }) {
  const [toasts, setToasts] = useState<Toast[]>([])
  const nextId = useRef(1)

  const dismiss = useCallback((id: number) => {
    setToasts((prev) => prev.filter((t) => t.id !== id))
  }, [])

  const push = useCallback(
    (tone: ToastTone, message: string, detail?: string) => {
      const id = nextId.current++
      setToasts((prev) => [...prev, { id, tone, message, detail }])
      // Errors stay up longer: they usually carry a command's output that the
      // operator needs a moment to read.
      const ttl = tone === 'error' ? 12000 : 4000
      window.setTimeout(() => dismiss(id), ttl)
    },
    [dismiss],
  )

  const api = useMemo<ToastApi>(
    () => ({
      success: (message, detail) => push('success', message, detail),
      error: (message, detail) => push('error', message, detail),
      info: (message, detail) => push('info', message, detail),
      run: async (action, successMessage) => {
        try {
          const result = await action()
          if (successMessage) push('success', successMessage)
          return result
        } catch (err) {
          push('error', err instanceof Error ? err.message : '操作失败')
          return undefined
        }
      },
    }),
    [push],
  )

  return (
    <ToastContext.Provider value={api}>
      {children}
      <div className="pointer-events-none fixed bottom-4 right-4 z-[100] flex w-full max-w-sm flex-col gap-2">
        {toasts.map((toast) => (
          <div
            key={toast.id}
            role="status"
            className={cn(
              'pointer-events-auto flex items-start gap-2.5 rounded-cc-md border px-3 py-2.5 shadow-lg',
              TONES[toast.tone].className,
            )}
          >
            <span className="mt-px shrink-0">{TONES[toast.tone].icon}</span>
            <div className="min-w-0 flex-1">
              <p className="text-xs font-medium leading-relaxed">{toast.message}</p>
              {toast.detail && (
                <pre className="mt-1 max-h-40 overflow-auto whitespace-pre-wrap break-all font-mono text-[10px] opacity-80">
                  {toast.detail}
                </pre>
              )}
            </div>
            <button
              type="button"
              onClick={() => dismiss(toast.id)}
              className="shrink-0 opacity-60 transition-opacity hover:opacity-100"
              aria-label="关闭提示"
            >
              <X size={13} />
            </button>
          </div>
        ))}
      </div>
    </ToastContext.Provider>
  )
}

export function useToast(): ToastApi {
  const ctx = useContext(ToastContext)
  if (!ctx) throw new Error('useToast 必须在 ToastProvider 内使用')
  return ctx
}
