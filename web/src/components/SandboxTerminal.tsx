import { useCallback, useEffect, useRef, useState } from 'react'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import { WebLinksAddon } from '@xterm/addon-web-links'
import { RotateCcw } from 'lucide-react'
import '@xterm/xterm/css/xterm.css'

export interface SandboxTerminalProps {
  /** WebSocket URL of a PTY bridge (binary stdin/stdout, JSON resize frames). */
  wsUrl: string
  theme: 'dark' | 'light'
  /** Line printed when the connection opens. */
  banner?: string
  /** Called when the WebSocket closes unexpectedly (shell exited / dropped). */
  onDisconnect?: () => void
  /** Show a Reconnect overlay after an unexpected disconnect. */
  reconnectable?: boolean
  /**
   * Resolves the WebSocket URL on every connect, including Reconnect (the
   * desktop app asks its engine for a fresh ticket). Used instead of wsUrl
   * when set; a rejection shows the error and the Reconnect overlay.
   */
  resolveUrl?: () => Promise<string>
  className?: string
}

function xtermTheme(theme: 'dark' | 'light') {
  return theme === 'dark' ? {
    background: '#1a1a2e',
    foreground: '#e4e4e7',
    cursor: 'var(--brand)',
    selectionBackground: 'color-mix(in oklab, var(--brand) 30%, transparent)',
  } : {
    background: '#ffffff',
    foreground: '#1f2937',
    cursor: 'var(--brand-strong)',
    selectionBackground: 'color-mix(in oklab, var(--brand-strong) 20%, transparent)',
  }
}

/**
 * xterm.js terminal bridged to a sandbox PTY over WebSocket.
 *
 * Protocol:
 * - Binary frames: stdin/stdout (raw PTY data)
 * - Text frames from client: JSON control messages (resize)
 */
export default function SandboxTerminal({ wsUrl, theme, banner, onDisconnect, reconnectable = false, resolveUrl, className }: SandboxTerminalProps) {
  const containerRef = useRef<HTMLDivElement>(null)
  const terminalRef = useRef<Terminal | null>(null)
  const wsRef = useRef<WebSocket | null>(null)
  const fitAddonRef = useRef<FitAddon | null>(null)
  // Keep callbacks in refs so parent re-renders do not tear down the session.
  const onDisconnectRef = useRef(onDisconnect)
  useEffect(() => { onDisconnectRef.current = onDisconnect }, [onDisconnect])
  const resolveUrlRef = useRef(resolveUrl)
  useEffect(() => { resolveUrlRef.current = resolveUrl }, [resolveUrl])
  const hasResolver = !!resolveUrl
  // Connect attempt id: a URL resolved for an older attempt (torn down by
  // cleanup, StrictMode or Reconnect) is ignored.
  const attemptRef = useRef(0)
  const themeRef = useRef(theme)
  const [disconnected, setDisconnected] = useState(false)
  const [attempt, setAttempt] = useState(0)

  const connect = useCallback(() => {
    if (!containerRef.current) return

    const terminal = new Terminal({
      cursorBlink: true,
      fontSize: 13,
      fontFamily: 'JetBrains Mono, Menlo, Monaco, Consolas, monospace',
      theme: xtermTheme(themeRef.current),
      allowProposedApi: true,
    })

    const fitAddon = new FitAddon()
    terminal.loadAddon(fitAddon)
    terminal.loadAddon(new WebLinksAddon())
    terminal.open(containerRef.current)
    fitAddon.fit()
    terminalRef.current = terminal
    fitAddonRef.current = fitAddon

    const openSocket = (url: string) => {
      const ws = new WebSocket(url)
      ws.binaryType = 'arraybuffer'
      wsRef.current = ws

      ws.onopen = () => {
        if (banner) terminal.writeln(`\x1b[90m--- ${banner} ---\x1b[0m`)
        const dims = fitAddon.proposeDimensions()
        if (dims) ws.send(JSON.stringify({ type: 'resize', cols: dims.cols, rows: dims.rows }))
      }
      ws.onmessage = (event) => {
        if (event.data instanceof ArrayBuffer) terminal.write(new Uint8Array(event.data))
        else if (typeof event.data === 'string') terminal.write(event.data)
      }
      ws.onclose = () => {
        // Only the current socket may report a drop: a socket closed by
        // cleanup (re-render, StrictMode, Reconnect) reports its close later,
        // after a new socket is already live.
        if (wsRef.current !== ws) return
        terminal.writeln('\r\n\x1b[90m--- Disconnected ---\x1b[0m')
        setDisconnected(true)
        onDisconnectRef.current?.()
      }
      ws.onerror = () => {
        if (wsRef.current !== ws) return
        terminal.writeln('\r\n\x1b[31m--- Connection error ---\x1b[0m')
      }
      terminal.onData((data) => {
        if (ws.readyState === WebSocket.OPEN) ws.send(new TextEncoder().encode(data))
      })
      terminal.onResize(({ cols, rows }) => {
        if (ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ type: 'resize', cols, rows }))
      })
    }

    const id = ++attemptRef.current
    const resolver = hasResolver ? resolveUrlRef.current : undefined
    if (!resolver) {
      openSocket(wsUrl)
      return
    }
    terminal.writeln('\x1b[90m--- Connecting ---\x1b[0m')
    resolver().then(
      url => {
        if (attemptRef.current !== id || terminalRef.current !== terminal) return
        openSocket(url)
      },
      (err: unknown) => {
        if (attemptRef.current !== id || terminalRef.current !== terminal) return
        const msg = err instanceof Error ? err.message : String(err)
        terminal.writeln(`\r\n\x1b[31m--- Could not connect: ${msg} ---\x1b[0m`)
        setDisconnected(true)
      },
    )
  }, [wsUrl, banner, hasResolver])

  // A theme change recolours the live terminal; it never reconnects (which
  // would start a new shell).
  useEffect(() => {
    themeRef.current = theme
    if (terminalRef.current) terminalRef.current.options.theme = xtermTheme(theme)
  }, [theme])

  useEffect(() => {
    if (!containerRef.current) return
    const observer = new ResizeObserver(() => {
      try { fitAddonRef.current?.fit() } catch { /* container might be hidden */ }
    })
    observer.observe(containerRef.current)
    return () => observer.disconnect()
  }, [])

  useEffect(() => {
    setDisconnected(false)
    connect()
    return () => {
      const ws = wsRef.current
      // Detach first so its (asynchronous) close is never seen as a drop.
      wsRef.current = null
      ws?.close()
      terminalRef.current?.dispose()
      terminalRef.current = null
    }
  }, [connect, attempt])

  return (
    <div className={className ?? 'relative h-full w-full'}>
      <div
        ref={containerRef}
        className="h-full w-full min-h-[300px]"
        style={{ background: theme === 'dark' ? '#1a1a2e' : '#ffffff', borderRadius: '8px', padding: '4px' }}
      />
      {reconnectable && disconnected && (
        <div className="absolute inset-0 flex items-center justify-center rounded-lg bg-background/70 backdrop-blur-sm">
          <button
            type="button"
            onClick={() => setAttempt(a => a + 1)}
            className="inline-flex items-center gap-2 rounded-lg border border-border bg-card px-3 py-2 text-sm font-medium text-foreground shadow-sm transition hover:bg-[color:var(--item-hover)]"
          >
            <RotateCcw className="size-4" aria-hidden /> Reconnect
          </button>
        </div>
      )}
    </div>
  )
}
