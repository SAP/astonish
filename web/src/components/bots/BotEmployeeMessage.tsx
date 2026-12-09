import ReactMarkdown, { type Components, type UrlTransform } from 'react-markdown'
import remarkGfm from 'remark-gfm'

/** The same markdown assistant content used in the transcript, beside exact controls. */
export default function BotEmployeeMessage({ children, role, components, urlTransform }: { children: string; role?: 'alert' | 'status'; components?: Components; urlTransform?: UrlTransform }) {
  return <div role={role} className="markdown-body text-sm text-foreground"><ReactMarkdown remarkPlugins={[remarkGfm]} components={components} urlTransform={urlTransform}>{children}</ReactMarkdown></div>
}
