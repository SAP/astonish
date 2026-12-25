import { useEffect, useMemo, useState } from 'react'
import CodeMirror from '@uiw/react-codemirror'
import { EditorView } from '@codemirror/view'
import { LanguageDescription } from '@codemirror/language'
import { languages } from '@codemirror/language-data'
import { json } from '@codemirror/lang-json'
import type { Extension } from '@codemirror/state'

export interface CodeFileViewProps {
  content: string
  language: string
}

function isDark(): boolean {
  return typeof document !== 'undefined' && document.documentElement.classList.contains('dark')
}

/** Read-only, syntax-highlighted source view. */
export default function CodeFileView({ content, language }: CodeFileViewProps) {
  const [lang, setLang] = useState<Extension | null>(language === 'json' ? json() : null)
  useEffect(() => {
    if (language === 'json') return
    const desc = LanguageDescription.matchLanguageName(languages, language, true)
    if (!desc) return
    let live = true
    void desc.load().then(support => { if (live) setLang(support) })
    return () => { live = false }
  }, [language])
  const extensions = useMemo(() => [EditorView.lineWrapping, EditorView.editable.of(false), ...(lang ? [lang] : [])], [lang])
  const pretty = useMemo(() => {
    if (language !== 'json') return content
    try { return JSON.stringify(JSON.parse(content), null, 2) } catch { return content }
  }, [content, language])
  return (
    <div className="text-[12px]" data-testid="file-code">
      <CodeMirror value={pretty} readOnly editable={false} basicSetup={{ foldGutter: true, highlightActiveLine: false }}
        theme={isDark() ? 'dark' : 'light'} extensions={extensions} />
    </div>
  )
}
