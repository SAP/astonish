import {
  BookOpen,
  Grid3X3,
  MessageSquare,
  Terminal,
  Users,
  Wrench,
  type LucideIcon,
} from 'lucide-react'

import AstonishLogo from './AstonishLogo'

interface HomePageProps {
  onSuggestionClick?: (text: string) => void
  userDisplayName?: string
}

const suggestions = [
  'What can you help me with?',
  'Review my GitHub PR',
  'Create an App',
  'Generate a Report',
]

const tiles: { title: string; description: string; Icon: LucideIcon; gradient: string }[] = [
  { title: 'Conversation', description: 'Ask, plan, or think out loud.', Icon: MessageSquare, gradient: 'linear-gradient(135deg, var(--brand), var(--brand-strong))' },
  { title: 'Tools & Actions', description: 'Run commands, touch files, browse.', Icon: Wrench, gradient: 'linear-gradient(135deg, var(--accent2), var(--brand-strong))' },
  { title: 'Knowledge', description: 'Your memories, quietly recalled.', Icon: BookOpen, gradient: 'linear-gradient(135deg, var(--accent3), var(--brand))' },
  { title: 'Fleet Plans', description: 'Multi-agent teams that ship.', Icon: Users, gradient: 'linear-gradient(135deg, var(--brand), var(--accent3))' },
  { title: 'Slash Commands', description: '/status, /drill, /help.', Icon: Terminal, gradient: 'linear-gradient(135deg, var(--accent2), var(--brand))' },
  { title: 'Apps & Flows', description: 'Reusable interfaces on tap.', Icon: Grid3X3, gradient: 'linear-gradient(135deg, var(--accent3), var(--accent2))' },
]

function firstName(displayName?: string): string {
  if (!displayName?.trim()) return 'there'
  return displayName.trim().split(/\s+/)[0]
}

export default function HomePage({ onSuggestionClick, userDisplayName }: HomePageProps) {
  const name = firstName(userDisplayName)

  return (
    <div className="flex flex-1 flex-col items-center justify-center overflow-y-auto px-6 py-6">
      <div className="flex w-full max-w-[900px] flex-col items-center gap-5">
        <div className="hero-card-nova w-full px-6 py-5 text-center shadow-none sm:px-8 sm:py-6">
          <AstonishLogo size="lg" className="mx-auto" />
          <h1 className="font-display mt-4 text-[28px] font-semibold leading-tight tracking-[-0.02em] text-foreground">
            Hello, {name}.{' '}
            <em className="text-gradient-nova not-italic" style={{ fontStyle: 'italic' }}>
              Ready when you are.
            </em>
          </h1>
          <p className="mx-auto mt-2 max-w-[480px] text-[14px] leading-relaxed text-muted-foreground text-pretty">
            I&apos;m here to run tasks, wrangle knowledge, and spin up little agent teams — whatever the day throws at us.
          </p>
          <div className="mt-5 flex flex-wrap items-center justify-center gap-2">
            {suggestions.map((text) => (
              <button
                key={text}
                type="button"
                onClick={() => onSuggestionClick?.(text)}
                className="h-9 rounded-full border border-[color:var(--border)] bg-transparent px-4 text-[13.5px] text-foreground transition-colors duration-150 hover:bg-[color:var(--item-hover)]"
              >
                {text}
              </button>
            ))}
          </div>
        </div>

        <div className="grid w-full grid-cols-1 gap-2.5 sm:grid-cols-2 sm:gap-3">
          {tiles.map(({ title, description, Icon, gradient }) => (
            <div
              key={title}
              className="group flex items-start gap-3 rounded-xl border border-[color:var(--card-border)] bg-[color:var(--card)] px-3.5 py-3.5 shadow-none transition-colors duration-150 hover:bg-[color:var(--item-hover)]"
            >
              <div
                className="tile-gradient flex size-9 shrink-0 items-center justify-center rounded-[10px] text-white"
                style={{ background: gradient }}
              >
                <Icon size={17} strokeWidth={1.75} />
              </div>
              <div className="min-w-0 pt-0.5">
                <h3 className="text-[14px] font-medium text-foreground">
                  {title}
                </h3>
                <p className="mt-0.5 text-[13px] leading-relaxed text-muted-foreground">
                  {description}
                </p>
              </div>
            </div>
          ))}
        </div>
      </div>
    </div>
  )
}
