import { Copy, KeyRound, Mail, Save, ShieldAlert, ShieldCheck, UploadCloud } from 'lucide-react'
import { useEffect, useState } from 'react'
import { useParams } from 'react-router-dom'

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
import {
  api,
  type AgentSettings,
  type FeatureSettings,
  type OAuthProviderSettings,
  type OAuthSettings,
  type PanelUpdateResult,
  type SMTPSettings,
} from '@/lib/api'
import { formatBytes, formatRelative, shortHash } from '@/lib/format'
import { useSession } from '@/lib/session'
import { useToast } from '@/lib/toast'
import { useResource } from '@/lib/useResource'

const ANTHROPIC_MODELS = ['claude-opus-5', 'claude-sonnet-5', 'claude-haiku-4-5', 'claude-opus-4-8']

export default function SettingsPage() {
  const { section = 'general' } = useParams<{ section: string }>()
  const page = {
    general: { title: '功能开关', description: '控制高权限和外部接入能力', content: <FeatureSettingsCard /> },
    agent: { title: 'Agent 设置', description: '模型接入、权限与系统提示', content: <AgentSettingsCard /> },
    oauth: { title: 'OAuth 接入', description: '配置飞书、钉钉和标准 OAuth2 Provider', content: <OAuthSettingsCard /> },
    smtp: { title: 'SMTP 邮件', description: '配置通知邮件服务器并发送测试邮件', content: <SMTPSettingsCard /> },
    security: { title: '账号与 2FA', description: '修改密码并管理验证器动态验证码', content: <><TwoFactorCard /><PasswordCard /></> },
    update: { title: '面板更新', description: '上传新版 Deploy Panel 并自动完成替换、重启和失败回滚', content: <PanelUpdateCard /> },
    audit: { title: '审计日志', description: '查看面板内的敏感操作和执行结果', content: <AuditCard /> },
  }[section] ?? { title: '设置', description: 'Panel 设置', content: <FeatureSettingsCard /> }

  return (
    <Page title={page.title} description={page.description}>
      <div className="space-y-4">{page.content}</div>
    </Page>
  )
}

function PanelUpdateCard() {
  const toast = useToast()
  const { user } = useSession()
  const loaded = useResource(() => api.system.panelUpdate(), [], { pollMs: 5000 })
  const [file, setFile] = useState<File | null>(null)
  const [confirmed, setConfirmed] = useState(false)
  const [progress, setProgress] = useState(0)
  const [busy, setBusy] = useState(false)
  const [status, setStatus] = useState('')

  async function submit() {
    if (!file || !confirmed) return
    setBusy(true)
    setProgress(0)
    setStatus('正在上传并校验新版 Panel…')
    try {
      const result = await api.system.uploadPanelUpdate(file, setProgress)
      setStatus(`已通过校验，正在从 ${loaded.data?.current_version || '当前版本'} 更新到 ${result.candidate.version}…`)
      toast.success('新版已通过校验，Panel 即将重启')
      if (!(await waitForPanelVersion(result.candidate.version))) {
        const finalStatus = await api.system.panelUpdate().catch(() => null)
        await loaded.reload()
        toast.error(
          finalStatus?.last?.state === 'rolled_back'
            ? '新版本未能正常启动，Panel 已自动恢复上一版本'
            : finalStatus?.last?.message || '等待新版 Panel 启动超时，请查看更新状态与服务日志',
        )
        setBusy(false)
        setStatus('')
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '面板更新失败')
      setBusy(false)
      setStatus('')
    }
  }

  async function waitForPanelVersion(expected: string) {
    const deadline = Date.now() + 120_000
    while (Date.now() < deadline) {
      await new Promise((resolve) => window.setTimeout(resolve, 1500))
      try {
        const health = await api.health()
        if (health.ok && health.version === expected) {
          window.location.reload()
          return true
        }
        const update = await api.system.panelUpdate()
        if (
          update.last?.to_version === expected &&
          (update.last.state === 'failed' || update.last.state === 'rolled_back')
        ) {
          return false
        }
      } catch {
        // A short connection failure is expected while systemd restarts Panel.
      }
    }
    return false
  }

  if (loaded.initial || !loaded.data) return <Loading />
  const data = loaded.data
  const canUpdate = data.available && user?.role === 'admin'

  return (
    <Card
      title="更新 Deploy Panel"
      description="上传当前服务器平台对应的 Panel 单文件可执行程序"
      actions={<Badge tone={canUpdate ? 'success' : 'warning'}>{canUpdate ? '可自动更新' : '当前不可用'}</Badge>}
    >
      {loaded.error && <ErrorNote>{loaded.error}</ErrorNote>}
      {!data.available && <ErrorNote>{data.reason}</ErrorNote>}
      {data.available && user?.role !== 'admin' && <ErrorNote>只有管理员可以更新 Panel</ErrorNote>}

      <dl className="mb-4 grid grid-cols-[6rem_1fr] gap-x-3 gap-y-2 rounded-cc-sm bg-cc-subtle p-3 text-xs">
        <dt className="text-cc-faint">当前版本</dt>
        <dd className="font-mono text-cc-fg">{data.current_version}</dd>
        <dt className="text-cc-faint">运行平台</dt>
        <dd className="font-mono text-cc-fg">{data.platform}/{data.arch}</dd>
        <dt className="text-cc-faint">程序路径</dt>
        <dd className="break-all font-mono text-cc-fg">{data.binary_path || '—'}</dd>
        <dt className="text-cc-faint">systemd 服务</dt>
        <dd className="font-mono text-cc-fg">{data.service_name}</dd>
      </dl>

      {data.last && <PanelUpdateState result={data.last} />}

      <div className="mt-4 space-y-4 border-t border-cc-border pt-4">
        <Field
          label="新版 Panel 可执行文件"
          hint="后端会校验操作系统、CPU 架构以及 `panel -version` 输出；不接受 ZIP 或业务应用安装包"
        >
          <input
            type="file"
            disabled={!canUpdate || busy}
            onChange={(event) => {
              setFile(event.target.files?.[0] ?? null)
              setConfirmed(false)
              setProgress(0)
            }}
            className="w-full cursor-pointer rounded-cc-sm border border-dashed border-cc-border bg-cc-subtle px-3 py-6 text-xs text-cc-muted file:mr-3 file:rounded-cc-xs file:border-0 file:bg-cc-accent file:px-3 file:py-1.5 file:text-xs file:text-cc-accent-fg disabled:cursor-not-allowed disabled:opacity-50"
          />
          {file && <p className="mt-1.5 text-xs text-cc-muted">{file.name} · {formatBytes(file.size)}</p>}
        </Field>

        <Toggle
          checked={confirmed}
          onChange={setConfirmed}
          disabled={!canUpdate || busy || !file}
          label="我确认这是当前服务器平台对应的 Deploy Panel 新版本"
          hint="更新会短暂中断面板连接，但不会停止面板托管的业务服务。启动失败会自动恢复上一版本。"
        />

        {busy && (
          <div>
            <div className="h-1.5 overflow-hidden rounded-full bg-cc-sunken">
              <div className="h-full bg-cc-accent transition-all" style={{ width: `${progress}%` }} />
            </div>
            <p className="mt-1 text-xs text-cc-muted">
              {progress < 100 ? `已上传 ${progress}%` : status}
            </p>
          </div>
        )}

        <div className="flex justify-end">
          <Button
            variant="danger"
            icon={<UploadCloud size={14} />}
            loading={busy}
            disabled={!canUpdate || !file || !confirmed}
            onClick={submit}
          >
            上传并更新 Panel
          </Button>
        </div>
      </div>
    </Card>
  )
}

function PanelUpdateState({ result }: { result: PanelUpdateResult }) {
  const tone =
    result.state === 'success'
      ? 'success'
      : result.state === 'failed'
        ? 'danger'
        : result.state === 'rolled_back'
          ? 'warning'
          : 'accent'
  const label = {
    scheduled: '等待更新',
    installing: '正在安装',
    restarting: '正在重启',
    success: '更新成功',
    rolling_back: '正在回滚',
    rolled_back: '已自动回滚',
    failed: '更新失败',
  }[result.state]
  return (
    <div className="rounded-cc-sm border border-cc-border p-3">
      <div className="flex flex-wrap items-center gap-2">
        <Badge tone={tone}>{label}</Badge>
        <span className="font-mono text-xs text-cc-fg">
          {result.from_version} → {result.to_version}
        </span>
      </div>
      <p className="mt-2 text-xs text-cc-muted">{result.message}</p>
      <div className="mt-1 flex flex-wrap gap-x-4 gap-y-1 text-[11px] text-cc-faint">
        <span>{formatRelative(result.updated_at)}</span>
        {result.size ? <span>{formatBytes(result.size)}</span> : null}
        {result.sha256 ? <span className="font-mono">sha256 {shortHash(result.sha256, 16)}</span> : null}
      </div>
    </div>
  )
}

function FeatureSettingsCard() {
  const toast = useToast()
  const loaded = useResource(() => api.settings.features(), [])
  const [form, setForm] = useState<FeatureSettings | null>(null)
  const [busy, setBusy] = useState(false)
  useEffect(() => { if (loaded.data) setForm(loaded.data) }, [loaded.data])
  if (loaded.initial || !form) return <Loading />

  const set = (key: keyof FeatureSettings, value: boolean) => setForm((old) => old ? { ...old, [key]: value } : old)
  async function save() {
    setBusy(true)
    try {
      setForm(await api.settings.saveFeatures(form!))
      toast.success('功能开关已保存')
    } catch (err) { toast.error(err instanceof Error ? err.message : '保存失败') }
    finally { setBusy(false) }
  }

  return (
    <Card title="功能开关" description="高风险能力默认关闭；修改后立即生效" actions={<Button variant="primary" icon={<Save size={14} />} loading={busy} onClick={save}>保存</Button>}>
      {loaded.error && <ErrorNote>{loaded.error}</ErrorNote>}
      <div className="space-y-5">
        <Toggle checked={form.quick_install_enabled} onChange={(v) => set('quick_install_enabled', v)} label="快捷安装" hint="允许后台执行固定的软件包安装命令。执行前仍需核对命令并输入确认文字。" />
        <Toggle checked={form.nginx_monitor_enabled} onChange={(v) => set('nginx_monitor_enabled', v)} label="Nginx 运行与日志监控" hint="允许读取 nginx systemd 状态，以及固定路径下的 access/error/journal 日志。" />
        <Toggle checked={form.oauth_login_enabled} onChange={(v) => set('oauth_login_enabled', v)} label="OAuth 登录接入" hint="OAuth Provider 的全局开关；各平台仍需在 OAuth 页面单独启用。" />
        <Toggle checked={form.smtp_enabled} onChange={(v) => set('smtp_enabled', v)} label="邮件通知" hint="SMTP 的全局功能开关；连接参数与测试邮件在 SMTP 页面配置。" />
      </div>
    </Card>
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

type OAuthProviderKey = keyof OAuthSettings

function OAuthSettingsCard() {
  const toast = useToast()
  const loaded = useResource(() => api.settings.oauth(), [])
  const [form, setForm] = useState<OAuthSettings | null>(null)
  const [active, setActive] = useState<OAuthProviderKey>('feishu')
  const [secrets, setSecrets] = useState<Record<OAuthProviderKey, string>>({ feishu: '', dingtalk: '', generic: '' })
  const [busy, setBusy] = useState(false)
  useEffect(() => { if (loaded.data) setForm(loaded.data.settings) }, [loaded.data])
  if (loaded.initial || !form) return <Loading />

  const labels: Record<OAuthProviderKey, string> = { feishu: '飞书', dingtalk: '钉钉', generic: '基础 OAuth2' }
  const provider = form[active]
  const setProvider = <K extends keyof OAuthProviderSettings>(key: K, value: OAuthProviderSettings[K]) =>
    setForm((old) => old ? { ...old, [active]: { ...old[active], [key]: value } } : old)

  async function save() {
    const current = form
    if (!current) return
    setBusy(true)
    try {
      const payload = Object.fromEntries((Object.keys(current) as OAuthProviderKey[]).map((key) => [
        key, { ...current[key], client_secret: secrets[key].trim() || undefined },
      ])) as OAuthSettings
      const result = await api.settings.saveOAuth(payload)
      setForm(result.settings)
      setSecrets({ feishu: '', dingtalk: '', generic: '' })
      toast.success('OAuth 配置已保存')
    } catch (err) { toast.error(err instanceof Error ? err.message : '保存失败') }
    finally { setBusy(false) }
  }

  const callback = loaded.data?.callback_urls[active] ?? ''
  return (
    <Card title="第三方登录 Provider" description="Client Secret 只保存在服务端，读取配置时仅返回“已配置”状态" actions={<Button variant="primary" icon={<Save size={14} />} loading={busy} onClick={save}>保存</Button>}>
      {loaded.error && <ErrorNote>{loaded.error}</ErrorNote>}
      <div className="mb-5 flex gap-1 border-b border-cc-border">
        {(Object.keys(labels) as OAuthProviderKey[]).map((key) => (
          <button key={key} type="button" onClick={() => setActive(key)} className={active === key ? 'border-b-2 border-cc-accent px-3 py-2 text-xs font-medium text-cc-accent' : 'px-3 py-2 text-xs text-cc-muted hover:text-cc-fg'}>{labels[key]}</button>
        ))}
      </div>
      <div className="space-y-4">
        <Toggle checked={provider.enabled} onChange={(v) => setProvider('enabled', v)} label={`启用${labels[active]}`} hint="Provider 默认关闭。启用前请先在第三方平台登记下面的回调地址。" />
        <Field label="回调地址" hint="复制到第三方平台的 Redirect URI / Callback URL 白名单">
          <div className="flex gap-2"><Input value={callback} readOnly className="font-mono text-xs" /><Button icon={<Copy size={13} />} onClick={() => { void navigator.clipboard.writeText(callback); toast.success('回调地址已复制') }}>复制</Button></div>
        </Field>
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label="Client ID"><Input value={provider.client_id} onChange={(e) => setProvider('client_id', e.target.value)} autoComplete="off" /></Field>
          <Field label="Client Secret" hint={provider.has_client_secret ? '已配置；留空表示不修改' : '尚未配置'}>
            <div className="flex items-center gap-2"><Input type="password" value={secrets[active]} onChange={(e) => setSecrets((old) => ({ ...old, [active]: e.target.value }))} placeholder={provider.has_client_secret ? '••••••••（已保存）' : '填写密钥'} autoComplete="new-password" />{provider.has_client_secret && <Badge tone="success">已配置</Badge>}</div>
          </Field>
          <Field label="授权地址" className="sm:col-span-2"><Input value={provider.authorization_url} onChange={(e) => setProvider('authorization_url', e.target.value)} className="font-mono text-xs" /></Field>
          <Field label="Token 地址" className="sm:col-span-2"><Input value={provider.token_url} onChange={(e) => setProvider('token_url', e.target.value)} className="font-mono text-xs" /></Field>
          <Field label="用户信息地址" className="sm:col-span-2"><Input value={provider.user_info_url} onChange={(e) => setProvider('user_info_url', e.target.value)} className="font-mono text-xs" /></Field>
          <Field label="Scopes"><Input value={provider.scopes} onChange={(e) => setProvider('scopes', e.target.value)} className="font-mono text-xs" /></Field>
          <Field label="用户名字段" hint="支持 data.name 这类点路径；字段值必须与现有本地用户名一致，不会自动创建管理员"><Input value={provider.username_claim} onChange={(e) => setProvider('username_claim', e.target.value)} className="font-mono text-xs" /></Field>
        </div>
      </div>
    </Card>
  )
}

function SMTPSettingsCard() {
  const toast = useToast()
  const loaded = useResource(() => api.settings.smtp(), [])
  const [form, setForm] = useState<SMTPSettings | null>(null)
  const [password, setPassword] = useState('')
  const [recipient, setRecipient] = useState('')
  const [busy, setBusy] = useState(false)
  const [testing, setTesting] = useState(false)
  useEffect(() => { if (loaded.data) setForm(loaded.data) }, [loaded.data])
  if (loaded.initial || !form) return <Loading />
  const set = <K extends keyof SMTPSettings>(key: K, value: SMTPSettings[K]) => setForm((old) => old ? { ...old, [key]: value } : old)

  async function save() {
    setBusy(true)
    try {
      const saved = await api.settings.saveSMTP({ ...form!, password: password.trim() || undefined })
      setForm(saved); setPassword(''); toast.success('SMTP 配置已保存')
    } catch (err) { toast.error(err instanceof Error ? err.message : '保存失败') }
    finally { setBusy(false) }
  }
  async function test() {
    setTesting(true)
    try { await api.settings.testSMTP(recipient); toast.success('测试邮件已发送') }
    catch (err) { toast.error(err instanceof Error ? err.message : '发送失败') }
    finally { setTesting(false) }
  }

  return (
    <Card title="SMTP 服务器" description="保存连接参数后，可向指定地址发送真实测试邮件" actions={<Button variant="primary" icon={<Save size={14} />} loading={busy} onClick={save}>保存</Button>}>
      {loaded.error && <ErrorNote>{loaded.error}</ErrorNote>}
      <div className="space-y-5">
        <Toggle checked={form.enabled} onChange={(v) => set('enabled', v)} label="启用当前 SMTP 配置" hint="同时需要在功能开关页面开启邮件通知总开关。" />
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label="SMTP 主机"><Input value={form.host} onChange={(e) => set('host', e.target.value)} placeholder="smtp.example.com" /></Field>
          <Field label="端口"><Input type="number" value={form.port} min={1} max={65535} onChange={(e) => set('port', Number(e.target.value))} /></Field>
          <Field label="TLS 模式"><Select value={form.tls_mode} onChange={(e) => set('tls_mode', e.target.value as SMTPSettings['tls_mode'])}><option value="starttls">STARTTLS（通常 587）</option><option value="tls">隐式 TLS（通常 465）</option><option value="none">无加密</option></Select></Field>
          <Field label="用户名"><Input value={form.username} onChange={(e) => set('username', e.target.value)} autoComplete="off" /></Field>
          <Field label="密码" hint={form.has_password ? '已保存；留空表示不修改' : '尚未配置'} className="sm:col-span-2"><div className="flex items-center gap-2"><Input type="password" value={password} onChange={(e) => setPassword(e.target.value)} placeholder={form.has_password ? '••••••••（已保存）' : ''} autoComplete="new-password" />{form.has_password && <Badge tone="success">已配置</Badge>}</div></Field>
          <Field label="发件人名称"><Input value={form.from_name} onChange={(e) => set('from_name', e.target.value)} placeholder="Panel" /></Field>
          <Field label="发件邮箱"><Input type="email" value={form.from_address} onChange={(e) => set('from_address', e.target.value)} placeholder="panel@example.com" /></Field>
        </div>
        <div className="rounded-cc-sm border border-cc-border bg-cc-subtle p-3">
          <p className="mb-2 flex items-center gap-2 text-xs font-medium text-cc-fg"><Mail size={14} />发送测试邮件</p>
          <div className="flex gap-2"><Input type="email" value={recipient} onChange={(e) => setRecipient(e.target.value)} placeholder="收件邮箱" /><Button loading={testing} disabled={!recipient || !form.enabled} onClick={test}>发送测试</Button></div>
        </div>
      </div>
    </Card>
  )
}

function TwoFactorCard() {
  const toast = useToast()
  const status = useResource(() => api.auth.twoFactorStatus(), [])
  const [setup, setSetup] = useState<{ secret: string; otpauth_uri: string } | null>(null)
  const [code, setCode] = useState('')
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)
  if (status.initial) return <Card title="双重验证"><Loading /></Card>

  async function beginSetup() {
    setBusy(true)
    try { setSetup(await api.auth.setupTwoFactor()); setCode('') }
    catch (err) { toast.error(err instanceof Error ? err.message : '生成密钥失败') }
    finally { setBusy(false) }
  }
  async function enable() {
    setBusy(true)
    try { await api.auth.enableTwoFactor(code); toast.success('双重验证已启用'); setSetup(null); setCode(''); await status.reload() }
    catch (err) { toast.error(err instanceof Error ? err.message : '验证失败') }
    finally { setBusy(false) }
  }
  async function disable() {
    setBusy(true)
    try { await api.auth.disableTwoFactor(password, code); toast.success('双重验证已关闭'); setPassword(''); setCode(''); await status.reload() }
    catch (err) { toast.error(err instanceof Error ? err.message : '关闭失败') }
    finally { setBusy(false) }
  }

  return (
    <Card title="验证器双重验证（TOTP）" description="登录密码通过后，还需要输入验证器应用当前显示的 6 位验证码" actions={<Badge tone={status.data?.enabled ? 'success' : 'neutral'}>{status.data?.enabled ? '已启用' : '未启用'}</Badge>}>
      {status.error && <ErrorNote>{status.error}</ErrorNote>}
      {status.data?.enabled ? (
        <div className="space-y-4">
          <div className="flex items-start gap-2 rounded-cc-sm bg-cc-success-subtle px-3 py-2 text-xs leading-relaxed text-cc-success"><ShieldCheck size={15} className="mt-px shrink-0" />账号已受动态验证码保护。关闭时必须同时验证当前密码和动态验证码。</div>
          <div className="grid gap-4 sm:grid-cols-2"><Field label="当前密码"><Input type="password" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="current-password" /></Field><Field label="动态验证码"><Input value={code} onChange={(e) => setCode(e.target.value.replace(/\D/g, '').slice(0, 6))} inputMode="numeric" autoComplete="one-time-code" className="font-mono" /></Field></div>
          <Button variant="danger" loading={busy} disabled={!password || code.length !== 6} onClick={disable}>关闭双重验证</Button>
        </div>
      ) : setup ? (
        <div className="space-y-4">
          <p className="text-xs leading-relaxed text-cc-muted">在 Google Authenticator、Microsoft Authenticator、1Password 等应用中手动添加下面的密钥，然后输入生成的验证码完成绑定。</p>
          <Field label="密钥"><div className="flex gap-2"><Input value={setup.secret} readOnly className="font-mono tracking-wider" /><Button icon={<Copy size={13} />} onClick={() => void navigator.clipboard.writeText(setup.secret)}>复制</Button></div></Field>
          <Field label="otpauth URI" hint="支持 URI 导入的验证器可以直接使用"><Input value={setup.otpauth_uri} readOnly className="font-mono text-xs" /></Field>
          <Field label="动态验证码"><Input value={code} onChange={(e) => setCode(e.target.value.replace(/\D/g, '').slice(0, 6))} inputMode="numeric" autoComplete="one-time-code" className="max-w-xs font-mono" /></Field>
          <div className="flex gap-2"><Button variant="primary" loading={busy} disabled={code.length !== 6} onClick={enable}>验证并启用</Button><Button variant="ghost" onClick={() => { setSetup(null); setCode('') }}>取消</Button></div>
        </div>
      ) : (
        <div className="flex items-center justify-between gap-4"><p className="text-xs leading-relaxed text-cc-muted">启用后，所有密码登录都会进入二步验证。密钥只在绑定过程中显示一次。</p><Button icon={<ShieldCheck size={14} />} loading={busy} onClick={beginSetup}>开始设置</Button></div>
      )}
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
