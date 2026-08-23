import { ChevronDown, ChevronRight, Copy, Plus, Trash2 } from 'lucide-react'
import { useMemo, useState } from 'react'

import type { NginxNode } from '@/lib/api'

import { Badge, Button, Input, Select } from './ui'

/**
 * Structured editor for an nginx config tree.
 *
 * The model is generic — name, params, optional child block — rather than a
 * form per directive. nginx has hundreds of directives across dozens of
 * modules; a hand-modelled form would silently drop anything it did not know,
 * which is exactly the config a third-party module put there on purpose. So the
 * editor is generic and the *help* is specific: known directives get a
 * description and a placeholder, unknown ones still round-trip byte for byte.
 */

type Hint = { label: string; placeholder: string; help?: string }

const HINTS: Record<string, Hint> = {
  listen: { label: '监听', placeholder: '80  或  443 ssl http2', help: '端口，可加 ssl / http2 / default_server' },
  server_name: { label: '域名', placeholder: 'example.com www.example.com', help: '空格分隔多个域名，支持 *.example.com' },
  root: { label: '站点根目录', placeholder: '/var/www/html' },
  index: { label: '默认首页', placeholder: 'index.html index.htm' },
  proxy_pass: { label: '反向代理到', placeholder: 'http://backend_upstream' },
  proxy_set_header: { label: '设置转发头', placeholder: 'Host $host' },
  return: { label: '直接返回', placeholder: '301 https://$host$request_uri' },
  rewrite: { label: '重写', placeholder: '^/old/(.*)$ /new/$1 permanent' },
  ssl_certificate: { label: '证书', placeholder: '/etc/letsencrypt/live/example.com/fullchain.pem' },
  ssl_certificate_key: { label: '证书私钥', placeholder: '/etc/letsencrypt/live/example.com/privkey.pem' },
  access_log: { label: '访问日志', placeholder: '/var/log/nginx/access.log' },
  error_log: { label: '错误日志', placeholder: '/var/log/nginx/error.log warn' },
  client_max_body_size: { label: '请求体上限', placeholder: '64m' },
  server: { label: '后端节点', placeholder: '127.0.0.1:8080 weight=5', help: 'upstream 内部：目标地址与权重' },
  include: { label: '引入文件', placeholder: '/etc/nginx/conf.d/*.conf' },
  gzip: { label: 'gzip 压缩', placeholder: 'on' },
  add_header: { label: '响应头', placeholder: 'X-Frame-Options DENY' },
}

/**
 * Hints for the block form of a directive.
 *
 * `server` means two completely different things depending on whether it has a
 * block: a virtual host, or one backend of an upstream. Showing "127.0.0.1:8080
 * weight=5" as the placeholder of a `server { }` block tells the operator to
 * type something that would break the file.
 */
const BLOCK_HINTS: Record<string, Hint> = {
  server: { label: '虚拟主机', placeholder: '（无参数）', help: '监听与域名写在块内的 listen / server_name' },
  location: { label: '路径匹配', placeholder: '/api/', help: '可用 = 精确、~ 正则、^~ 前缀优先' },
  upstream: { label: '后端组名', placeholder: 'backend_upstream' },
  map: { label: '映射', placeholder: '$http_x_canary $target', help: '源变量 目标变量' },
  if: { label: '条件', placeholder: '($request_method = POST)' },
  limit_except: { label: '仅允许方法', placeholder: 'GET HEAD' },
}

function hintFor(node: NginxNode): Hint | undefined {
  return node.has_block ? BLOCK_HINTS[node.name] : HINTS[node.name]
}

const BLOCK_DIRECTIVES = new Set([
  'server',
  'location',
  'upstream',
  'http',
  'events',
  'stream',
  'if',
  'map',
  'geo',
  'split_clients',
  'types',
  'limit_except',
])

const COMMON_DIRECTIVES = Object.keys(HINTS).sort()

export function NginxTree({
  nodes,
  onChange,
}: {
  nodes: NginxNode[]
  onChange: (nodes: NginxNode[]) => void
}) {
  return (
    <div className="space-y-2">
      <NodeList nodes={nodes} onChange={onChange} depth={0} />
      <AddDirective
        onAdd={(node) => onChange([...nodes, node])}
        label="添加顶层指令"
      />
    </div>
  )
}

function NodeList({
  nodes,
  onChange,
  depth,
}: {
  nodes: NginxNode[]
  onChange: (nodes: NginxNode[]) => void
  depth: number
}) {
  const update = (index: number, next: NginxNode) => {
    const copy = [...nodes]
    copy[index] = next
    onChange(copy)
  }
  const remove = (index: number) => onChange(nodes.filter((_, i) => i !== index))
  const duplicate = (index: number) => {
    const copy = [...nodes]
    copy.splice(index + 1, 0, structuredClone(nodes[index]))
    onChange(copy)
  }

  return (
    <div className="space-y-1.5">
      {nodes.map((node, index) => (
        <NodeRow
          key={index}
          node={node}
          depth={depth}
          onChange={(next) => update(index, next)}
          onRemove={() => remove(index)}
          onDuplicate={() => duplicate(index)}
        />
      ))}
    </div>
  )
}

function NodeRow({
  node,
  depth,
  onChange,
  onRemove,
  onDuplicate,
}: {
  node: NginxNode
  depth: number
  onChange: (node: NginxNode) => void
  onRemove: () => void
  onDuplicate: () => void
}) {
  // Deep blocks start collapsed: a file with a dozen locations is unreadable
  // fully expanded, and the top level is what someone is usually looking for.
  const [open, setOpen] = useState(depth < 1)
  const hint = hintFor(node)

  if (node.name === '__raw__') {
    return (
      <div className="rounded-cc-sm border border-dashed border-cc-border bg-cc-sunken px-3 py-2">
        <div className="mb-1 text-[11px] text-cc-faint">原始内容（解析器未拆解，保持原样保存）</div>
        <pre className="whitespace-pre-wrap break-all font-mono text-[11px] text-cc-fg">
          {node.params[0]}
        </pre>
      </div>
    )
  }

  if (!node.has_block) {
    return (
      <div className="group flex items-start gap-2 rounded-cc-sm border border-cc-border bg-cc-surface px-2.5 py-2">
        <div className="grid min-w-0 flex-1 gap-1.5 sm:grid-cols-[minmax(9rem,14rem)_1fr]">
          <div>
            <Input
              value={node.name}
              onChange={(e) => onChange({ ...node, name: e.target.value })}
              className="h-8 font-mono text-xs"
              list="nginx-directives"
              aria-label="指令名"
            />
            {hint && <div className="mt-1 px-0.5 text-[10px] text-cc-faint">{hint.label}</div>}
          </div>
          <div>
            <Input
              value={node.params.join(' ')}
              onChange={(e) => onChange({ ...node, params: splitParams(e.target.value) })}
              placeholder={hint?.placeholder ?? '参数'}
              className="h-8 font-mono text-xs"
              aria-label="参数"
            />
            {hint?.help && <div className="mt-1 px-0.5 text-[10px] text-cc-faint">{hint.help}</div>}
          </div>
        </div>
        <RowActions onRemove={onRemove} onDuplicate={onDuplicate} />
      </div>
    )
  }

  return (
    <div className="rounded-cc-sm border border-cc-border bg-cc-surface">
      <div className="flex items-center gap-2 px-2.5 py-2">
        <button
          type="button"
          onClick={() => setOpen((v) => !v)}
          className="shrink-0 text-cc-muted hover:text-cc-fg"
          aria-label={open ? '折叠' : '展开'}
        >
          {open ? <ChevronDown size={15} /> : <ChevronRight size={15} />}
        </button>

        <Badge tone="accent" className="shrink-0 font-mono">
          {node.name}
        </Badge>

        <Input
          value={node.params.join(' ')}
          onChange={(e) => onChange({ ...node, params: splitParams(e.target.value) })}
          placeholder={hint?.placeholder ?? ''}
          title={hint?.help}
          className="h-8 min-w-0 flex-1 font-mono text-xs"
          aria-label={`${node.name} 参数`}
        />

        {!open && (
          <span className="hidden shrink-0 text-[11px] text-cc-faint sm:inline">
            {node.block?.length ?? 0} 条
          </span>
        )}

        <RowActions onRemove={onRemove} onDuplicate={onDuplicate} />
      </div>

      {open && (
        <div className="space-y-2 border-t border-cc-border bg-cc-canvas/40 px-3 py-2.5">
          <NodeList
            nodes={node.block ?? []}
            onChange={(block) => onChange({ ...node, block })}
            depth={depth + 1}
          />
          <AddDirective
            onAdd={(child) => onChange({ ...node, block: [...(node.block ?? []), child] })}
            label="在此块内添加"
            context={node.name}
          />
        </div>
      )}
    </div>
  )
}

function RowActions({ onRemove, onDuplicate }: { onRemove: () => void; onDuplicate: () => void }) {
  return (
    <div className="flex shrink-0 items-center gap-0.5">
      <Button variant="ghost" size="sm" onClick={onDuplicate} aria-label="复制" title="复制这一条">
        <Copy size={13} />
      </Button>
      <Button variant="ghost" size="sm" onClick={onRemove} aria-label="删除" title="删除这一条">
        <Trash2 size={13} className="text-cc-danger" />
      </Button>
    </div>
  )
}

/**
 * Adds either a plain directive or a block. Templates cover the handful of
 * shapes that are genuinely tedious to type — a proxy location is eight
 * directives that always appear together.
 */
function AddDirective({
  onAdd,
  label,
  context,
}: {
  onAdd: (node: NginxNode) => void
  label: string
  context?: string
}) {
  const [name, setName] = useState('')

  const templates = useMemo(() => buildTemplates(context), [context])

  const add = () => {
    const trimmed = name.trim()
    if (!trimmed) return
    onAdd({
      name: trimmed,
      params: [],
      has_block: BLOCK_DIRECTIVES.has(trimmed),
      block: BLOCK_DIRECTIVES.has(trimmed) ? [] : undefined,
    })
    setName('')
  }

  return (
    <div className="flex flex-wrap items-center gap-2 pt-0.5">
      <Input
        value={name}
        onChange={(e) => setName(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === 'Enter') {
            e.preventDefault()
            add()
          }
        }}
        placeholder={label}
        list="nginx-directives"
        className="h-8 max-w-[16rem] font-mono text-xs"
      />
      <Button size="sm" icon={<Plus size={13} />} onClick={add} disabled={!name.trim()}>
        添加
      </Button>

      {templates.length > 0 && (
        <Select
          value=""
          className="h-8 max-w-[13rem] text-xs"
          onChange={(e) => {
            const template = templates.find((t) => t.id === e.target.value)
            if (template) onAdd(structuredClone(template.node))
            e.currentTarget.value = ''
          }}
        >
          <option value="">插入常用片段…</option>
          {templates.map((t) => (
            <option key={t.id} value={t.id}>
              {t.label}
            </option>
          ))}
        </Select>
      )}

      <datalist id="nginx-directives">
        {COMMON_DIRECTIVES.map((d) => (
          <option key={d} value={d} />
        ))}
      </datalist>
    </div>
  )
}

type Template = { id: string; label: string; node: NginxNode }

function directive(name: string, ...params: string[]): NginxNode {
  return { name, params, has_block: false }
}

function block(name: string, params: string[], children: NginxNode[]): NginxNode {
  return { name, params, has_block: true, block: children }
}

function buildTemplates(context?: string): Template[] {
  const proxyLocation = block('location', ['/'], [
    directive('proxy_pass', 'http://backend_upstream'),
    directive('proxy_http_version', '1.1'),
    directive('proxy_set_header', 'Host', '$host'),
    directive('proxy_set_header', 'X-Real-IP', '$remote_addr'),
    directive('proxy_set_header', 'X-Forwarded-For', '$proxy_add_x_forwarded_for'),
    directive('proxy_set_header', 'X-Forwarded-Proto', '$scheme'),
    directive('proxy_read_timeout', '60s'),
  ])

  const staticLocation = block('location', ['/'], [
    directive('root', '/var/www/html'),
    directive('index', 'index.html'),
    directive('try_files', '$uri', '$uri/', '/index.html'),
  ])

  const websocketLocation = block('location', ['/ws'], [
    directive('proxy_pass', 'http://backend_upstream'),
    directive('proxy_http_version', '1.1'),
    directive('proxy_set_header', 'Upgrade', '$http_upgrade'),
    directive('proxy_set_header', 'Connection', '"upgrade"'),
    directive('proxy_read_timeout', '3600s'),
  ])

  // Inside a server block only locations make sense; at the top level the
  // useful templates are whole server / upstream blocks.
  if (context === 'server') {
    return [
      { id: 'proxy', label: '反向代理 location', node: proxyLocation },
      { id: 'static', label: '静态站点 location', node: staticLocation },
      { id: 'ws', label: 'WebSocket location', node: websocketLocation },
    ]
  }
  if (context === 'upstream') {
    return [
      { id: 'node', label: '后端节点', node: directive('server', '127.0.0.1:8080', 'weight=1') },
      { id: 'keepalive', label: '连接复用', node: directive('keepalive', '32') },
    ]
  }
  if (context) return []

  return [
    {
      id: 'http-server',
      label: 'HTTP 站点（含反向代理）',
      node: block('server', [], [
        directive('listen', '80'),
        directive('server_name', 'example.com'),
        directive('access_log', '/var/log/nginx/example.access.log'),
        proxyLocation,
      ]),
    },
    {
      id: 'https-server',
      label: 'HTTPS 站点',
      node: block('server', [], [
        directive('listen', '443', 'ssl'),
        directive('http2', 'on'),
        directive('server_name', 'example.com'),
        directive('ssl_certificate', '/etc/letsencrypt/live/example.com/fullchain.pem'),
        directive('ssl_certificate_key', '/etc/letsencrypt/live/example.com/privkey.pem'),
        directive('ssl_protocols', 'TLSv1.2', 'TLSv1.3'),
        proxyLocation,
      ]),
    },
    {
      id: 'redirect',
      label: 'HTTP 跳转到 HTTPS',
      node: block('server', [], [
        directive('listen', '80'),
        directive('server_name', 'example.com'),
        directive('return', '301', 'https://$host$request_uri'),
      ]),
    },
    {
      id: 'upstream',
      label: 'upstream 后端组',
      node: block('upstream', ['backend_upstream'], [
        directive('server', '127.0.0.1:8080', 'weight=1'),
        directive('keepalive', '32'),
      ]),
    },
  ]
}

/**
 * Splits a parameter string on whitespace while keeping quoted runs together —
 * `add_header Content-Security-Policy "default-src 'self'"` is three tokens,
 * not six.
 */
function splitParams(input: string): string[] {
  const out: string[] = []
  let current = ''
  let quote: '"' | "'" | null = null

  for (const char of input) {
    if (quote) {
      current += char
      if (char === quote) quote = null
      continue
    }
    if (char === '"' || char === "'") {
      quote = char
      current += char
      continue
    }
    if (/\s/.test(char)) {
      if (current) {
        out.push(current)
        current = ''
      }
      continue
    }
    current += char
  }
  if (current) out.push(current)
  return out
}

export { splitParams }
