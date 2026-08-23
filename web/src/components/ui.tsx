import { clsx, type ClassValue } from 'clsx'
import { Loader2, X } from 'lucide-react'
import {
  useEffect,
  useRef,
  type ButtonHTMLAttributes,
  type InputHTMLAttributes,
  type ReactNode,
  type SelectHTMLAttributes,
  type TextareaHTMLAttributes,
} from 'react'
import { twMerge } from 'tailwind-merge'

export function cn(...inputs: ClassValue[]): string {
  return twMerge(clsx(inputs))
}

// ---------------------------------------------------------------- Button

const BUTTON_VARIANTS = {
  primary: 'bg-cc-accent text-cc-accent-fg hover:bg-cc-accent-hover',
  subtle: 'bg-cc-subtle text-cc-fg hover:bg-cc-sunken',
  outline: 'border border-cc-border bg-cc-surface text-cc-fg hover:bg-cc-subtle',
  ghost: 'text-cc-muted hover:bg-cc-subtle hover:text-cc-fg',
  danger: 'bg-cc-danger text-white hover:opacity-90',
} as const

const BUTTON_SIZES = {
  sm: 'h-8 px-2.5 text-xs gap-1.5',
  md: 'h-9 px-3.5 text-sm gap-2',
  lg: 'h-11 px-5 text-sm gap-2',
} as const

type ButtonProps = ButtonHTMLAttributes<HTMLButtonElement> & {
  variant?: keyof typeof BUTTON_VARIANTS
  size?: keyof typeof BUTTON_SIZES
  loading?: boolean
  icon?: ReactNode
}

export function Button({
  variant = 'subtle',
  size = 'md',
  loading = false,
  icon,
  className,
  children,
  disabled,
  ...rest
}: ButtonProps) {
  return (
    <button
      type="button"
      // A loading button that is still clickable submits twice; disabling it is
      // the whole point of tracking the state.
      disabled={disabled || loading}
      className={cn(
        'inline-flex shrink-0 items-center justify-center rounded-cc-sm font-medium',
        'transition-colors duration-150 disabled:cursor-not-allowed disabled:opacity-50',
        BUTTON_VARIANTS[variant],
        BUTTON_SIZES[size],
        className,
      )}
      {...rest}
    >
      {loading ? <Loader2 size={14} className="animate-spin" /> : icon}
      {children}
    </button>
  )
}

// ---------------------------------------------------------------- inputs

export function Input({ className, ...rest }: InputHTMLAttributes<HTMLInputElement>) {
  return <input className={cn('panel-input', className)} {...rest} />
}

export function Textarea({ className, ...rest }: TextareaHTMLAttributes<HTMLTextAreaElement>) {
  return <textarea className={cn('panel-input font-mono text-xs', className)} {...rest} />
}

export function Select({ className, children, ...rest }: SelectHTMLAttributes<HTMLSelectElement>) {
  return (
    <select className={cn('panel-input cursor-pointer', className)} {...rest}>
      {children}
    </select>
  )
}

export function Field({
  label,
  hint,
  children,
  className,
}: {
  label: string
  hint?: ReactNode
  children: ReactNode
  className?: string
}) {
  return (
    <div className={className}>
      <label className="panel-label">{label}</label>
      {children}
      {hint && <p className="mt-1 text-xs leading-relaxed text-cc-faint">{hint}</p>}
    </div>
  )
}

export function Toggle({
  checked,
  onChange,
  label,
  hint,
  disabled,
}: {
  checked: boolean
  onChange: (value: boolean) => void
  label: string
  hint?: string
  disabled?: boolean
}) {
  return (
    <label
      className={cn(
        'flex cursor-pointer items-start gap-3',
        disabled && 'cursor-not-allowed opacity-60',
      )}
    >
      <button
        type="button"
        role="switch"
        aria-checked={checked}
        disabled={disabled}
        onClick={() => onChange(!checked)}
        className={cn(
          'mt-0.5 h-5 w-9 shrink-0 rounded-full p-0.5 transition-colors',
          checked ? 'bg-cc-accent' : 'bg-cc-sunken',
        )}
      >
        <span
          className={cn(
            'block h-4 w-4 rounded-full bg-white shadow-sm transition-transform',
            checked && 'translate-x-4',
          )}
        />
      </button>
      <span className="min-w-0">
        <span className="block text-sm text-cc-fg">{label}</span>
        {hint && <span className="mt-0.5 block text-xs leading-relaxed text-cc-faint">{hint}</span>}
      </span>
    </label>
  )
}

// ---------------------------------------------------------------- surfaces

export function Card({
  title,
  description,
  actions,
  children,
  className,
  bodyClassName,
}: {
  title?: ReactNode
  description?: ReactNode
  actions?: ReactNode
  children?: ReactNode
  className?: string
  bodyClassName?: string
}) {
  return (
    <section className={cn('panel-card', className)}>
      {(title || actions) && (
        <header className="flex items-start justify-between gap-3 border-b border-cc-border px-4 py-3">
          <div className="min-w-0">
            {title && <h2 className="text-sm font-medium text-cc-fg">{title}</h2>}
            {description && (
              <p className="mt-0.5 text-xs leading-relaxed text-cc-muted">{description}</p>
            )}
          </div>
          {actions && <div className="flex shrink-0 items-center gap-2">{actions}</div>}
        </header>
      )}
      <div className={cn('p-4', bodyClassName)}>{children}</div>
    </section>
  )
}

const BADGE_TONES = {
  neutral: 'bg-cc-subtle text-cc-muted',
  success: 'bg-cc-success-subtle text-cc-success',
  warning: 'bg-cc-warning-subtle text-cc-warning',
  danger: 'bg-cc-danger-subtle text-cc-danger',
  accent: 'bg-cc-accent-subtle text-cc-accent',
} as const

export type BadgeTone = keyof typeof BADGE_TONES

export function Badge({
  tone = 'neutral',
  children,
  className,
}: {
  tone?: BadgeTone
  children: ReactNode
  className?: string
}) {
  return (
    <span
      className={cn(
        'inline-flex items-center gap-1 rounded-cc-xs px-1.5 py-0.5 text-xs font-medium',
        BADGE_TONES[tone],
        className,
      )}
    >
      {children}
    </span>
  )
}

export function EmptyState({
  icon,
  title,
  description,
  action,
}: {
  icon?: ReactNode
  title: string
  description?: ReactNode
  action?: ReactNode
}) {
  return (
    <div className="flex flex-col items-center justify-center gap-2 px-6 py-14 text-center">
      {icon && <div className="text-cc-faint">{icon}</div>}
      <p className="text-sm font-medium text-cc-fg">{title}</p>
      {description && (
        <p className="max-w-md text-xs leading-relaxed text-cc-muted">{description}</p>
      )}
      {action && <div className="mt-2">{action}</div>}
    </div>
  )
}

export function Spinner({ className }: { className?: string }) {
  return <Loader2 size={16} className={cn('animate-spin text-cc-faint', className)} />
}

export function Loading({ label = '加载中…' }: { label?: string }) {
  return (
    <div className="flex items-center justify-center gap-2 py-12 text-sm text-cc-muted">
      <Spinner />
      {label}
    </div>
  )
}

export function ErrorNote({ children }: { children: ReactNode }) {
  if (!children) return null
  return (
    <div className="rounded-cc-sm border border-cc-danger/30 bg-cc-danger-subtle px-3 py-2 text-xs leading-relaxed text-cc-danger">
      {children}
    </div>
  )
}

/** Preformatted command output. Whitespace matters here, so it never wraps mid-token. */
export function Output({ text, className }: { text: string; className?: string }) {
  if (!text) return null
  return (
    <pre
      className={cn(
        'max-h-80 overflow-auto whitespace-pre-wrap break-all rounded-cc-sm bg-cc-sunken px-3 py-2',
        'font-mono text-[11px] leading-relaxed text-cc-fg',
        className,
      )}
    >
      {text}
    </pre>
  )
}

// ---------------------------------------------------------------- Modal

export function Modal({
  open,
  onClose,
  title,
  description,
  children,
  footer,
  width = 'max-w-lg',
}: {
  open: boolean
  onClose: () => void
  title: string
  description?: ReactNode
  children: ReactNode
  footer?: ReactNode
  width?: string
}) {
  const ref = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (!open) return
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape') onClose()
    }
    document.addEventListener('keydown', onKey)
    // Stop the page behind the modal from scrolling under it.
    const previous = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    return () => {
      document.removeEventListener('keydown', onKey)
      document.body.style.overflow = previous
    }
  }, [open, onClose])

  if (!open) return null

  return (
    <div
      className="fixed inset-0 z-50 flex items-start justify-center overflow-y-auto bg-black/40 p-4 pt-[10vh] backdrop-blur-[2px]"
      onMouseDown={(event) => {
        // Only a click that both starts and ends on the backdrop closes it —
        // otherwise a text selection that drags outside the dialog dismisses it.
        if (event.target === event.currentTarget) onClose()
      }}
    >
      <div
        ref={ref}
        role="dialog"
        aria-modal="true"
        aria-label={title}
        className={cn('w-full panel-card shadow-xl', width)}
      >
        <header className="flex items-start justify-between gap-3 border-b border-cc-border px-4 py-3">
          <div className="min-w-0">
            <h2 className="text-sm font-medium text-cc-fg">{title}</h2>
            {description && (
              <p className="mt-0.5 text-xs leading-relaxed text-cc-muted">{description}</p>
            )}
          </div>
          <Button variant="ghost" size="sm" onClick={onClose} aria-label="关闭">
            <X size={15} />
          </Button>
        </header>
        <div className="max-h-[65vh] overflow-y-auto p-4">{children}</div>
        {footer && (
          <footer className="flex items-center justify-end gap-2 border-t border-cc-border px-4 py-3">
            {footer}
          </footer>
        )}
      </div>
    </div>
  )
}
