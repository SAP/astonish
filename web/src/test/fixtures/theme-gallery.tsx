// Dev-only fixture: renders real Studio chrome for any brand pack × mode with no
// network. Driven by tests/scenarios/studio-theme-ui.mjs (computed-style checks).
import { createRoot } from 'react-dom/client'

import TopBar from '@/components/TopBar'
import SessionSidebar from '@/components/chat/SessionSidebar'
import HomePage from '@/components/HomePage'
import AppPreviewCard from '@/components/chat/AppPreviewCard'
import CodeSidebar from '@/code/CodeSidebar'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { isShippedBrandTheme } from '@/themes/brandTheme'
import '@/index.css'

const params = new URLSearchParams(location.search)
const packParam = params.get('pack') || 'neutral'
const pack = isShippedBrandTheme(packParam) ? packParam : 'neutral'
const mode: 'dark' | 'light' = params.get('mode') === 'light' ? 'light' : 'dark'
document.documentElement.dataset.theme = pack
document.documentElement.classList.toggle('dark', mode === 'dark')

// No backend: every request resolves to an empty JSON object.
window.fetch = (() => Promise.resolve(new Response('{}', { headers: { 'Content-Type': 'application/json' } }))) as typeof window.fetch

const noop = () => {}
const now = Date.now()
const sessions = [
  { id: 's1', title: 'Plan the Q3 launch', createdAt: '', updatedAt: new Date(now - 2 * 60000).toISOString(), messageCount: 12 },
  { id: 's2', title: 'Summarize customer feedback', createdAt: '', updatedAt: new Date(now - 3 * 3600000).toISOString(), messageCount: 4 },
  { id: 's3', title: 'Refactor billing service', createdAt: '', updatedAt: new Date(now - 2 * 86400000).toISOString(), messageCount: 27 },
  { id: 's4', title: 'Weekly status report', createdAt: '', updatedAt: new Date(now - 5 * 86400000).toISOString(), messageCount: 1 },
]

function Gallery() {
  return (
    <div className="flex h-screen flex-col bg-background text-foreground">
      <div data-testid="gallery-header">
        <TopBar theme={mode} onToggleTheme={noop} onOpenSandbox={noop} defaultProvider="openai" defaultModel="gpt-x" currentView="chat" />
      </div>
      <div className="flex min-h-0 flex-1">
        <div data-testid="gallery-sidebar" className="flex">
          <SessionSidebar
            sessions={sessions}
            activeSessionId="s1"
            sessionFilter=""
            onSessionFilterChange={noop}
            isLoadingSessions={false}
            sidebarCollapsed={false}
            onToggleSidebar={noop}
            onSelectSession={noop}
            onNewSession={noop}
            onDeleteSession={noop}
            onStartFleet={noop}
            theme={mode}
          />
        </div>
        <main className="flex min-w-0 flex-1 flex-col overflow-y-auto">
          <HomePage userDisplayName="Ada Lovelace" onSuggestionClick={noop} />
          <section data-testid="gallery-controls" className="mx-auto flex w-full max-w-3xl flex-col gap-4 px-6 pb-10">
            <div className="flex flex-wrap items-center gap-3">
              <Button data-testid="gallery-primary">Continue</Button>
              <Button variant="outline" data-testid="gallery-outline">Cancel</Button>
              <Button variant="secondary">Secondary</Button>
              <Button variant="ghost">Ghost</Button>
              <Button data-testid="gallery-send" className="send-gradient size-8 rounded-full p-0" aria-label="Send">↑</Button>
              <button className="bg-primary text-primary-foreground rounded-lg px-3 py-1.5 text-sm font-medium" data-testid="gallery-legacy-primary">Save</button>
            </div>
            <div className="flex flex-wrap items-center gap-3">
              <Tabs defaultValue="chat"><TabsList><TabsTrigger value="chat">Chat</TabsTrigger><TabsTrigger value="flows">Flows</TabsTrigger><TabsTrigger value="apps">Apps</TabsTrigger></TabsList></Tabs>
              <Badge>Default</Badge>
              <Badge variant="outline">Outline</Badge>
              <Input placeholder="Search…" className="w-56" />
            </div>
            <div className="flex justify-end">
              <div className="chat-bubble-user max-w-[80%] px-4 py-2" data-testid="gallery-bubble">Hello, can you help me plan the launch?</div>
            </div>
            <div className="chat-bubble-agent" data-testid="gallery-agent-reply">
            <div className="markdown-body" data-testid="gallery-markdown">
              <p>Sure. Here is a short plan with <code>inline code</code> and a list:</p>
              <ul><li>Define the scope</li><li>Draft the timeline</li></ul>
              <pre><code>{'npm run build'}</code></pre>
            </div>
            </div>
            <div data-testid="gallery-app-card">
              <AppPreviewCard data={{ type: 'app_preview', code: 'export default function App(){return <div className="p-4 text-app">Hello</div>}', title: 'Sample app', description: 'Gallery sample', version: 1 }} isActive onSave={noop} />
            </div>
          </section>
        </main>
        <div data-testid="gallery-code-sidebar" className="flex">
          <CodeSidebar sessions={[]} loading={false} activeId="" onNavigate={noop} projects={[]} />
        </div>
      </div>
    </div>
  )
}

createRoot(document.getElementById('root')!).render(<Gallery />)
