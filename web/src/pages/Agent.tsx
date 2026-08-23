import { createSSETransport, useChat, type ChatMessage, type Conversation } from '@agent-chat/core'
import {
  ChatContainer,
  ChatMessageList,
  ChatThemeProvider,
  ChatViewport,
  ConversationSidebar,
  Message,
  PromptInput,
} from '@agent-chat/ui'
import { defaultA2UIRegistry } from '@agent-chat/ui/a2ui-registry'
import { AlertTriangle, Bot, PanelLeftClose, PanelLeftOpen, Plus, ShieldCheck } from 'lucide-react'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Link } from 'react-router-dom'

import { Badge, Button, cn } from '@/components/ui'
import { api, getCsrfToken, type AgentSettings } from '@/lib/api'
import { useIsDark } from '@/lib/useIsDark'
import { useToast } from '@/lib/toast'

/** Time-prefixed id, matching the format the backend generates. */
function newConversationId(): string {
  return `${Date.now().toString(16)}-${Math.random().toString(16).slice(2, 10)}`
}

export default function AgentPage() {
  const toast = useToast()
  useIsDark() // re-render on theme change so the chat picks up the dark class

  const [conversationId, setConversationId] = useState(() => newConversationId())
  const [conversations, setConversations] = useState<Conversation[]>([])
  const [settings, setSettings] = useState<AgentSettings | null>(null)
  const [sidebarOpen, setSidebarOpen] = useState(true)

  // The transport reads these through refs so switching conversations does not
  // recreate it — a new transport mid-stream would drop the response.
  const conversationRef = useRef(conversationId)
  conversationRef.current = conversationId

  const transport = useMemo(
    () =>
      createSSETransport({
        url: '/api/agent/chat',
        credentials: 'same-origin',
        headers: () => ({ 'X-CSRF-Token': getCsrfToken() }),
        body: () => ({ conversation_id: conversationRef.current }),
      }),
    [],
  )

  const chat = useChat({
    transport,
    onError: (error) => toast.error('对话出错', error.message),
  })

  const loadConversations = useCallback(async () => {
    try {
      const result = await api.agent.conversations()
      setConversations(
        result.conversations.map((c) => ({
          id: c.id,
          title: c.title || '新对话',
          // The sidebar wants epoch millis; the API speaks RFC3339.
          createdAt: new Date(c.createdAt).getTime(),
          updatedAt: new Date(c.updatedAt).getTime(),
        })),
      )
    } catch {
      // A failed history load must not take the chat down with it.
    }
  }, [])

  useEffect(() => {
    void loadConversations()
    void api.agent.settings().then(setSettings).catch(() => setSettings(null))
  }, [loadConversations])

  // Refresh the list when a turn finishes, so a new conversation appears with
  // the title the server derived from the first message.
  const wasLoading = useRef(false)
  useEffect(() => {
    if (wasLoading.current && !chat.isLoading) void loadConversations()
    wasLoading.current = chat.isLoading
  }, [chat.isLoading, loadConversations])

  async function openConversation(id: string) {
    if (id === conversationId) return
    chat.stop()
    setConversationId(id)
    try {
      const result = await api.agent.conversation(id)
      chat.setMessages(result.messages as ChatMessage[])
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '读取对话失败')
      chat.setMessages([])
    }
  }

  function newConversation() {
    chat.stop()
    chat.clear()
    setConversationId(newConversationId())
  }

  async function deleteConversation(id: string) {
    await api.agent.deleteConversation(id)
    await loadConversations()
    if (id === conversationId) newConversation()
  }

  const readOnly = settings ? !settings.allow_write : true
  const usingMock = settings?.provider === 'mock' || (settings ? !settings.has_api_key && settings.provider !== 'openai' : false)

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
      <div className="flex h-full min-h-0">
        {sidebarOpen && (
          // Rendered directly rather than inside a sized wrapper: the sidebar
          // owns its own width, border and collapse behaviour, and a wrapper
          // that also sets those just double-draws the border.
          <ConversationSidebar
            className="hidden md:flex"
            conversations={conversations}
            activeId={conversationId}
            onSelect={(id) => void openConversation(id)}
            onNewChat={newConversation}
            onDelete={(id) => void deleteConversation(id)}
          />
        )}

        <div className="flex min-w-0 flex-1 flex-col">
          <header className="flex shrink-0 flex-wrap items-center gap-2 border-b border-cc-border bg-cc-surface px-3 py-2">
            <Button
              size="sm"
              variant="ghost"
              onClick={() => setSidebarOpen((v) => !v)}
              className="hidden md:inline-flex"
              aria-label={sidebarOpen ? '收起会话列表' : '展开会话列表'}
            >
              {sidebarOpen ? <PanelLeftClose size={15} /> : <PanelLeftOpen size={15} />}
            </Button>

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
              <Link to="/settings" className="text-xs text-cc-accent hover:underline">
                Agent 设置
              </Link>
              <Button size="sm" icon={<Plus size={14} />} onClick={newConversation}>
                新对话
              </Button>
            </div>
          </header>

          {usingMock && (
            <div className="flex items-start gap-2 border-b border-cc-warning/30 bg-cc-warning-subtle px-4 py-2 text-xs leading-relaxed text-cc-warning">
              <AlertTriangle size={14} className="mt-px shrink-0" />
              <span>
                还没有接入真实模型，当前回复来自内置的 mock provider。到{' '}
                <Link to="/settings" className="underline">
                  设置 → Agent
                </Link>{' '}
                里选择 provider 并填入 API Key。
              </span>
            </div>
          )}

          <ChatContainer className={cn('min-h-0 flex-1')}>
            <ChatViewport>
              <ChatMessageList busy={chat.isLoading}>
                {chat.messages.length === 0 && !chat.isLoading && <Welcome readOnly={readOnly} />}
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

            <PromptInput
              placeholder="问点什么，比如「my-api 现在灰度多少？」"
              streaming={chat.isLoading}
              onStop={chat.stop}
              onSubmit={(text) => void chat.send(text)}
            />
          </ChatContainer>
        </div>
      </div>
    </ChatThemeProvider>
  )
}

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
