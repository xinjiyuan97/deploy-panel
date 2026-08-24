import { Server } from 'lucide-react'
import { useEffect, useState, type FormEvent } from 'react'

import { Button, ErrorNote, Field, Input } from '@/components/ui'
import { api } from '@/lib/api'
import { useSession } from '@/lib/session'

export default function LoginPage() {
  const { needsSetup, login, verifyTwoFactor, setup } = useSession()
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [confirm, setConfirm] = useState('')
  const [code, setCode] = useState('')
  const [challenge, setChallenge] = useState(() => new URLSearchParams(window.location.search).get('oauth_challenge') ?? '')
  const [error, setError] = useState<string | null>(() => new URLSearchParams(window.location.search).get('oauth_error'))
  const [providers, setProviders] = useState<Array<{ id: string; name: string; start_url: string }>>([])
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    if (needsSetup) return
    void api.auth.oauthProviders().then((result) => setProviders(result.providers)).catch(() => setProviders([]))
  }, [needsSetup])

  async function onSubmit(event: FormEvent) {
    event.preventDefault()
    setError(null)

    if (needsSetup && password !== confirm) {
      setError('两次输入的密码不一致')
      return
    }

    setBusy(true)
    try {
      if (challenge) {
        await verifyTwoFactor(challenge, code)
      } else if (needsSetup) {
        await setup(username, password)
      } else {
        const token = await login(username, password)
        if (token) {
          setChallenge(token)
          setPassword('')
          setCode('')
        }
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : '登录失败')
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="flex h-full items-center justify-center px-4">
      <div className="w-full max-w-sm">
        <div className="mb-6 flex flex-col items-center gap-2 text-center">
          <div className="flex h-11 w-11 items-center justify-center rounded-cc-md bg-cc-accent text-cc-accent-fg">
            <Server size={20} />
          </div>
          <h1 className="text-base font-semibold text-cc-fg">
            {challenge ? '输入动态验证码' : needsSetup ? '初始化控制面板' : '登录控制面板'}
          </h1>
          <p className="text-xs leading-relaxed text-cc-muted">
            {challenge
              ? '打开验证器应用，输入当前显示的 6 位验证码。'
              : needsSetup
              ? '创建第一个管理员账号。密码至少 10 位，且需同时包含字母和数字。'
              : '使用管理员账号登录以继续。'}
          </p>
        </div>

        <form onSubmit={onSubmit} className="panel-card space-y-4 p-5">
          {!challenge && <Field label="用户名">
            <Input
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              autoComplete="username"
              autoFocus
              required
              placeholder="admin"
            />
          </Field>}

          {!challenge && <Field label="密码">
            <Input
              type="password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              autoComplete={needsSetup ? 'new-password' : 'current-password'}
              required
            />
          </Field>}

          {challenge && (
            <Field label="动态验证码">
              <Input
                value={code}
                onChange={(e) => setCode(e.target.value.replace(/\D/g, '').slice(0, 6))}
                inputMode="numeric"
                autoComplete="one-time-code"
                pattern="[0-9]{6}"
                placeholder="000000"
                className="text-center font-mono text-lg tracking-[0.35em]"
                autoFocus
                required
              />
            </Field>
          )}

          {needsSetup && (
            <Field label="确认密码">
              <Input
                type="password"
                value={confirm}
                onChange={(e) => setConfirm(e.target.value)}
                autoComplete="new-password"
                required
              />
            </Field>
          )}

          {error && <ErrorNote>{error}</ErrorNote>}

          <Button type="submit" variant="primary" size="lg" loading={busy} className="w-full">
            {challenge ? '验证并登录' : needsSetup ? '创建账号并进入' : '登录'}
          </Button>

          {!challenge && !needsSetup && providers.length > 0 && (
            <div className="space-y-2 border-t border-cc-border pt-4">
              <p className="text-center text-[11px] text-cc-faint">或使用第三方账号</p>
              {providers.map((provider) => (
                <a key={provider.id} href={provider.start_url} className="flex h-10 w-full items-center justify-center rounded-cc-sm border border-cc-border bg-cc-surface text-sm font-medium text-cc-fg transition-colors hover:bg-cc-subtle">
                  使用{provider.name}登录
                </a>
              ))}
            </div>
          )}

          {challenge && (
            <Button
              variant="ghost"
              className="w-full"
              onClick={() => {
                setChallenge('')
                setCode('')
              }}
            >
              返回密码登录
            </Button>
          )}
        </form>

        <p className="mt-4 text-center text-[11px] leading-relaxed text-cc-faint">
          面板可以重启服务、修改 nginx 配置并打开 root 终端。
          <br />
          请务必通过 HTTPS 访问，并限制可访问的来源地址。
        </p>
      </div>
    </div>
  )
}
