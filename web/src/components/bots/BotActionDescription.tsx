import { type BotApproval } from '@/api/bots'

const ActionTool = { SkillLookup: 'skill_lookup', BrowserResize: 'browser_resize' } as const
const ParameterState = { Empty: 'empty', Ready: 'ready', Invalid: 'invalid' } as const
const publicFields = ['tool', 'effect', 'arguments', 'recipient', 'merchant', 'currency', 'spend_minor', 'target_fingerprint', 'target_snapshot'] as const
const privateField = /secret|token|password|credential|authorization|checkpoint|private/i
const bounded = (text: string) => text.length > 240 ? `${text.slice(0, 240)}…` : text
const words = (text: string) => text.replace(/[_-]+/g, ' ')
const label = (text: string) => { const value = words(text); return value.charAt(0).toUpperCase() + value.slice(1) }
const record = (value: unknown): value is Record<string, unknown> => !!value && typeof value === 'object' && !Array.isArray(value)

// Both views use this projection. Encoded arguments must be decoded before
// redaction; a JSON string must not bypass the private-field filter.
function publicAction(action: BotApproval['action']) {
  const source = record(action) ? action : {}
  let args = source.arguments, state: typeof ParameterState[keyof typeof ParameterState] = ParameterState.Empty
  if (typeof args === 'string') {
    try { args = JSON.parse(args) } catch { args = undefined; state = ParameterState.Invalid }
  }
  if (args !== undefined && args !== null) {
    if (record(args)) state = Object.keys(args).length ? ParameterState.Ready : ParameterState.Empty
    else { args = undefined; state = ParameterState.Invalid }
  }
  const fields = Object.fromEntries(publicFields.filter(key => source[key] !== undefined).map(key => [key, key === 'arguments' ? args : source[key]]))
  const technical = JSON.stringify(fields, (key, value: unknown) => {
    if (privateField.test(key)) return undefined
    if (typeof value === 'string' && value.includes('SECRET_')) return '[redacted]'
    return value
  }, 2)
  return { fields: JSON.parse(technical) as Record<string, unknown>, technical, state }
}

/** Presentation only. The saved descriptor/digest, not these words, authorizes execution. */
export function BotActionDescription({ action }: { action: BotApproval['action'] }) {
  const { fields, technical, state } = publicAction(action)
  const args = record(fields.arguments) ? fields.arguments : {}
  const tool = typeof fields.tool === 'string' ? fields.tool : ''
  const savedText = record(action) ? (typeof action.summary === 'string' ? action.summary : action.description) : undefined
  const fallback = typeof savedText === 'string' && savedText.trim() && !/^[\s]*[\[{]/.test(savedText) && !savedText.includes('SECRET_') ? savedText : 'Review saved action'
  let title = tool ? `Run ${words(tool)}` : fallback
  if (tool === ActionTool.SkillLookup) title = typeof args.name === 'string' && args.name.trim() ? `Load skill ${args.name}` : 'Load skill'
  if (tool === ActionTool.BrowserResize) {
    title = 'Resize browser'
    if (typeof args.width === 'number' && Number.isInteger(args.width) && args.width > 0 && typeof args.height === 'number' && Number.isInteger(args.height) && args.height > 0) title += ` to ${args.width} × ${args.height}`
  }
  const rows: { label: string; value: string }[] = []
  let omitted = false
  const append = (value: unknown, path: string, depth = 0) => {
    if (rows.length >= 8) { omitted = true; return }
    if (depth >= 4 && value !== null && typeof value === 'object') { rows.push({ label: path, value: 'See technical details' }); return }
    if (Array.isArray(value)) {
      if (!value.length) rows.push({ label: path, value: 'None' })
      else value.forEach((item, index) => append(item, `${path} · ${index + 1}`, depth + 1))
    } else if (record(value)) {
      Object.entries(value).forEach(([key, item]) => append(item, path ? `${path} · ${label(key)}` : label(key), depth + 1))
    } else if (value !== undefined) rows.push({ label: path, value: bounded(value === null ? 'Not provided' : String(value)) })
  }
  append(args, '')
  for (const key of publicFields) {
    if (key !== 'tool' && key !== 'arguments' && !(key === 'effect' && fields[key] === 'unknown')) append(fields[key], label(key))
  }
  return <>
    <section aria-label="Action description" className="space-y-2 whitespace-pre-wrap break-words">
      <p className="font-medium">{bounded(title)}</p>
      {!!rows.length && <dl className="space-y-1">{rows.map((row, index) => <div key={index}><dt className="inline text-muted-foreground">{bounded(row.label)}: </dt><dd className="inline">{row.value}</dd></div>)}</dl>}
      {state === ParameterState.Invalid ? <p className="text-muted-foreground">Saved action parameters could not be read.</p> : !rows.length && <p className="text-muted-foreground">No action parameters were provided.</p>}
      {omitted && <p className="text-muted-foreground">More parameters in technical details.</p>}
    </section>
    <details className="rounded-md border border-border p-3">
      <summary className="cursor-pointer text-muted-foreground">Technical details</summary>
      <pre aria-label="Captured action details" tabIndex={0} className="mt-2 max-h-80 overflow-auto whitespace-pre-wrap break-words text-xs">{technical}</pre>
    </details>
  </>
}
