import { useEffect, useState } from 'react'

/**
 * Tracks the `dark` class on <html>.
 *
 * Components that render into a canvas (xterm) or manage their own theme object
 * (CodeMirror) cannot pick up CSS variables, so they need the theme as a value.
 * A MutationObserver rather than a context, because the class is also set by the
 * inline script in index.html before React exists.
 */
export function useIsDark(): boolean {
  const [dark, setDark] = useState(() => document.documentElement.classList.contains('dark'))

  useEffect(() => {
    const observer = new MutationObserver(() => {
      setDark(document.documentElement.classList.contains('dark'))
    })
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] })
    return () => observer.disconnect()
  }, [])

  return dark
}
