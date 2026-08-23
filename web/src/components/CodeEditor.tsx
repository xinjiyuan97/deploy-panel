import { StreamLanguage } from '@codemirror/language'
import { nginx } from '@codemirror/legacy-modes/mode/nginx'
import { shell } from '@codemirror/legacy-modes/mode/shell'
import { EditorView } from '@codemirror/view'
import CodeMirror from '@uiw/react-codemirror'
import { useMemo } from 'react'

import { useIsDark } from '@/lib/useIsDark'

const LANGUAGES = {
  nginx: StreamLanguage.define(nginx),
  shell: StreamLanguage.define(shell),
} as const

/**
 * A CodeMirror 6 editor themed to match the panel.
 *
 * CodeMirror rather than Monaco: Monaco is ~3MB of worker bundles for features
 * this panel does not use, and the whole frontend ships inside a Go binary.
 * nginx and shell modes come from @codemirror/legacy-modes, which is a few KB.
 */
export function CodeEditor({
  value,
  onChange,
  language = 'nginx',
  height = '480px',
  readOnly = false,
}: {
  value: string
  onChange?: (value: string) => void
  language?: keyof typeof LANGUAGES
  height?: string
  readOnly?: boolean
}) {
  const dark = useIsDark()

  const extensions = useMemo(
    () => [
      LANGUAGES[language],
      EditorView.lineWrapping,
      EditorView.theme({
        '&': { fontSize: '12.5px', backgroundColor: 'transparent' },
        '.cm-content': {
          fontFamily: 'ui-monospace, SFMono-Regular, "SF Mono", Menlo, Consolas, monospace',
          padding: '10px 0',
        },
        '.cm-gutters': {
          backgroundColor: 'transparent',
          border: 'none',
          color: dark ? '#5a5a63' : '#a1a1aa',
        },
        '.cm-activeLine': { backgroundColor: dark ? '#ffffff08' : '#00000005' },
        '.cm-activeLineGutter': { backgroundColor: 'transparent' },
        '&.cm-focused': { outline: 'none' },
      }),
    ],
    [language, dark],
  )

  return (
    <div className="overflow-hidden rounded-cc-sm border border-cc-border bg-cc-surface">
      <CodeMirror
        value={value}
        height={height}
        theme={dark ? 'dark' : 'light'}
        editable={!readOnly}
        readOnly={readOnly}
        extensions={extensions}
        onChange={onChange}
        basicSetup={{
          lineNumbers: true,
          foldGutter: true,
          highlightActiveLine: !readOnly,
          autocompletion: false,
          // Bracket matching in nginx config is genuinely useful; the default
          // auto-closing is not, because most `{` here are typed as part of a
          // paste rather than by hand.
          closeBrackets: false,
        }}
      />
    </div>
  )
}
