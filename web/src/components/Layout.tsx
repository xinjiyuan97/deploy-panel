import {
  Bot,
  ChevronDown,
  Clock,
  LayoutDashboard,
  LogOut,
  Menu,
  Moon,
  Package,
  Server,
  Settings,
  Sun,
  TerminalSquare,
  X,
  Wrench,
} from 'lucide-react'
import { useEffect, useState, type ReactNode } from 'react'
import { NavLink, useLocation } from 'react-router-dom'

import { useSession, useTheme } from '@/lib/session'

import { Button, cn } from './ui'

type NavItem = {
  to: string
  label: string
  icon: ReactNode
  /** Hidden when the backend says the feature is unavailable. */
  requires?: 'terminal'
}

type NavGroup = {
  base: string
  label: string
  icon: ReactNode
  children: NavItem[]
}

const NAV: Array<NavItem | NavGroup> = [
  { to: '/', label: '总览', icon: <LayoutDashboard size={16} /> },
  { to: '/apps', label: '服务部署', icon: <Package size={16} /> },
  {
    base: '/nginx', label: 'Nginx', icon: <Server size={16} />,
    children: [
      { to: '/nginx/config', label: '配置管理', icon: <span className="h-1.5 w-1.5 rounded-full bg-current" /> },
      { to: '/nginx/monitor', label: '运行监控', icon: <span className="h-1.5 w-1.5 rounded-full bg-current" /> },
    ],
  },
  {
    base: '/system', label: '系统工具', icon: <Wrench size={16} />,
    children: [
      { to: '/system/install', label: '快捷安装', icon: <span className="h-1.5 w-1.5 rounded-full bg-current" /> },
    ],
  },
  { to: '/cron', label: '定时任务', icon: <Clock size={16} /> },
  { to: '/terminal', label: '终端', icon: <TerminalSquare size={16} />, requires: 'terminal' },
  { to: '/agent', label: 'Agent', icon: <Bot size={16} /> },
  {
    base: '/settings', label: '设置', icon: <Settings size={16} />,
    children: [
      { to: '/settings/general', label: '功能开关', icon: <span className="h-1.5 w-1.5 rounded-full bg-current" /> },
      { to: '/settings/agent', label: 'Agent', icon: <span className="h-1.5 w-1.5 rounded-full bg-current" /> },
      { to: '/settings/oauth', label: 'OAuth', icon: <span className="h-1.5 w-1.5 rounded-full bg-current" /> },
      { to: '/settings/smtp', label: 'SMTP', icon: <span className="h-1.5 w-1.5 rounded-full bg-current" /> },
      { to: '/settings/security', label: '账号与 2FA', icon: <span className="h-1.5 w-1.5 rounded-full bg-current" /> },
      { to: '/settings/update', label: '面板更新', icon: <span className="h-1.5 w-1.5 rounded-full bg-current" /> },
      { to: '/settings/audit', label: '审计日志', icon: <span className="h-1.5 w-1.5 rounded-full bg-current" /> },
    ],
  },
]

export default function Layout({ children }: { children: ReactNode }) {
  const { user, logout, features } = useSession()
  const [dark, toggleTheme] = useTheme()
  const [mobileOpen, setMobileOpen] = useState(false)
  const location = useLocation()

  const [expanded, setExpanded] = useState<Set<string>>(() => new Set(
    NAV.filter((item): item is NavGroup => 'children' in item && location.pathname.startsWith(item.base)).map((item) => item.base),
  ))

  useEffect(() => {
    const group = NAV.find((item): item is NavGroup => 'children' in item && location.pathname.startsWith(item.base))
    if (group) setExpanded((old) => new Set(old).add(group.base))
  }, [location.pathname])

  const visible = (item: NavItem) => item.requires !== 'terminal' || features.terminal

  const sidebar = (
    <nav className="flex h-full flex-col gap-1 p-3">
      <div className="mb-3 flex items-center gap-2 px-2 py-1">
        <div className="flex h-7 w-7 items-center justify-center rounded-cc-sm bg-cc-accent text-cc-accent-fg">
          <Server size={15} />
        </div>
        <span className="text-sm font-semibold text-cc-fg">控制面板</span>
      </div>

      <div className="min-h-0 flex-1 space-y-1 overflow-y-auto">
        {NAV.map((item) => {
          if (!('children' in item)) {
            if (!visible(item)) return null
            return <SidebarLink key={item.to} item={item} locationPath={location.pathname} close={() => setMobileOpen(false)} />
          }
          const children = item.children.filter(visible)
          if (children.length === 0) return null
          const open = expanded.has(item.base)
          const active = location.pathname.startsWith(item.base)
          return (
            <div key={item.base}>
              <button
                type="button"
                onClick={() => setExpanded((old) => { const next = new Set(old); if (next.has(item.base)) next.delete(item.base); else next.add(item.base); return next })}
                className={cn('flex w-full items-center gap-2.5 rounded-cc-sm px-2.5 py-2 text-sm transition-colors', active ? 'font-medium text-cc-accent' : 'text-cc-muted hover:bg-cc-subtle hover:text-cc-fg')}
              >
                {item.icon}<span className="flex-1 text-left">{item.label}</span><ChevronDown size={14} className={cn('transition-transform', open && 'rotate-180')} />
              </button>
              {open && <div className="ml-5 mt-0.5 space-y-0.5 pl-2">{children.map((child) => <SidebarLink key={child.to} item={child} locationPath={location.pathname} close={() => setMobileOpen(false)} nested />)}</div>}
            </div>
          )
        })}
      </div>

      <div className="mt-auto space-y-1 border-t border-cc-border pt-3">
        <div className="px-2.5 pb-1 text-xs text-cc-faint">
          {user?.username}
          <span className="ml-1 opacity-60">· {features.platform}</span>
        </div>
        <button
          type="button"
          onClick={toggleTheme}
          className="flex w-full items-center gap-2.5 rounded-cc-sm px-2.5 py-2 text-sm text-cc-muted transition-colors hover:bg-cc-subtle hover:text-cc-fg"
        >
          {dark ? <Sun size={16} /> : <Moon size={16} />}
          {dark ? '浅色模式' : '深色模式'}
        </button>
        <button
          type="button"
          onClick={() => void logout()}
          className="flex w-full items-center gap-2.5 rounded-cc-sm px-2.5 py-2 text-sm text-cc-muted transition-colors hover:bg-cc-subtle hover:text-cc-fg"
        >
          <LogOut size={16} />
          退出登录
        </button>
      </div>
    </nav>
  )

  return (
    <div className="flex h-full">
      <aside className="hidden w-56 shrink-0 border-r border-cc-border bg-cc-surface md:block">
        {sidebar}
      </aside>

      {/* Mobile drawer. Rendered only when open so its focusable elements are
          not reachable by keyboard while hidden. */}
      {mobileOpen && (
        <div className="fixed inset-0 z-40 md:hidden">
          <div className="absolute inset-0 bg-black/40" onClick={() => setMobileOpen(false)} />
          <aside className="absolute left-0 top-0 h-full w-60 border-r border-cc-border bg-cc-surface">
            <div className="absolute right-2 top-2">
              <Button variant="ghost" size="sm" onClick={() => setMobileOpen(false)} aria-label="关闭菜单">
                <X size={15} />
              </Button>
            </div>
            {sidebar}
          </aside>
        </div>
      )}

      <div className="flex min-w-0 flex-1 flex-col">
        <header className="flex h-12 shrink-0 items-center gap-2 border-b border-cc-border bg-cc-surface px-3 md:hidden">
          <Button variant="ghost" size="sm" onClick={() => setMobileOpen(true)} aria-label="打开菜单">
            <Menu size={16} />
          </Button>
          <span className="text-sm font-medium text-cc-fg">控制面板</span>
        </header>

        <main className="min-h-0 flex-1 overflow-y-auto">{children}</main>
      </div>
    </div>
  )
}

function SidebarLink({ item, locationPath, close, nested = false }: { item: NavItem; locationPath: string; close: () => void; nested?: boolean }) {
  return (
    <NavLink
      to={item.to}
      end={item.to === '/'}
      onClick={close}
      className={({ isActive }) => cn(
        'flex items-center gap-2.5 rounded-cc-sm px-2.5 py-2 text-sm transition-colors',
        nested && 'py-2 text-sm',
        isActive || (item.to !== '/' && locationPath.startsWith(item.to + '/'))
          ? 'bg-cc-accent-subtle font-medium text-cc-accent'
          : 'text-cc-muted hover:bg-cc-subtle hover:text-cc-fg',
      )}
    >
      {!nested && item.icon}{item.label}
    </NavLink>
  )
}

/** Standard page frame: title row plus a max-width body. */
export function Page({
  title,
  description,
  actions,
  children,
  wide = false,
}: {
  title: string
  description?: ReactNode
  actions?: ReactNode
  children: ReactNode
  wide?: boolean
}) {
  return (
    <div className={cn('mx-auto w-full p-4 md:p-6', wide ? 'max-w-[1400px]' : 'max-w-5xl')}>
      <div className="mb-5 flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <h1 className="text-lg font-semibold text-cc-fg">{title}</h1>
          {description && (
            <p className="mt-1 text-xs leading-relaxed text-cc-muted">{description}</p>
          )}
        </div>
        {actions && <div className="flex flex-wrap items-center gap-2">{actions}</div>}
      </div>
      {children}
    </div>
  )
}
