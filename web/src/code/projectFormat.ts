/** Formatting helpers shared by the Projects UI. */

export const REPO_NAME_PATTERN = /^[A-Za-z0-9._-]{1,100}$/

/** Suggests a GitHub repository name from a session title. */
export function slugifyRepoName(title: string): string {
  return title
    .toLowerCase()
    .trim()
    .replace(/\s+/g, '-')
    .replace(/[^a-z0-9._-]/g, '')
    .replace(/-+/g, '-')
    .replace(/^[-.]+|[-.]+$/g, '')
    .slice(0, 100)
}

/** Validation message for a repository name, or null when valid. */
export function repoNameError(name: string): string | null {
  if (!name) return 'Enter a repository name'
  if (name.length > 100) return 'Use at most 100 characters'
  if (!REPO_NAME_PATTERN.test(name)) return 'Use letters, numbers, ".", "-" or "_" only'
  return null
}

/** Duration between two ISO timestamps as `12s` or `1m 04s`. */
export function formatStepDuration(startedAt?: string, finishedAt?: string, now = Date.now()): string {
  if (!startedAt) return ''
  const start = Date.parse(startedAt)
  const end = finishedAt ? Date.parse(finishedAt) : now
  if (!Number.isFinite(start) || !Number.isFinite(end) || end < start) return ''
  const total = Math.round((end - start) / 1000)
  if (total < 60) return `${total}s`
  const minutes = Math.floor(total / 60)
  const seconds = total % 60
  return `${minutes}m ${String(seconds).padStart(2, '0')}s`
}

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let value = bytes
  let i = 0
  while (value >= 1024 && i < units.length - 1) {
    value /= 1024
    i++
  }
  return `${value >= 10 || i === 0 ? Math.round(value) : value.toFixed(1)} ${units[i]}`
}
