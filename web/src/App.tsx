import { Suspense, lazy } from 'react'
import { Navigate, Route, Routes } from 'react-router-dom'

import Layout from './components/Layout'
import { Loading } from './components/ui'
import { useSession } from './lib/session'
import LoginPage from './pages/Login'

// The four heavyweight pages are split out: xterm, CodeMirror and the chat
// stack together are most of the bundle, and the dashboard should not wait for
// any of them.
const DashboardPage = lazy(() => import('./pages/Dashboard'))
const TerminalPage = lazy(() => import('./pages/Terminal'))
const NginxPage = lazy(() => import('./pages/Nginx'))
const NginxMonitorPage = lazy(() => import('./pages/NginxMonitor'))
const InstallPage = lazy(() => import('./pages/Install'))
const AppsPage = lazy(() => import('./pages/Apps'))
const AppDetailPage = lazy(() => import('./pages/AppDetail'))
const CronPage = lazy(() => import('./pages/Cron'))
const AgentPage = lazy(() => import('./pages/Agent'))
const SettingsPage = lazy(() => import('./pages/Settings'))

export default function App() {
  const { loading, user, error } = useSession()

  if (loading) {
    return (
      <div className="flex h-full items-center justify-center">
        <Loading label="正在连接面板…" />
      </div>
    )
  }

  if (error && !user) {
    return (
      <div className="flex h-full items-center justify-center px-6">
        <div className="panel-card max-w-md p-6 text-center">
          <p className="text-sm font-medium text-cc-fg">无法连接到面板服务</p>
          <p className="mt-2 text-xs leading-relaxed text-cc-muted">{error}</p>
        </div>
      </div>
    )
  }

  if (!user) return <LoginPage />

  return (
    <Layout>
      <Suspense fallback={<Loading />}>
        <Routes>
          <Route path="/" element={<DashboardPage />} />
          <Route path="/terminal" element={<TerminalPage />} />
          <Route path="/nginx" element={<Navigate to="/nginx/config" replace />} />
          <Route path="/nginx/config" element={<NginxPage />} />
          <Route path="/nginx/monitor" element={<NginxMonitorPage />} />
          <Route path="/system" element={<Navigate to="/system/install" replace />} />
          <Route path="/system/install" element={<InstallPage />} />
          <Route path="/apps" element={<AppsPage />} />
          <Route path="/apps/:name" element={<AppDetailPage />} />
          <Route path="/cron" element={<CronPage />} />
          <Route path="/agent" element={<AgentPage />} />
          <Route path="/settings" element={<Navigate to="/settings/general" replace />} />
          <Route path="/settings/:section" element={<SettingsPage />} />
          {/* Unknown paths go home rather than showing a 404 shell: every route
              here is in the sidebar, so a miss is a stale bookmark. */}
          <Route path="*" element={<Navigate to="/" replace />} />
        </Routes>
      </Suspense>
    </Layout>
  )
}
