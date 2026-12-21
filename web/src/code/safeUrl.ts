/**
 * Returns u only when it is an absolute http(s) URL, so server-provided values
 * (repository, pull request, device-flow links) can't become `javascript:` or
 * other unsafe hrefs. Anything else yields undefined: render no link.
 */
export function safeHttpUrl(u?: string): string | undefined {
  if (!u) return undefined
  try {
    const { protocol } = new URL(u)
    return protocol === 'http:' || protocol === 'https:' ? u : undefined
  } catch {
    return undefined
  }
}
