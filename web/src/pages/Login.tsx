import { Server } from 'lucide-react'
import { useState, type FormEvent } from 'react'

import { Button, ErrorNote, Field, Input } from '@/components/ui'
import { useSession } from '@/lib/session'

export default function LoginPage() {
  const { needsSetup, login, setup } = useSession()
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [confirm, setConfirm] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  async function onSubmit(event: FormEvent) {
    event.preventDefault()
    setError(null)

    if (needsSetup && password !== confirm) {
      setError('两次输入的密码不一致')
      return
    }

    setBusy(true)
    try {
      if (needsSetup) {
        await setup(username, password)
      } else {
        await login(username, password)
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
            {needsSetup ? '初始化控制面板' : '登录控制面板'}
          </h1>
          <p className="text-xs leading-relaxed text-cc-muted">
            {needsSetup
              ? '创建第一个管理员账号。密码至少 10 位，且需同时包含字母和数字。'
              : '使用管理员账号登录以继续。'}
          </p>
        </div>

        <form onSubmit={onSubmit} className="panel-card space-y-4 p-5">
          <Field label="用户名">
            <Input
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              autoComplete="username"
              autoFocus
              required
              placeholder="admin"
            />
          </Field>

          <Field label="密码">
            <Input
              type="password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              autoComplete={needsSetup ? 'new-password' : 'current-password'}
              required
            />
          </Field>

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
            {needsSetup ? '创建账号并进入' : '登录'}
          </Button>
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
