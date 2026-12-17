import { cn } from '@/lib/utils'

export interface GitDiffViewProps {
  diff: string
  /** Shown when the diff is empty. */
  empty?: string
}

function lineClass(line: string): string {
  if (line.startsWith('+++') || line.startsWith('---')) return 'text-muted-foreground'
  if (line.startsWith('+')) return 'bg-[color:var(--success)]/10 text-[color:var(--success)]'
  if (line.startsWith('-')) return 'bg-destructive/10 text-destructive'
  if (line.startsWith('@@')) return 'text-primary'
  if (/^(diff |index |new file|deleted file|similarity|rename |old mode|new mode|commit |Author:|Date:)/.test(line)) return 'text-muted-foreground'
  return 'text-foreground'
}

/** Unified diff with added/removed lines colored. */
export default function GitDiffView({ diff, empty = 'No differences' }: GitDiffViewProps) {
  if (!diff.trim()) {
    return <p className="px-3 py-6 text-center text-xs text-muted-foreground">{empty}</p>
  }
  if (diff.includes('Binary files') && diff.split('\n').length < 8) {
    return <p className="px-3 py-6 text-center text-xs text-muted-foreground">Binary file changed</p>
  }
  return (
    <pre className="min-w-max py-2 font-mono text-[11px] leading-relaxed" data-testid="git-diff">
      {diff.replace(/\n$/, '').split('\n').map((line, i) => (
        <div key={i} className={cn('px-3 whitespace-pre', lineClass(line))}>{line || ' '}</div>
      ))}
    </pre>
  )
}
