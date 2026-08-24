/**
 * The panel's HTTP client.
 *
 * One module owns the CSRF token, error shape and JSON handling so no component
 * ever calls fetch directly — every mutating request must carry the token, and
 * that is easy to forget one call site at a time.
 */

export class ApiError extends Error {
  readonly status: number
  /** Some endpoints return partial results alongside an error (nginx -t output,
   *  a failed deploy's log). Keeping the body means the UI can show it. */
  readonly body: unknown

  constructor(message: string, status: number, body?: unknown) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.body = body
  }
}

let csrfToken = ''

export function setCsrfToken(token: string) {
  csrfToken = token
}

export function getCsrfToken() {
  return csrfToken
}

type RequestOptions = {
  method?: string
  body?: unknown
  signal?: AbortSignal
  /** Set for multipart uploads, where the browser must pick the boundary. */
  raw?: BodyInit
}

async function request<T>(path: string, options: RequestOptions = {}): Promise<T> {
  const method = options.method ?? 'GET'
  const headers: Record<string, string> = { Accept: 'application/json' }

  if (method !== 'GET' && method !== 'HEAD') {
    headers['X-CSRF-Token'] = csrfToken
  }

  let body: BodyInit | undefined
  if (options.raw !== undefined) {
    body = options.raw
  } else if (options.body !== undefined) {
    headers['Content-Type'] = 'application/json'
    body = JSON.stringify(options.body)
  }

  const response = await fetch(path, {
    method,
    headers,
    body,
    signal: options.signal,
    credentials: 'same-origin',
  })

  const text = await response.text()
  let parsed: unknown = null
  if (text) {
    try {
      parsed = JSON.parse(text)
    } catch {
      parsed = text
    }
  }

  if (!response.ok) {
    const message =
      (parsed && typeof parsed === 'object' && 'error' in parsed
        ? String((parsed as { error: unknown }).error)
        : null) ?? `请求失败 (HTTP ${response.status})`

    // Announce a dead session once, centrally. Every page would otherwise need
    // its own "did this 401 mean I should redirect" branch.
    if (response.status === 401) {
      csrfToken = ''
      window.dispatchEvent(new CustomEvent('panel:unauthorized'))
    }

    throw new ApiError(message, response.status, parsed)
  }

  return parsed as T
}

const get = <T,>(path: string, signal?: AbortSignal) => request<T>(path, { signal })
const post = <T,>(path: string, body?: unknown) => request<T>(path, { method: 'POST', body })
const put = <T,>(path: string, body?: unknown) => request<T>(path, { method: 'PUT', body })
const patch = <T,>(path: string, body?: unknown) => request<T>(path, { method: 'PATCH', body })
const del = <T,>(path: string) => request<T>(path, { method: 'DELETE' })

// ---------------------------------------------------------------- types

export type User = {
  id: number
  username: string
  role: string
  disabled: boolean
  created_at: string
  last_login_at: string | null
}

export type LoginResult = {
  user?: User
  csrf_token?: string
  requires_2fa?: boolean
  challenge_token?: string
}

export type Bootstrap = {
  needs_setup: boolean
  user: User | null
  csrf_token?: string
  features: { terminal: boolean; platform: string; systemd: boolean }
}

export type AuditEntry = {
  id: number
  actor: string
  action: string
  target: string
  detail: string
  ok: boolean
  ip: string
  created_at: string
}

export type UsageStat = {
  total_bytes: number
  used_bytes: number
  percent: number
  available: boolean
}

export type SystemOverview = {
  hostname: string
  platform: string
  arch: string
  go_version: string
  started_at: string
  uptime_seconds: number
  load_avg: number[] | null
  cpu_count: number
  memory: UsageStat
  disk: UsageStat
  nginx_version: string
  nginx_ok: boolean
  nginx_test: string
  counts: Record<string, number>
  warnings: string[]
  recent_audit: AuditEntry[]
}

export type PanelUpdateResult = {
  state: 'scheduled' | 'installing' | 'restarting' | 'success' | 'rolling_back' | 'rolled_back' | 'failed'
  message: string
  from_version: string
  to_version: string
  sha256?: string
  size?: number
  backup_path?: string
  updated_at: string
}

export type PanelUpdateStatus = {
  available: boolean
  reason?: string
  current_version: string
  platform: string
  arch: string
  binary_path: string
  service_name: string
  last?: PanelUpdateResult
}

export type PanelUpdateResponse = {
  scheduled: boolean
  candidate: { version: string; sha256: string; size: number }
  message: string
}

export type NginxNode = {
  name: string
  params: string[]
  comments?: string[]
  inline_comment?: string
  block?: NginxNode[]
  has_block: boolean
}

export type ServerSummary = {
  listen: string[]
  server_name: string[]
  locations: string[]
  ssl: boolean
  root?: string
}

export type FileSummary = {
  servers: ServerSummary[]
  upstreams: string[]
  parse_error?: string
}

export type NginxFile = {
  path: string
  name: string
  dir: string
  size: number
  mod_time: string
  is_symlink: boolean
  link_to?: string
  managed: boolean
  panel_owned: boolean
  summary: FileSummary
}

export type NginxFileDetail = {
  path: string
  content: string
  tree: NginxNode[]
  parse_error: string
  summary: FileSummary
  panel_owned: boolean
}

export type NginxWriteResult = {
  path: string
  backup_id: number
  test_output: string
  reloaded: boolean
  rolled_back: boolean
}

export type NginxBackup = {
  id: number
  path: string
  content?: string
  actor: string
  note: string
  created_at: string
  size: number
}

export type NginxStatus = {
  available: boolean
  version: string
  config_ok: boolean
  config_test: string
  loaded: boolean
  active_state: string
  sub_state: string
  main_pid: number
  restarts: number
  memory_bytes: number
  since: string
  error?: string
  checked_at: string
}

export type NginxLogs = {
  kind: 'access' | 'error' | 'journal'
  source: string
  content: string
  lines: number
  fetched_at: string
}

export type FeatureSettings = {
  quick_install_enabled: boolean
  nginx_monitor_enabled: boolean
  oauth_login_enabled: boolean
  smtp_enabled: boolean
}

export type OAuthProviderSettings = {
  enabled: boolean
  client_id: string
  client_secret?: string
  has_client_secret: boolean
  authorization_url: string
  token_url: string
  user_info_url: string
  scopes: string
  username_claim: string
}

export type OAuthSettings = {
  feishu: OAuthProviderSettings
  dingtalk: OAuthProviderSettings
  generic: OAuthProviderSettings
}

export type OAuthSettingsResponse = {
  settings: OAuthSettings
  callback_urls: Record<keyof OAuthSettings, string>
}

export type SMTPSettings = {
  enabled: boolean
  host: string
  port: number
  username: string
  password?: string
  has_password: boolean
  from_name: string
  from_address: string
  tls_mode: 'starttls' | 'tls' | 'none'
}

export type TwoFactorStatus = {
  enabled: boolean
  confirmed_at?: string | null
}

export type InstallerPackage = {
  id: string
  name: string
  description: string
  command: string
  installed: boolean
  available: boolean
  confirm: string
}

export type InstallJob = {
  id: number
  package_id: string
  package_name: string
  command: string
  status: 'pending' | 'running' | 'success' | 'failed'
  output: string
  exit_code: number | null
  actor: string
  started_at: string | null
  finished_at: string | null
  created_at: string
}

export type App = {
  id: number
  name: string
  description: string
  exec_args: string
  env: string
  workdir: string
  port_env: string
  health_path: string
  blue_port: number
  green_port: number
  active_slot: 'blue' | 'green'
  canary_weight: number
  canary_header: string
  upstream_name: string
  domain: string
  manage_nginx: boolean
  created_at: string
  updated_at: string
}

export type Release = {
  id: number
  app_id: number
  version: string
  filename: string
  path: string
  sha256: string
  size: number
  notes: string
  uploaded_by: string
  created_at: string
}

export type UnitStatus = {
  unit: string
  slot: string
  port: number
  loaded: boolean
  active_state: string
  sub_state: string
  main_pid: number
  n_restarts: number
  since: string | null
  memory_bytes: number
  error?: string
}

export type SlotView = {
  slot: 'blue' | 'green'
  port: number
  is_active: boolean
  weight: number
  release: Release | null
  unit: UnitStatus
  healthy?: boolean
  health_msg?: string
}

export type AppView = {
  app: App
  slots: SlotView[]
  releases: Release[]
  nginx_file: string
  nginx_owned: boolean
}

export type Deployment = {
  id: number
  app_id: number
  release_id: number | null
  slot: string
  status: string
  log: string
  actor: string
  started_at: string
  finished_at: string | null
}

export type DeployResult = {
  deployment_id: number
  slot: string
  status: string
  log: string
  canary_weight: number
}

export type CronRun = {
  id: number
  job_id: number
  status: string
  exit_code: number
  output: string
  trigger: string
  started_at: string
  finished_at: string | null
}

export type CronJob = {
  id: number
  name: string
  schedule: string
  command: string
  workdir: string
  env: string
  timeout_sec: number
  enabled: boolean
  created_at: string
  updated_at: string
  next_run?: string | null
  last_run?: CronRun | null
}

export type AgentSettings = {
  provider: 'anthropic' | 'openai' | 'mock'
  base_url: string
  api_key?: string
  model: string
  max_tokens: number
  temperature: number
  thinking: string
  effort: string
  system_prompt: string
  allow_write: boolean
  allow_shell: boolean
  has_api_key: boolean
}

export type Conversation = {
  id: string
  title: string
  agentId: string
  createdAt: string
  updatedAt: string
}

/**
 * A terminal session. It lives on the server independently of any WebSocket:
 * `clients: 0` means detached but still running, not dead.
 */
export type TerminalSession = {
  id: string
  name: string
  owner: string
  created_at: string
  clients: number
  cols: number
  rows: number
  last_activity: string
  exited: boolean
  exit_message?: string
  pid: number
}

// ---------------------------------------------------------------- endpoints

export const api = {
  health: () => get<{ ok: boolean; version: string }>('/api/health'),
  bootstrap: () => get<Bootstrap>('/api/bootstrap'),

  auth: {
    login: (username: string, password: string) =>
      post<LoginResult>('/api/auth/login', { username, password }),
    verify2FA: (challengeToken: string, code: string) =>
      post<LoginResult>('/api/auth/2fa/verify', {
        challenge_token: challengeToken,
        code,
      }),
    setup: (username: string, password: string) =>
      post<{ user: User; csrf_token: string }>('/api/auth/setup', { username, password }),
    logout: () => post<{ ok: boolean }>('/api/auth/logout'),
    changePassword: (oldPassword: string, newPassword: string) =>
      post<{ ok: boolean; relogin: boolean }>('/api/auth/password', {
        old_password: oldPassword,
        new_password: newPassword,
      }),
    twoFactorStatus: () => get<TwoFactorStatus>('/api/auth/2fa'),
    setupTwoFactor: () => post<{ secret: string; otpauth_uri: string }>('/api/auth/2fa/setup'),
    enableTwoFactor: (code: string) => post<{ ok: boolean }>('/api/auth/2fa/enable', { code }),
    disableTwoFactor: (password: string, code: string) =>
      post<{ ok: boolean }>('/api/auth/2fa/disable', { password, code }),
    oauthProviders: () => get<{ providers: Array<{ id: string; name: string; start_url: string }> }>('/api/auth/oauth/providers'),
  },

  system: {
    overview: (signal?: AbortSignal) => get<SystemOverview>('/api/system/overview', signal),
    audit: (limit = 100) => get<{ entries: AuditEntry[] }>(`/api/system/audit?limit=${limit}`),
    installers: (limit = 20) =>
      get<{
        enabled: boolean
        manager: string
        packages: InstallerPackage[]
        jobs: InstallJob[]
      }>(`/api/system/installers?limit=${limit}`),
    install: (id: string, confirm: string) =>
      post<InstallJob>(`/api/system/installers/${encodeURIComponent(id)}`, { confirm }),
    installJob: (id: number) => get<InstallJob>(`/api/system/install-jobs/${id}`),
    panelUpdate: () => get<PanelUpdateStatus>('/api/system/update'),
    uploadPanelUpdate: (file: File, onProgress?: (pct: number) => void) =>
      uploadPanelUpdate(file, onProgress),
  },

  settings: {
    features: () => get<FeatureSettings>('/api/settings/features'),
    saveFeatures: (payload: FeatureSettings) => put<FeatureSettings>('/api/settings/features', payload),
    oauth: () => get<OAuthSettingsResponse>('/api/settings/oauth'),
    saveOAuth: (payload: OAuthSettings) => put<OAuthSettingsResponse>('/api/settings/oauth', payload),
    smtp: () => get<SMTPSettings>('/api/settings/smtp'),
    saveSMTP: (payload: SMTPSettings) => put<SMTPSettings>('/api/settings/smtp', payload),
    testSMTP: (recipient: string) => post<{ ok: boolean }>('/api/settings/smtp/test', { recipient }),
  },

  nginx: {
    files: () =>
      get<{ files: NginxFile[]; managed_dirs: string[]; main_conf: string }>('/api/nginx/files'),
    read: (path: string) => get<NginxFileDetail>(`/api/nginx/file?path=${encodeURIComponent(path)}`),
    write: (payload: {
      path: string
      content?: string
      tree?: NginxNode[]
      use_tree?: boolean
      reload?: boolean
      note?: string
    }) =>
      put<NginxWriteResult>('/api/nginx/file', {
        path: payload.path,
        content: payload.content ?? '',
        tree: payload.tree ?? [],
        use_tree: payload.use_tree ?? false,
        reload: payload.reload ?? true,
        note: payload.note ?? '',
      }),
    remove: (path: string) => del<{ ok: boolean }>(`/api/nginx/file?path=${encodeURIComponent(path)}`),
    parse: (content: string) =>
      post<{ tree: NginxNode[]; parse_error: string; summary: FileSummary }>('/api/nginx/parse', {
        content,
      }),
    render: (tree: NginxNode[]) => post<{ content: string }>('/api/nginx/render', { tree }),
    test: () => post<{ ok: boolean; output: string }>('/api/nginx/test'),
    reload: () => post<{ ok: boolean; output: string }>('/api/nginx/reload'),
    status: () => get<NginxStatus>('/api/nginx/status'),
    logs: (kind: NginxLogs['kind'], lines = 200) =>
      get<NginxLogs>(`/api/nginx/logs?kind=${kind}&lines=${lines}`),
    backups: (path?: string) =>
      get<{ backups: NginxBackup[] }>(
        `/api/nginx/backups${path ? `?path=${encodeURIComponent(path)}` : ''}`,
      ),
    backup: (id: number) => get<NginxBackup>(`/api/nginx/backups/${id}`),
    restore: (id: number) => post<NginxWriteResult>(`/api/nginx/backups/${id}/restore`),
  },

  apps: {
    list: (withHealth = false) =>
      get<{ apps: AppView[] }>(`/api/apps${withHealth ? '?health=1' : ''}`),
    get: (name: string) =>
      get<{ app: AppView; deployments: Deployment[] }>(`/api/apps/${encodeURIComponent(name)}`),
    create: (payload: Record<string, unknown>) => post<App>('/api/apps', payload),
    update: (name: string, payload: Record<string, unknown>) =>
      patch<{ app: App; nginx_warning?: string }>(`/api/apps/${encodeURIComponent(name)}`, payload),
    remove: (name: string, purge: boolean) =>
      del<{ ok: boolean; warning?: string }>(
        `/api/apps/${encodeURIComponent(name)}${purge ? '?purge=1' : ''}`,
      ),

    upload: (
      name: string,
      file: File,
      version: string,
      notes: string,
      onProgress?: (pct: number) => void,
      entrypoint = '',
    ) => uploadRelease(name, file, version, notes, onProgress, entrypoint),

    deleteRelease: (name: string, id: number) =>
      del<{ ok: boolean }>(`/api/apps/${encodeURIComponent(name)}/releases/${id}`),

    deploy: (
      name: string,
      payload: { release_id: number; slot?: string; canary_weight?: number; skip_health_check?: boolean },
    ) =>
      post<DeployResult>(`/api/apps/${encodeURIComponent(name)}/deploy`, {
        release_id: payload.release_id,
        slot: payload.slot ?? '',
        canary_weight: payload.canary_weight ?? 0,
        skip_health_check: payload.skip_health_check ?? false,
      }),

    canary: (name: string, weight: number) =>
      post<{ ok: boolean; canary_weight: number }>(`/api/apps/${encodeURIComponent(name)}/canary`, {
        weight,
      }),
    promote: (name: string) =>
      post<{ ok: boolean; active_slot: string }>(`/api/apps/${encodeURIComponent(name)}/promote`),
    rollback: (name: string) =>
      post<{ ok: boolean }>(`/api/apps/${encodeURIComponent(name)}/rollback`),
    control: (name: string, slot: string, action: string) =>
      post<{ ok: boolean; output: string }>(
        `/api/apps/${encodeURIComponent(name)}/slots/${slot}/control`,
        { action },
      ),
    logs: (name: string, slot: string, lines = 300) =>
      get<{ logs: string; error?: string }>(
        `/api/apps/${encodeURIComponent(name)}/slots/${slot}/logs?lines=${lines}`,
      ),
    deployments: (name: string) =>
      get<{ deployments: Deployment[] }>(`/api/apps/${encodeURIComponent(name)}/deployments`),
    nginxPreview: (name: string, weight: number) =>
      get<{ path: string; content: string; weight: number }>(
        `/api/apps/${encodeURIComponent(name)}/nginx-preview?weight=${weight}`,
      ),
  },

  cron: {
    list: () => get<{ jobs: CronJob[] }>('/api/cron'),
    create: (payload: Record<string, unknown>) => post<CronJob>('/api/cron', payload),
    update: (id: number, payload: Record<string, unknown>) => patch<CronJob>(`/api/cron/${id}`, payload),
    remove: (id: number) => del<{ ok: boolean }>(`/api/cron/${id}`),
    run: (id: number) => post<CronRun>(`/api/cron/${id}/run`),
    runs: (id: number) => get<{ runs: CronRun[] }>(`/api/cron/${id}/runs`),
  },

  agent: {
    settings: () => get<AgentSettings>('/api/agent/settings'),
    saveSettings: (payload: Partial<AgentSettings>) =>
      put<AgentSettings>('/api/agent/settings', payload),
    conversation: (id: string) =>
      get<{ conversation: Conversation; messages: unknown[] }>(
        `/api/agent/conversations/${encodeURIComponent(id)}`,
      ),
    deleteConversation: (id: string) =>
      del<{ ok: boolean }>(`/api/agent/conversations/${encodeURIComponent(id)}`),
  },

  terminal: {
    sessions: () =>
      get<{ sessions: TerminalSession[]; enabled: boolean }>('/api/terminal/sessions'),
    create: (name: string) => post<TerminalSession>('/api/terminal/sessions', { name }),
    rename: (id: string, name: string) =>
      patch<{ ok: boolean }>(`/api/terminal/sessions/${encodeURIComponent(id)}`, { name }),
    kill: (id: string) => del<{ ok: boolean }>(`/api/terminal/sessions/${encodeURIComponent(id)}`),
  },
}

/**
 * Uploads use XMLHttpRequest rather than fetch purely for upload progress:
 * fetch has no equivalent, and a 200MB binary uploading with no feedback looks
 * like a hung page.
 */
function uploadRelease(
  name: string,
  file: File,
  version: string,
  notes: string,
  onProgress?: (pct: number) => void,
  entrypoint = '',
): Promise<Release> {
  return new Promise((resolve, reject) => {
    const form = new FormData()
    // Order matters: the server reads the parts as a stream and needs version
    // and ZIP entrypoint before it starts writing the file.
    form.append('version', version)
    form.append('notes', notes)
    form.append('entrypoint', entrypoint)
    form.append('file', file, file.name)

    const xhr = new XMLHttpRequest()
    xhr.open('POST', `/api/apps/${encodeURIComponent(name)}/releases`)
    xhr.setRequestHeader('X-CSRF-Token', csrfToken)
    xhr.withCredentials = true

    xhr.upload.onprogress = (event) => {
      if (event.lengthComputable && onProgress) {
        onProgress(Math.round((event.loaded / event.total) * 100))
      }
    }

    xhr.onload = () => {
      let parsed: unknown = null
      try {
        parsed = JSON.parse(xhr.responseText)
      } catch {
        parsed = xhr.responseText
      }
      if (xhr.status >= 200 && xhr.status < 300) {
        resolve(parsed as Release)
      } else {
        const message =
          parsed && typeof parsed === 'object' && 'error' in parsed
            ? String((parsed as { error: unknown }).error)
            : `上传失败 (HTTP ${xhr.status})`
        reject(new ApiError(message, xhr.status, parsed))
      }
    }
    xhr.onerror = () => reject(new ApiError('网络错误，上传中断', 0))
    xhr.onabort = () => reject(new ApiError('上传已取消', 0))

    xhr.send(form)
  })
}

function uploadPanelUpdate(
  file: File,
  onProgress?: (pct: number) => void,
): Promise<PanelUpdateResponse> {
  return new Promise((resolve, reject) => {
    const form = new FormData()
    form.append('file', file, file.name)

    const xhr = new XMLHttpRequest()
    xhr.open('POST', '/api/system/update')
    xhr.setRequestHeader('X-CSRF-Token', csrfToken)
    xhr.withCredentials = true
    xhr.upload.onprogress = (event) => {
      if (event.lengthComputable && onProgress) {
        onProgress(Math.round((event.loaded / event.total) * 100))
      }
    }
    xhr.onload = () => {
      let parsed: unknown = null
      try {
        parsed = JSON.parse(xhr.responseText)
      } catch {
        parsed = xhr.responseText
      }
      if (xhr.status >= 200 && xhr.status < 300) {
        resolve(parsed as PanelUpdateResponse)
      } else {
        const message =
          parsed && typeof parsed === 'object' && 'error' in parsed
            ? String((parsed as { error: unknown }).error)
            : `更新上传失败 (HTTP ${xhr.status})`
        reject(new ApiError(message, xhr.status, parsed))
      }
    }
    xhr.onerror = () => reject(new ApiError('网络错误，更新上传中断', 0))
    xhr.onabort = () => reject(new ApiError('更新上传已取消', 0))
    xhr.send(form)
  })
}
