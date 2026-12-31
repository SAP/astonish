import { useEffect, useState } from 'react'

export type DocumentTheme = 'dark' | 'light'

function current(): DocumentTheme {
  return document.documentElement.classList.contains('dark') ? 'dark' : 'light'
}

/** The app's theme, from the `dark` class on <html> (kept in sync). */
export default function useDocumentTheme(): DocumentTheme {
  const [theme, setTheme] = useState<DocumentTheme>(current)
  useEffect(() => {
    const obs = new MutationObserver(() => setTheme(current()))
    obs.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] })
    return () => obs.disconnect()
  }, [])
  return theme
}
