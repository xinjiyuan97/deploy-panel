import { useCallback, useEffect, useRef, useState } from 'react'

type Resource<T> = {
  data: T | undefined
  error: string | null
  loading: boolean
  /** True only for the first load, so refreshes do not blank the page. */
  initial: boolean
  reload: () => Promise<void>
  setData: (value: T) => void
}

/**
 * Loads an async value, with optional polling.
 *
 * Deliberately small: the panel has no server-state library, and the two things
 * every page here actually needs are "load this" and "poll it while I watch a
 * deploy". Anything more would be a dependency carrying features nothing uses.
 */
export function useResource<T>(
  loader: (signal: AbortSignal) => Promise<T>,
  deps: unknown[] = [],
  options: { pollMs?: number; enabled?: boolean } = {},
): Resource<T> {
  const { pollMs, enabled = true } = options

  const [data, setData] = useState<T | undefined>(undefined)
  const [error, setError] = useState<string | null>(null)
  const [loading, setLoading] = useState(enabled)
  const [initial, setInitial] = useState(true)

  // Keeping the loader in a ref lets callers pass an inline arrow without
  // making every render a new effect.
  const loaderRef = useRef(loader)
  loaderRef.current = loader

  const abortRef = useRef<AbortController | null>(null)

  const run = useCallback(async () => {
    abortRef.current?.abort()
    const controller = new AbortController()
    abortRef.current = controller

    setLoading(true)
    try {
      const result = await loaderRef.current(controller.signal)
      if (controller.signal.aborted) return
      setData(result)
      setError(null)
    } catch (err) {
      if (controller.signal.aborted) return
      // An aborted fetch surfaces as an AbortError; it is not a failure the
      // user should see.
      if (err instanceof DOMException && err.name === 'AbortError') return
      setError(err instanceof Error ? err.message : '加载失败')
    } finally {
      if (!controller.signal.aborted) {
        setLoading(false)
        setInitial(false)
      }
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  useEffect(() => {
    if (!enabled) {
      setLoading(false)
      setInitial(false)
      return
    }
    void run()
    return () => abortRef.current?.abort()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [enabled, ...deps])

  useEffect(() => {
    if (!pollMs || !enabled) return
    const id = window.setInterval(() => {
      // Polling a page nobody is looking at wastes the server's time; the
      // visibilitychange listener below picks it back up.
      if (document.visibilityState === 'visible') void run()
    }, pollMs)
    return () => window.clearInterval(id)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pollMs, enabled, ...deps])

  useEffect(() => {
    if (!pollMs || !enabled) return
    const onVisible = () => {
      if (document.visibilityState === 'visible') void run()
    }
    document.addEventListener('visibilitychange', onVisible)
    return () => document.removeEventListener('visibilitychange', onVisible)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pollMs, enabled])

  return { data, error, loading, initial, reload: run, setData }
}
