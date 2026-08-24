import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useState,
  type ReactNode,
} from 'react'

import { api, setCsrfToken, type Bootstrap, type User } from './api'

type SessionState = {
  loading: boolean
  user: User | null
  needsSetup: boolean
  features: Bootstrap['features']
  error: string | null
  login: (username: string, password: string) => Promise<string | null>
  verifyTwoFactor: (challengeToken: string, code: string) => Promise<void>
  setup: (username: string, password: string) => Promise<void>
  logout: () => Promise<void>
  refresh: () => Promise<void>
}

const defaultFeatures: Bootstrap['features'] = {
  terminal: false,
  platform: 'unknown',
  systemd: false,
}

const SessionContext = createContext<SessionState | null>(null)

export function SessionProvider({ children }: { children: ReactNode }) {
  const [loading, setLoading] = useState(true)
  const [user, setUser] = useState<User | null>(null)
  const [needsSetup, setNeedsSetup] = useState(false)
  const [features, setFeatures] = useState(defaultFeatures)
  const [error, setError] = useState<string | null>(null)

  const applyBootstrap = useCallback((data: Bootstrap) => {
    setUser(data.user)
    setNeedsSetup(data.needs_setup)
    setFeatures(data.features)
    setCsrfToken(data.csrf_token ?? '')
  }, [])

  const refresh = useCallback(async () => {
    try {
      applyBootstrap(await api.bootstrap())
      setError(null)
    } catch (err) {
      setError(err instanceof Error ? err.message : '无法连接到面板服务')
    } finally {
      setLoading(false)
    }
  }, [applyBootstrap])

  useEffect(() => {
    void refresh()
  }, [refresh])

  // A 401 from anywhere means the session died — a password change elsewhere,
  // an expiry, a restart that cleared it. Listening globally saves every page
  // from having to handle it, and drops the user straight back to the login
  // screen instead of leaving a shell full of failed requests.
  useEffect(() => {
    const onUnauthorized = () => {
      setUser(null)
      setCsrfToken('')
    }
    window.addEventListener('panel:unauthorized', onUnauthorized)
    return () => window.removeEventListener('panel:unauthorized', onUnauthorized)
  }, [])

  const login = useCallback(async (username: string, password: string) => {
    const result = await api.auth.login(username, password)
    if (result.requires_2fa && result.challenge_token) return result.challenge_token
    if (!result.user || !result.csrf_token) throw new Error('登录响应不完整')
    setCsrfToken(result.csrf_token)
    setUser(result.user)
    setNeedsSetup(false)
    return null
  }, [])

  const verifyTwoFactor = useCallback(async (challengeToken: string, code: string) => {
    const result = await api.auth.verify2FA(challengeToken, code)
    if (!result.user || !result.csrf_token) throw new Error('二步验证响应不完整')
    setCsrfToken(result.csrf_token)
    setUser(result.user)
    setNeedsSetup(false)
  }, [])

  const setup = useCallback(async (username: string, password: string) => {
    const result = await api.auth.setup(username, password)
    setCsrfToken(result.csrf_token)
    setUser(result.user)
    setNeedsSetup(false)
  }, [])

  const logout = useCallback(async () => {
    try {
      await api.auth.logout()
    } finally {
      setUser(null)
      setCsrfToken('')
    }
  }, [])

  const value = useMemo<SessionState>(
    () => ({ loading, user, needsSetup, features, error, login, verifyTwoFactor, setup, logout, refresh }),
    [loading, user, needsSetup, features, error, login, verifyTwoFactor, setup, logout, refresh],
  )

  return <SessionContext.Provider value={value}>{children}</SessionContext.Provider>
}

export function useSession(): SessionState {
  const ctx = useContext(SessionContext)
  if (!ctx) throw new Error('useSession 必须在 SessionProvider 内使用')
  return ctx
}

// ---------------------------------------------------------------- theme

export function useTheme(): [boolean, () => void] {
  const [dark, setDark] = useState(() => document.documentElement.classList.contains('dark'))

  const toggle = useCallback(() => {
    setDark((prev) => {
      const next = !prev
      document.documentElement.classList.toggle('dark', next)
      try {
        localStorage.setItem('panel-theme', next ? 'dark' : 'light')
      } catch {
        // Private browsing: the theme just will not persist.
      }
      return next
    })
  }, [])

  return [dark, toggle]
}
