// Shared presentation tokens for Bot and Chat navigation (not transcript rendering).
export const sidebarHeaderClass = 'flex h-12 items-center justify-between px-3'
export const sidebarHeadingClass = 'px-2 text-[13px] font-medium text-muted-foreground'
export const sidebarActionClass = 'size-8 rounded-lg text-muted-foreground hover:text-foreground'
export const sidebarRowClass = 'group flex h-[var(--app-row-height)] w-full items-center gap-2 rounded-[10px] text-left transition-colors duration-150'
export const sidebarRowPaddingClass = 'px-2.5'
export const sidebarTitleClass = 'min-w-0 flex-1 truncate text-[14px] text-foreground'
export const sidebarMetadataClass = 'shrink-0 text-[12px] text-[color:var(--text-faint)] tabular-nums'
export const sidebarSeparatorClass = 'size-0.5 rounded-full bg-[color:var(--text-faint)] opacity-60'
export const sidebarTrashClass = 'shrink-0 cursor-pointer items-center justify-center rounded-md p-1 text-muted-foreground transition-colors hover:bg-destructive/10 hover:text-destructive focus-visible:outline focus-visible:outline-ring'

/** Row tooltip that keeps the message count once it leaves the visible row. */
export function sidebarRowTooltip(count: number | undefined, timeAgo: string, prefix?: string): string {
  const parts: string[] = []
  if (prefix) parts.push(prefix)
  if (count !== undefined) parts.push(`${count} message${count !== 1 ? 's' : ''}`)
  if (timeAgo) parts.push(timeAgo)
  return parts.join(' · ')
}

export function formatTimeAgo(dateStr: string): string {
  const date = new Date(dateStr)
  if (!dateStr || !Number.isFinite(date.getTime())) return ''
  const mins = Math.floor((Date.now() - date.getTime()) / 60000)
  if (mins < 1) return 'just now'
  if (mins < 60) return `${mins}m ago`
  const hours = Math.floor(mins / 60)
  if (hours < 24) return `${hours}h ago`
  const days = Math.floor(hours / 24)
  if (days < 7) return `${days}d ago`
  return date.toLocaleDateString()
}
