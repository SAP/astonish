import { getTeamTerminalWsUrl } from '../api/sandbox'
import SandboxTerminal from './SandboxTerminal'

interface TeamContainerTerminalProps {
  teamSlug: string
  theme: 'dark' | 'light'
  /** Called when the WebSocket connection is closed (shell exited). */
  onDisconnect?: () => void
}

/**
 * TeamContainerTerminal renders an xterm.js terminal connected via WebSocket
 * to the team's sandbox template container.
 */
export default function TeamContainerTerminal({ teamSlug, theme, onDisconnect }: TeamContainerTerminalProps) {
  return (
    <SandboxTerminal
      wsUrl={getTeamTerminalWsUrl(teamSlug)}
      theme={theme}
      banner="Connected to team container"
      onDisconnect={onDisconnect}
      className="w-full h-full"
    />
  )
}
