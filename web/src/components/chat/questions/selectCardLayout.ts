/** Tiles keep the thumbnail grid. Text-only options use a stacked row list. */
export function selectCardLayout(
  options: Array<{ thumbnail?: unknown; description?: string }>,
): 'tiles' | 'rows' {
  if (options.some((option) => option.thumbnail)) return 'tiles'
  return 'rows'
}
