import {
  AlertTriangle,
  CheckCircle2,
  FilePlus2,
  FileText,
  History,
  Lock,
  RefreshCw,
  RotateCcw,
  Save,
  Trash2,
} from 'lucide-react'
import { useCallback, useEffect, useState } from 'react'

import { CodeEditor } from '@/components/CodeEditor'
import { Page } from '@/components/Layout'
import { NginxTree } from '@/components/NginxTree'
import {
  Badge,
  Button,
  Card,
  ErrorNote,
  Field,
  Input,
  Loading,
  Modal,
  Output,
  Toggle,
  cn,
} from '@/components/ui'
import { ApiError, api, type NginxBackup, type NginxFile, type NginxNode } from '@/lib/api'
import { formatBytes, formatRelative } from '@/lib/format'
import { useToast } from '@/lib/toast'
import { useResource } from '@/lib/useResource'

type Mode = 'form' | 'text'

export default function NginxPage() {
  const toast = useToast()
  const files = useResource(() => api.nginx.files(), [])

  const [selected, setSelected] = useState<string | null>(null)
  const [mode, setMode] = useState<Mode>('form')
  const [content, setContent] = useState('')
  const [tree, setTree] = useState<NginxNode[]>([])
  const [parseError, setParseError] = useState('')
  const [dirty, setDirty] = useState(false)
  const [saving, setSaving] = useState(false)
  const [testOutput, setTestOutput] = useState('')
  const [panelOwned, setPanelOwned] = useState(false)
  const [reloadAfterSave, setReloadAfterSave] = useState(true)
  const [loadingFile, setLoadingFile] = useState(false)

  const [showBackups, setShowBackups] = useState(false)
  const [backups, setBackups] = useState<NginxBackup[]>([])
  const [showCreate, setShowCreate] = useState(false)
  const [newName, setNewName] = useState('')
  const [newDir, setNewDir] = useState('')

  const list = files.data?.files ?? []
  const managedDirs = files.data?.managed_dirs ?? []

  // Pick the first editable file once the list arrives, so the page is never an
  // empty right-hand pane.
  useEffect(() => {
    if (selected || list.length === 0) return
    const first = list.find((f) => f.managed) ?? list[0]
    setSelected(first.path)
  }, [list, selected])

  const openFile = useCallback(
    async (path: string) => {
      setLoadingFile(true)
      try {
        const detail = await api.nginx.read(path)
        setContent(detail.content)
        setTree(detail.tree ?? [])
        setParseError(detail.parse_error ?? '')
        setPanelOwned(detail.panel_owned)
        setDirty(false)
        setTestOutput('')
        // A file the parser choked on has no usable tree; dropping the operator
        // into an empty form editor would look like the file was wiped.
        setMode(detail.parse_error ? 'text' : 'form')
      } catch (err) {
        toast.error(err instanceof Error ? err.message : '读取失败')
      } finally {
        setLoadingFile(false)
      }
    },
    [toast],
  )

  useEffect(() => {
    if (selected) void openFile(selected)
  }, [selected, openFile])

  // Switching form → text renders the tree server-side, so what the operator
  // sees in the text tab is exactly what saving the form would write.
  async function switchMode(next: Mode) {
    if (next === mode) return
    if (next === 'text' && dirty) {
      try {
        const rendered = await api.nginx.render(tree)
        setContent(rendered.content)
      } catch (err) {
        toast.error(err instanceof Error ? err.message : '渲染失败')
        return
      }
    }
    if (next === 'form') {
      try {
        const parsed = await api.nginx.parse(content)
        if (parsed.parse_error) {
          toast.error('当前内容无法解析为表单', parsed.parse_error)
          return
        }
        setTree(parsed.tree ?? [])
        setParseError('')
      } catch (err) {
        toast.error(err instanceof Error ? err.message : '解析失败')
        return
      }
    }
    setMode(next)
  }

  async function save() {
    if (!selected) return
    setSaving(true)
    setTestOutput('')
    try {
      const result = await api.nginx.write({
        path: selected,
        content: mode === 'text' ? content : undefined,
        tree: mode === 'form' ? tree : undefined,
        use_tree: mode === 'form',
        reload: reloadAfterSave,
      })
      setTestOutput(result.test_output)
      setDirty(false)
      toast.success(
        result.reloaded ? '已保存并重新加载 nginx' : '已保存并通过校验（未 reload）',
      )
      await openFile(selected)
      await files.reload()
    } catch (err) {
      if (err instanceof ApiError) {
        const body = err.body as { result?: { test_output?: string; rolled_back?: boolean } } | null
        setTestOutput(body?.result?.test_output ?? '')
        toast.error(
          body?.result?.rolled_back ? '校验未通过，已自动回滚' : err.message,
          body?.result?.test_output,
        )
      } else {
        toast.error(err instanceof Error ? err.message : '保存失败')
      }
    } finally {
      setSaving(false)
    }
  }

  async function runTest() {
    const result = await toast.run(() => api.nginx.test())
    if (result) {
      setTestOutput(result.output)
      if (result.ok) toast.success('nginx -t 校验通过')
      else toast.error('nginx -t 校验未通过', result.output)
    }
  }

  async function reload() {
    const result = await toast.run(() => api.nginx.reload())
    if (result) {
      setTestOutput(result.output)
      if (result.ok) toast.success('nginx 已重新加载')
      else toast.error('reload 失败', result.output)
    }
  }

  async function openBackups() {
    if (!selected) return
    const result = await toast.run(() => api.nginx.backups(selected))
    if (result) {
      setBackups(result.backups)
      setShowBackups(true)
    }
  }

  async function restore(id: number) {
    const result = await toast.run(() => api.nginx.restore(id), '已回滚到该备份')
    if (result) {
      setShowBackups(false)
      if (selected) await openFile(selected)
    }
  }

  async function createFile() {
    const dir = newDir || managedDirs[0]
    if (!dir || !newName.trim()) return
    const path = `${dir.replace(/\/$/, '')}/${newName.trim()}`
    const result = await toast.run(
      () =>
        api.nginx.write({
          path,
          content: '# 新建配置文件\n',
          reload: false,
          note: '新建文件',
        }),
      '已创建',
    )
    if (result) {
      setShowCreate(false)
      setNewName('')
      await files.reload()
      setSelected(path)
    }
  }

  async function removeFile() {
    if (!selected) return
    if (!window.confirm(`确认删除 ${selected}？删除前会自动备份，可以从历史版本恢复。`)) return
    const ok = await toast.run(() => api.nginx.remove(selected), '已删除')
    if (ok) {
      setSelected(null)
      await files.reload()
    }
  }

  if (files.initial) return <Loading />

  const currentFile = list.find((f) => f.path === selected)
  const readOnly = currentFile ? !currentFile.managed : false

  return (
    <Page
      title="Nginx 配置"
      wide
      description="表单编辑常用指令，复杂片段可切到原文。每次保存都会先备份、再 nginx -t 校验，不通过自动回滚。"
      actions={
        <>
          <Button size="sm" icon={<CheckCircle2 size={14} />} onClick={runTest}>
            校验配置
          </Button>
          <Button size="sm" icon={<RefreshCw size={14} />} onClick={reload}>
            重新加载
          </Button>
          <Button
            size="sm"
            variant="outline"
            icon={<FilePlus2 size={14} />}
            onClick={() => {
              setNewDir(managedDirs[0] ?? '')
              setShowCreate(true)
            }}
          >
            新建文件
          </Button>
        </>
      }
    >
      {files.error && <ErrorNote>{files.error}</ErrorNote>}

      <div className="grid gap-4 lg:grid-cols-[19rem_1fr]">
        <Card title="配置文件" bodyClassName="p-0" className="h-fit">
          <ul className="max-h-[70vh] overflow-y-auto">
            {list.map((file) => (
              <li key={file.path}>
                <button
                  type="button"
                  onClick={() => setSelected(file.path)}
                  className={cn(
                    'w-full border-b border-cc-border px-3 py-2.5 text-left transition-colors last:border-b-0',
                    selected === file.path ? 'bg-cc-accent-subtle' : 'hover:bg-cc-subtle',
                  )}
                >
                  <div className="flex items-center gap-1.5">
                    <FileText size={13} className="shrink-0 text-cc-faint" />
                    <span
                      className={cn(
                        'truncate font-mono text-xs',
                        selected === file.path ? 'text-cc-accent' : 'text-cc-fg',
                      )}
                    >
                      {file.name}
                    </span>
                    {!file.managed && <Lock size={11} className="shrink-0 text-cc-faint" />}
                    {file.panel_owned && (
                      <Badge tone="accent" className="shrink-0">
                        面板托管
                      </Badge>
                    )}
                  </div>
                  <FileSummaryLine file={file} />
                </button>
              </li>
            ))}
          </ul>
        </Card>

        <div className="min-w-0 space-y-3">
          {!selected ? (
            <Card>
              <p className="py-8 text-center text-xs text-cc-muted">从左侧选择一个配置文件</p>
            </Card>
          ) : (
            <>
              {panelOwned && (
                <div className="flex items-start gap-2 rounded-cc-sm border border-cc-warning/30 bg-cc-warning-subtle px-3 py-2 text-xs leading-relaxed text-cc-warning">
                  <AlertTriangle size={14} className="mt-px shrink-0" />
                  <span>
                    这个文件由面板自动生成。下一次部署或调整灰度权重时会被整体覆盖，
                    手动修改不会保留 —— 请到「服务部署」页面调整对应应用的设置。
                  </span>
                </div>
              )}

              {readOnly && (
                <div className="rounded-cc-sm border border-cc-border bg-cc-subtle px-3 py-2 text-xs text-cc-muted">
                  主配置文件 nginx.conf 仅供查看，面板不会修改它。
                </div>
              )}

              <Card
                title={<span className="font-mono text-xs">{selected}</span>}
                actions={
                  <>
                    <div className="flex rounded-cc-sm border border-cc-border p-0.5">
                      {(['form', 'text'] as const).map((value) => (
                        <button
                          key={value}
                          type="button"
                          onClick={() => void switchMode(value)}
                          className={cn(
                            'rounded-[5px] px-2.5 py-1 text-xs transition-colors',
                            mode === value
                              ? 'bg-cc-accent text-cc-accent-fg'
                              : 'text-cc-muted hover:text-cc-fg',
                          )}
                        >
                          {value === 'form' ? '表单' : '原文'}
                        </button>
                      ))}
                    </div>
                    <Button size="sm" icon={<History size={14} />} onClick={openBackups}>
                      历史版本
                    </Button>
                    {!readOnly && (
                      <Button
                        size="sm"
                        variant="ghost"
                        icon={<Trash2 size={14} />}
                        onClick={removeFile}
                        aria-label="删除文件"
                      />
                    )}
                  </>
                }
              >
                {loadingFile ? (
                  <Loading />
                ) : mode === 'form' ? (
                  <div className="max-h-[60vh] overflow-y-auto pr-1">
                    {parseError ? (
                      <ErrorNote>解析失败：{parseError}。请切到原文模式编辑。</ErrorNote>
                    ) : (
                      <NginxTree
                        nodes={tree}
                        onChange={(next) => {
                          setTree(next)
                          setDirty(true)
                        }}
                      />
                    )}
                  </div>
                ) : (
                  <CodeEditor
                    value={content}
                    readOnly={readOnly}
                    onChange={(value) => {
                      setContent(value)
                      setDirty(true)
                    }}
                    height="60vh"
                  />
                )}

                {!readOnly && (
                  <div className="mt-3 flex flex-wrap items-center justify-between gap-3 border-t border-cc-border pt-3">
                    <Toggle
                      checked={reloadAfterSave}
                      onChange={setReloadAfterSave}
                      label="保存后自动 reload"
                      hint="关闭则只写入并校验，适合连续改多个文件后统一生效"
                    />
                    <div className="flex items-center gap-2">
                      {dirty && <span className="text-xs text-cc-warning">有未保存的修改</span>}
                      <Button
                        variant="primary"
                        icon={<Save size={14} />}
                        loading={saving}
                        onClick={save}
                        disabled={!dirty}
                      >
                        保存
                      </Button>
                    </div>
                  </div>
                )}
              </Card>

              {testOutput && (
                <Card title="nginx 输出">
                  <Output text={testOutput} />
                </Card>
              )}
            </>
          )}
        </div>
      </div>

      <Modal
        open={showBackups}
        onClose={() => setShowBackups(false)}
        title="历史版本"
        description="每次保存和删除之前的内容都会存一份，最多保留 50 个版本"
        width="max-w-2xl"
      >
        {backups.length === 0 ? (
          <p className="py-6 text-center text-xs text-cc-muted">这个文件还没有历史版本</p>
        ) : (
          <ul className="space-y-2">
            {backups.map((backup) => (
              <li
                key={backup.id}
                className="flex items-center justify-between gap-3 rounded-cc-sm border border-cc-border px-3 py-2"
              >
                <div className="min-w-0">
                  <div className="text-xs text-cc-fg">
                    {formatRelative(backup.created_at)}
                    <span className="ml-2 text-cc-faint">
                      {backup.actor} · {formatBytes(backup.size)}
                    </span>
                  </div>
                  {backup.note && (
                    <div className="mt-0.5 truncate text-[11px] text-cc-muted">{backup.note}</div>
                  )}
                </div>
                <Button
                  size="sm"
                  icon={<RotateCcw size={13} />}
                  onClick={() => void restore(backup.id)}
                >
                  回滚到此版本
                </Button>
              </li>
            ))}
          </ul>
        )}
      </Modal>

      <Modal
        open={showCreate}
        onClose={() => setShowCreate(false)}
        title="新建配置文件"
        footer={
          <>
            <Button onClick={() => setShowCreate(false)}>取消</Button>
            <Button variant="primary" onClick={createFile} disabled={!newName.trim()}>
              创建
            </Button>
          </>
        }
      >
        <div className="space-y-4">
          <Field label="目录">
            <select
              className="panel-input cursor-pointer"
              value={newDir}
              onChange={(e) => setNewDir(e.target.value)}
            >
              {managedDirs.map((dir) => (
                <option key={dir} value={dir}>
                  {dir}
                </option>
              ))}
            </select>
          </Field>
          <Field label="文件名" hint="通常以 .conf 结尾，才会被 nginx.conf 里的 include 匹配到">
            <Input
              value={newName}
              onChange={(e) => setNewName(e.target.value)}
              placeholder="example.com.conf"
              className="font-mono"
            />
          </Field>
        </div>
      </Modal>
    </Page>
  )
}

function FileSummaryLine({ file }: { file: NginxFile }) {
  const servers = file.summary?.servers ?? []
  const upstreams = file.summary?.upstreams ?? []

  const names = servers.flatMap((s) => s.server_name).filter(Boolean)
  const parts: string[] = []
  if (names.length > 0) parts.push(names.slice(0, 2).join(', ') + (names.length > 2 ? ' …' : ''))
  else if (servers.length > 0) parts.push(`${servers.length} 个 server 块`)
  if (upstreams.length > 0) parts.push(`upstream: ${upstreams.join(', ')}`)

  if (parts.length === 0) {
    return <div className="mt-0.5 text-[10px] text-cc-faint">{formatBytes(file.size)}</div>
  }

  return (
    <div className="mt-0.5 truncate text-[10px] text-cc-faint" title={parts.join(' · ')}>
      {parts.join(' · ')}
    </div>
  )
}
