import { createSSETransport, useAttachments, useChat, type ChatMessage } from '@agent-chat/core'
import {
  ChatContainer,
  ChatMessageList,
  ChatThemeProvider,
  ChatViewport,
  Message,
  PromptInput,
} from '@agent-chat/ui'
import { defaultA2UIRegistry } from '@agent-chat/ui/a2ui-registry'
import { AlertTriangle, Bot, Eraser, ShieldCheck } from 'lucide-react'
import { useEffect, useMemo, useRef, useState } from 'react'
import { Link } from 'react-router-dom'

import { Badge, Button } from '@/components/ui'
import { api, getCsrfToken, type AgentSettings } from '@/lib/api'
import { useToast } from '@/lib/toast'
import { useIsDark } from '@/lib/useIsDark'

// One conversation, remembered across reloads.
//
// There is no history list on purpose: this is an ops console, not a chat
// product — you ask about the machine in front of you and act on the answer.
// Keeping the id in localStorage still means a refresh mid-deploy does not
// throw away what the agent just told you.
const CONVERSATION_KEY = 'panel-agent-conversation'

function loadConversationId(): string {
  try {
    const saved = localStorage.getItem(CONVERSATION_KEY)
    if (saved) return saved
  } catch {
    // private browsing: fall through to a fresh id
  }
  const id = newConversationId()
  try {
    localStorage.setItem(CONVERSATION_KEY, id)
  } catch {
    // ignore
  }
  return id
}

/** Time-prefixed id, matching the format the backend generates. */
function newConversationId(): string {
  return `${Date.now().toString(16)}-${Math.random().toString(16).slice(2, 10)}`
}

export default function AgentPage() {
  const toast = useToast()
  useIsDark() // re-render on theme change so the chat picks up the dark class

  const [conversationId, setConversationId] = useState(loadConversationId)
  const [settings, setSettings] = useState<AgentSettings | null>(null)
  const [restoring, setRestoring] = useState(true)

  // The transport reads the id through a ref so clearing the conversation does
  // not recreate it — a new transport mid-stream would drop the response.
  const conversationRef = useRef(conversationId)
  conversationRef.current = conversationId

  const transport = useMemo(
    () =>
      createSSETransport({
        url: '/api/agent/chat',
        credentials: 'same-origin',
        headers: () => ({ 'X-CSRF-Token': getCsrfToken() }),
        // The server rebuilds trusted history from SQLite, so sending every
        // previous data-URL attachment again only makes the request grow by
        // several megabytes per turn. Keep the newest user turn, which is the
        // only client-owned message the endpoint consumes.
        prepareBody: (request) => {
          let latestUser: ChatMessage | undefined
          for (let i = request.messages.length - 1; i >= 0; i -= 1) {
            if (request.messages[i]?.role === 'user') {
              latestUser = request.messages[i]
              break
            }
          }
          return {
            messages: latestUser ? [latestUser] : [],
            conversation_id: conversationRef.current,
            ...request.body,
          }
        },
      }),
    [],
  )

  const chat = useChat({
    transport,
    onError: (error) => toast.error('对话出错', error.message),
  })

  // Files are inlined as data URLs rather than uploaded to a panel endpoint:
  // both provider APIs want the bytes inline anyway, and a panel-hosted URL
  // would have to be fetched by the provider from an address that is usually
  // behind a firewall.
  //
  // The limits here mirror the server's (internal/agent/attachments.go). They
  // are duplicated on purpose: the client catches an oversized file before a
  // 6MB request body goes over the wire, and the server enforces it regardless.
  const attachments = useAttachments({
    accept: ATTACHMENT_ACCEPT,
    maxSize: 4 * 1024 * 1024,
    maxFiles: 4,
    onError: (code, file) => {
      const reason = {
        'too-large': '超过 4MB',
        'wrong-type': '不支持这种文件类型',
        'too-many': '一次最多 4 个文件',
      }[code] ?? `读取失败：${code}`
      toast.error(`${file.name}：${reason}`)
    },
  })

  // Restore whatever was in this conversation. A 404 just means it is new.
  useEffect(() => {
    let cancelled = false
    api.agent
      .conversation(conversationId)
      .then((result) => {
        if (!cancelled) chat.setMessages(result.messages as ChatMessage[])
      })
      .catch(() => {
        /* new conversation, nothing to restore */
      })
      .finally(() => {
        if (!cancelled) setRestoring(false)
      })
    return () => {
      cancelled = true
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [conversationId])

  useEffect(() => {
    void api.agent.settings().then(setSettings).catch(() => setSettings(null))
  }, [])

  async function clearConversation() {
    if (chat.messages.length > 0 && !window.confirm('清空当前对话？记录会从服务端一并删除。')) return

    chat.stop()
    const previous = conversationId
    const next = newConversationId()
    try {
      localStorage.setItem(CONVERSATION_KEY, next)
    } catch {
      // ignore
    }
    chat.clear()
    setConversationId(next)
    // Fire and forget: the UI has already moved on, and a failed delete only
    // leaves an orphaned row nobody can navigate to.
    void api.agent.deleteConversation(previous).catch(() => {})
  }

  const readOnly = settings ? !settings.allow_write : true
  const usingMock =
    settings?.provider === 'mock' ||
    (settings ? !settings.has_api_key && settings.provider !== 'openai' : false)

  return (
    <ChatThemeProvider
      locale="zh-CN"
      // The provider renders a wrapper div of its own. Without a height here the
      // chat's h-full chain resolves against an auto-height parent and the whole
      // page collapses to its content, leaving dead space below the composer.
      className="h-full"
      // mermaid is not bundled (see vite.config.ts); saying so explicitly stops
      // the renderer from being reached at all instead of failing per diagram.
      mermaid={false}
      a2uiRegistry={defaultA2UIRegistry}
      onA2UIAction={(action, message) => {
        // The confirmation card's two buttons are the only actions the agent can
        // emit. Anything else is a spec the model invented; ignoring it is safer
        // than guessing what it meant.
        if (action.action !== 'approve' && action.action !== 'reject') return

        const payload = action.payload as { call_id?: string } | undefined
        const callId = payload?.call_id
        if (!callId) return

        chat.resolveA2UISurface(message.id, action.surfaceId)
        // submit() rather than send(): the approval is not a user message, it is
        // the continuation of the assistant's paused turn.
        void chat.submit({
          body: { tool_approval: { call_id: callId, approved: action.action === 'approve' } },
        })
      }}
    >
      <div className="flex h-full min-h-0 flex-col">
        <header className="flex shrink-0 flex-wrap items-center gap-2 border-b border-cc-border bg-cc-surface px-3 py-2">
          <Bot size={15} className="text-cc-accent" />
          <span className="text-sm font-medium text-cc-fg">运维助手</span>

          {settings && (
            <>
              <Badge tone={usingMock ? 'warning' : 'neutral'}>
                {usingMock ? '未接入模型' : `${settings.provider} · ${settings.model}`}
              </Badge>
              <Badge tone={readOnly ? 'neutral' : 'warning'}>
                <ShieldCheck size={11} />
                {readOnly ? '只读' : settings.allow_shell ? '可执行变更 + 命令' : '可执行变更'}
              </Badge>
            </>
          )}

          <div className="ml-auto flex items-center gap-2">
            <Link to="/settings/agent" className="text-xs text-cc-accent hover:underline">
              Agent 设置
            </Link>
            <Button
              size="sm"
              icon={<Eraser size={14} />}
              onClick={clearConversation}
              disabled={chat.messages.length === 0}
            >
              清空对话
            </Button>
          </div>
        </header>

        {usingMock && (
          <div className="flex shrink-0 items-start gap-2 border-b border-cc-warning/30 bg-cc-warning-subtle px-4 py-2 text-xs leading-relaxed text-cc-warning">
            <AlertTriangle size={14} className="mt-px shrink-0" />
            <span>
              还没有接入真实模型，当前回复来自内置的 mock provider。到{' '}
              <Link to="/settings/agent" className="underline">
                设置 → Agent
              </Link>{' '}
              里选择 provider 并填入 API Key。
            </span>
          </div>
        )}

        <ChatContainer className="min-h-0 flex-1">
          <ChatViewport>
            <ChatMessageList busy={chat.isLoading}>
              {chat.messages.length === 0 && !chat.isLoading && !restoring && (
                <Welcome readOnly={readOnly} />
              )}
              {chat.messages.map((message) => (
                <Message
                  key={message.id}
                  message={message}
                  quoteAuthor="运维助手"
                  onRegenerate={() => void chat.regenerate()}
                />
              ))}
            </ChatMessageList>
          </ChatViewport>

          {/* PromptInput itself stays width:100%; this host wrapper provides
              genuine outer spacing around its bordered composer and lines it
              up with ChatViewport's message measure. */}
          <div className="mx-auto w-full max-w-cc-measure px-4 pb-5 pt-2 sm:px-6">
            <PromptInput
              placeholder="问点什么，或把日志、截图拖进来"
              streaming={chat.isLoading}
              onStop={chat.stop}
              attachments={attachments}
              showImageButton
              onSubmit={(text, options) => void chat.send(text, { parts: options.parts })}
            />
          </div>
        </ChatContainer>
      </div>
    </ChatThemeProvider>
  )
}

/**
 * What the composer accepts.
 *
 * Images go to the model as images; text files are inlined into the message
 * server-side, which costs a fraction of the tokens and works even against a
 * model with no vision. The extension list is there because browsers report an
 * empty or useless media type for .log / .conf / .env.
 */
const ATTACHMENT_ACCEPT = [
  'image/png',
  'image/jpeg',
  'image/gif',
  'image/webp',
  'text/*',
  '.log',
  '.txt',
  '.conf',
  '.cfg',
  '.ini',
  '.env',
  '.md',
  '.json',
  '.yaml',
  '.yml',
  '.toml',
  '.sh',
  '.sql',
  '.csv',
  '.xml',
].join(',')

const EXAMPLES = [
  '当前有哪些应用？各自的灰度状态如何？',
  'my-api 的 green 槽位最近的日志里有报错吗？',
  '看一下 nginx 配置有没有语法问题',
  '有哪些定时任务最近一次执行失败了？',
]

function Welcome({ readOnly }: { readOnly: boolean }) {
  return (
    <div className="px-2 py-10">
      <div className="mx-auto max-w-lg text-center">
        <div className="mx-auto mb-3 flex h-10 w-10 items-center justify-center rounded-cc-md bg-cc-accent-subtle text-cc-accent">
          <Bot size={19} />
        </div>
        <p className="text-sm font-medium text-cc-fg">通过对话操作这台机器</p>
        <p className="mt-1.5 text-xs leading-relaxed text-cc-muted">
          助手可以查看应用与槽位状态、读 journald 日志、检查 nginx 配置、查看定时任务。
          {readOnly
            ? '当前是只读模式，它只能看，不能改。'
            : '当前允许执行变更操作；shell 命令每次都需要你点击确认。'}
        </p>

        <ul className="mt-5 space-y-1.5 text-left">
          {EXAMPLES.map((example) => (
            <li
              key={example}
              className="rounded-cc-sm border border-cc-border bg-cc-surface px-3 py-2 text-xs text-cc-muted"
            >
              {example}
            </li>
          ))}
        </ul>
      </div>
    </div>
  )
}
