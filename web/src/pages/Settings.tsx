import { KeyRound, Save, ShieldAlert } from 'lucide-react'
import { useEffect, useState } from 'react'

import { Page } from '@/components/Layout'
import {
  Badge,
  Button,
  Card,
  ErrorNote,
  Field,
  Input,
  Loading,
  Select,
  Textarea,
  Toggle,
} from '@/components/ui'
import { api, type AgentSettings } from '@/lib/api'
import { formatRelative } from '@/lib/format'
import { useSession } from '@/lib/session'
import { useToast } from '@/lib/toast'
import { useResource } from '@/lib/useResource'

const ANTHROPIC_MODELS = ['claude-opus-5', 'claude-sonnet-5', 'claude-haiku-4-5', 'claude-opus-4-8']

export default function SettingsPage() {
  return (
    <Page title="设置" description="Agent 接入、账号安全与操作审计">
      <div className="space-y-4">
        <AgentSettingsCard />
        <PasswordCard />
        <AuditCard />
      </div>
    </Page>
  )
}

function AgentSettingsCard() {
  const toast = useToast()
  const loaded = useResource(() => api.agent.settings(), [])
  const [form, setForm] = useState<AgentSettings | null>(null)
  const [apiKey, setApiKey] = useState('')
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    if (loaded.data) setForm(loaded.data)
  }, [loaded.data])

  if (loaded.initial || !form) return <Card title="Agent"><Loading /></Card>

  const set = <K extends keyof AgentSettings,>(key: K, value: AgentSettings[K]) =>
    setForm((prev) => (prev ? { ...prev, [key]: value } : prev))

  async function save() {
    if (!form) return
    setBusy(true)
    try {
      // An empty key field means "keep the stored one"; sending an empty string
      // must not silently clear a working configuration.
      const saved = await api.agent.saveSettings({
        ...form,
        api_key: apiKey.trim() || undefined,
      })
      setForm(saved)
      setApiKey('')
      toast.success('已保存')
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '保存失败')
    } finally {
      setBusy(false)
    }
  }

  const isAnthropic = form.provider === 'anthropic'
  const isOpenAI = form.provider === 'openai'

  return (
    <Card
      title="Agent"
      description="服务端持有 API Key，浏览器永远拿不到它"
      actions={
        <Button variant="primary" icon={<Save size={14} />} loading={busy} onClick={save}>
          保存
        </Button>
      }
    >
      {loaded.error && <ErrorNote>{loaded.error}</ErrorNote>}

      <div className="grid gap-4 sm:grid-cols-2">
        <Field label="Provider">
          <Select
            value={form.provider}
            onChange={(e) => set('provider', e.target.value as AgentSettings['provider'])}
          >
            <option value="mock">mock — 不接模型，只演示界面</option>
            <option value="anthropic">anthropic — Claude Messages API</option>
            <option value="openai">openai — 任何 OpenAI 兼容端点</option>
          </Select>
        </Field>

        <Field
          label="模型"
          hint={isAnthropic ? '推荐 claude-opus-5' : isOpenAI ? '按你的端点填写' : undefined}
        >
          {isAnthropic ? (
            <Select value={form.model} onChange={(e) => set('model', e.target.value)}>
              {ANTHROPIC_MODELS.map((m) => (
                <option key={m} value={m}>
                  {m}
                </option>
              ))}
              {!ANTHROPIC_MODELS.includes(form.model) && (
                <option value={form.model}>{form.model}</option>
              )}
            </Select>
          ) : (
            <Input
              value={form.model}
              onChange={(e) => set('model', e.target.value)}
              placeholder="gpt-4o-mini / deepseek-chat / qwen2.5:14b"
              className="font-mono"
            />
          )}
        </Field>

        <Field
          label="Base URL"
          hint={
            isAnthropic
              ? '留空使用 https://api.anthropic.com/v1'
              : '例如 https://api.deepseek.com/v1、http://127.0.0.1:11434/v1'
          }
          className="sm:col-span-2"
        >
          <Input
            value={form.base_url}
            onChange={(e) => set('base_url', e.target.value)}
            placeholder={isAnthropic ? 'https://api.anthropic.com/v1' : 'https://api.openai.com/v1'}
            className="font-mono"
            disabled={form.provider === 'mock'}
          />
        </Field>

        <Field
          label="API Key"
          hint={
            form.has_api_key
              ? '已保存一个 Key。留空表示不修改，填入新值则覆盖。'
              : '本地 Ollama / vLLM 这类不需要鉴权的端点可以留空。'
          }
          className="sm:col-span-2"
        >
          <div className="flex items-center gap-2">
            <Input
              type="password"
              value={apiKey}
              onChange={(e) => setApiKey(e.target.value)}
              placeholder={form.has_api_key ? '••••••••（已保存）' : 'sk-…'}
              className="font-mono"
              disabled={form.provider === 'mock'}
              autoComplete="off"
            />
            {form.has_api_key && <Badge tone="success">已配置</Badge>}
          </div>
        </Field>

        <Field label="最大输出 tokens">
          <Input
            type="number"
            value={form.max_tokens}
            onChange={(e) => set('max_tokens', Number(e.target.value))}
            min={256}
            max={128000}
          />
        </Field>

        {isAnthropic && (
          <>
            <Field label="思考模式" hint="adaptive 由模型自行决定思考深度">
              <Select value={form.thinking} onChange={(e) => set('thinking', e.target.value)}>
                <option value="adaptive">adaptive（推荐）</option>
                <option value="off">关闭</option>
              </Select>
            </Field>
            <Field label="Effort" hint="控制思考深度与总体开销">
              <Select value={form.effort} onChange={(e) => set('effort', e.target.value)}>
                {['low', 'medium', 'high', 'xhigh', 'max'].map((e) => (
                  <option key={e} value={e}>
                    {e}
                  </option>
                ))}
              </Select>
            </Field>
          </>
        )}

        <Field
          label="附加系统提示"
          hint="追加在面板内置提示之后，用来补充你这台机器的特殊约定"
          className="sm:col-span-2"
        >
          <Textarea
            value={form.system_prompt}
            onChange={(e) => set('system_prompt', e.target.value)}
            rows={4}
            placeholder="例如：生产环境灰度权重一次不要超过 10%；数据库相关操作一律先问我。"
          />
        </Field>
      </div>

      <div className="mt-5 space-y-3 rounded-cc-sm border border-cc-warning/30 bg-cc-warning-subtle p-3">
        <div className="flex items-center gap-2 text-xs font-medium text-cc-warning">
          <ShieldAlert size={14} />
          权限开关
        </div>
        <Toggle
          checked={form.allow_write}
          onChange={(v) => set('allow_write', v)}
          label="允许 Agent 执行变更操作"
          hint="调整灰度权重、提升/回滚、重启服务、写 nginx 配置、触发定时任务。关闭时这些工具不会出现在模型可见的列表里。"
        />
        <Toggle
          checked={form.allow_shell}
          onChange={(v) => set('allow_shell', v)}
          label="允许 Agent 执行 shell 命令"
          hint="风险最高的一项。即便打开，每一条命令仍然需要你在对话里点击确认后才会执行。"
        />
      </div>
    </Card>
  )
}

function PasswordCard() {
  const toast = useToast()
  const { refresh } = useSession()
  const [oldPassword, setOldPassword] = useState('')
  const [newPassword, setNewPassword] = useState('')
  const [confirm, setConfirm] = useState('')
  const [busy, setBusy] = useState(false)

  async function submit() {
    if (newPassword !== confirm) {
      toast.error('两次输入的新密码不一致')
      return
    }
    setBusy(true)
    try {
      await api.auth.changePassword(oldPassword, newPassword)
      toast.success('密码已修改，所有会话已失效，请重新登录')
      setOldPassword('')
      setNewPassword('')
      setConfirm('')
      // The server dropped every session including this one; refreshing lands
      // the user on the login screen rather than on a page that 401s.
      await refresh()
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '修改失败')
    } finally {
      setBusy(false)
    }
  }

  return (
    <Card
      title="修改密码"
      description="修改后所有已登录的会话都会立即失效，包括当前这个"
      actions={
        <Button
          icon={<KeyRound size={14} />}
          loading={busy}
          onClick={submit}
          disabled={!oldPassword || !newPassword}
        >
          修改密码
        </Button>
      }
    >
      <div className="grid gap-4 sm:grid-cols-3">
        <Field label="当前密码">
          <Input
            type="password"
            value={oldPassword}
            onChange={(e) => setOldPassword(e.target.value)}
            autoComplete="current-password"
          />
        </Field>
        <Field label="新密码" hint="至少 10 位，含字母和数字">
          <Input
            type="password"
            value={newPassword}
            onChange={(e) => setNewPassword(e.target.value)}
            autoComplete="new-password"
          />
        </Field>
        <Field label="确认新密码">
          <Input
            type="password"
            value={confirm}
            onChange={(e) => setConfirm(e.target.value)}
            autoComplete="new-password"
          />
        </Field>
      </div>
    </Card>
  )
}

function AuditCard() {
  const audit = useResource(() => api.system.audit(200), [])

  return (
    <Card title="操作审计" description="面板内所有变更操作，包括 Agent 代为执行的" bodyClassName="p-0">
      {audit.initial ? (
        <Loading />
      ) : (
        <div className="max-h-[28rem] overflow-auto">
          <table className="panel-table">
            <thead className="sticky top-0 bg-cc-surface">
              <tr>
                <th className="w-32">时间</th>
                <th className="w-32">操作者</th>
                <th className="w-40">动作</th>
                <th>对象 / 详情</th>
                <th className="w-16">结果</th>
              </tr>
            </thead>
            <tbody>
              {(audit.data?.entries ?? []).map((entry) => (
                <tr key={entry.id}>
                  <td className="whitespace-nowrap text-xs text-cc-muted">
                    {formatRelative(entry.created_at)}
                  </td>
                  <td className="text-xs">{entry.actor || '—'}</td>
                  <td className="font-mono text-[11px]">{entry.action}</td>
                  <td>
                    <div className="truncate text-xs text-cc-fg" title={entry.target}>
                      {entry.target || '—'}
                    </div>
                    {entry.detail && (
                      <div className="mt-0.5 line-clamp-2 text-[11px] text-cc-faint">
                        {entry.detail}
                      </div>
                    )}
                  </td>
                  <td>
                    {entry.ok ? <Badge tone="success">成功</Badge> : <Badge tone="danger">失败</Badge>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </Card>
  )
}
