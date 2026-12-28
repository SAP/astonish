import { useState } from 'react'
import { Loader2, Download, Globe } from 'lucide-react'

// --- Type definitions ---

export interface ToolInfo {
  id?: string
  mcpId?: string
  name: string
  description?: string
  source?: string
  envVars?: Record<string, string>
  requiresApiKey?: boolean
  collectedEnv?: Record<string, string>
  installable?: boolean
  [key: string]: any
}

export interface InternetResult {
  name: string
  description?: string
  command?: string
  args?: string[]
  envVars?: Record<string, string>
  url?: string
  confidence?: number
  [key: string]: any
}

export interface InternetResultsPanelProps {
  results: InternetResult[]
  onClear?: () => void
  onInstall: (result: InternetResult, envValues: Record<string, string>) => Promise<void>
  installingTool: string | null
}

// Component for displaying internet search results (AI-found MCP servers)
export function InternetResultsPanel({ results, onClear, onInstall, installingTool }: InternetResultsPanelProps) {
  const [isExpanded, setIsExpanded] = useState(false)
  const [expandedResult, setExpandedResult] = useState<number | null>(null)
  const [envValues, setEnvValues] = useState<Record<string, string>>({})
  const INITIAL_COUNT = 3
  
  const displayedResults = isExpanded ? results : results.slice(0, INITIAL_COUNT)
  const hasMore = results.length > INITIAL_COUNT
  
  // Format confidence as percentage
  const formatConfidence = (conf: number) => Math.round((conf || 0) * 100) + '%'
  
  const handleInstallClick = (result: InternetResult, idx: number) => {
    const hasEnvVars = result.envVars && Object.keys(result.envVars).length > 0
    if (hasEnvVars && expandedResult !== idx) {
      // Expand to show env var inputs
      setExpandedResult(idx)
      // Initialize env values empty (envVars contains instructional placeholders, not real defaults)
      const initial: Record<string, string> = {}
      Object.keys(result.envVars!).forEach(k => initial[k] = '')
      setEnvValues(initial)
    } else {
      // Install with only the filled env vars (filter out empty ones)
      const filledEnv = Object.fromEntries(
        Object.entries(envValues).filter(([_, v]) => v?.trim())
      )
      onInstall(result, filledEnv)
    }
  }
  
  return (
    <div className="bg-[color:var(--item-hover)] border border-[color:var(--border)] rounded-lg p-3 space-y-3">
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-2 text-sm font-medium text-blue-300">
          <Globe size={16} />
          <span>Found {results.length} MCP servers online:</span>
        </div>
        <button
          onClick={onClear}
          className="text-xs text-[var(--text-muted)] hover:text-[var(--text-secondary)]"
        >
          ✕ Clear
        </button>
      </div>
      
      <div className="text-xs text-yellow-400 bg-yellow-900/20 px-2 py-1 rounded">
        ⚠️ These are AI suggestions. Verify before installing.
      </div>
      
      <div className="space-y-3">
        {displayedResults.map((result, idx) => (
          <div 
            key={idx}
            className="bg-[var(--bg-primary)]/50 rounded-lg p-3 space-y-2"
          >
            <div className="flex items-start justify-between gap-2">
              <div className="flex-1 min-w-0">
                <div className="font-medium text-sm text-[var(--text-primary)]">
                  {result.name}
                  <span className="ml-2 text-xs text-blue-400">
                    {formatConfidence(result.confidence!)} match
                  </span>
                </div>
                <div className="text-xs text-[var(--text-secondary)] mt-0.5">
                  {result.description}
                </div>
              </div>
              {/* Install button - only show when NOT expanded */}
              {expandedResult !== idx && (
                <button
                  onClick={() => handleInstallClick(result, idx)}
                  disabled={installingTool === result.name}
                  className="px-3 py-1 text-xs bg-blue-600 hover:bg-blue-700 text-white rounded disabled:opacity-50 flex items-center gap-1"
                >
                  {installingTool === result.name ? (
                    <><Loader2 size={12} className="animate-spin" /> Installing...</>
                  ) : (
                    <><Download size={12} /> Install</>
                  )}
                </button>
              )}
            </div>
            
            {/* Install command preview */}
            <div className="text-xs bg-[var(--bg-secondary)] p-2 rounded font-mono text-[var(--text-muted)]">
              {result.command} {(result.args || []).join(' ')}
            </div>
            
            {/* Expanded configuration section with env vars and Cancel/Install buttons */}
            {expandedResult === idx && (
              <div className="space-y-3 pt-2 border-t border-blue-500/20">
                {result.envVars && Object.keys(result.envVars).length > 0 && (
                  <div className="space-y-2">
                    <div className="text-xs text-yellow-400">Configure environment variables (optional):</div>
                    {Object.entries(result.envVars).map(([key, placeholder]) => (
                      <div key={key} className="flex items-center gap-2">
                        <label className="text-xs text-[var(--text-secondary)] min-w-[100px]">{key}:</label>
                        <input
                          type={key.toLowerCase().includes('key') || key.toLowerCase().includes('token') || key.toLowerCase().includes('secret') ? 'password' : 'text'}
                          placeholder={placeholder as string}
                          value={envValues[key] || ''}
                          onChange={(e) => setEnvValues(prev => ({ ...prev, [key]: e.target.value }))}
                          className="flex-1 text-xs bg-[var(--bg-secondary)] border border-[var(--border-color)] rounded px-2 py-1 text-[var(--text-primary)]"
                        />
                      </div>
                    ))}
                  </div>
                )}
                
                {/* Cancel/Install buttons at bottom */}
                <div className="flex gap-2 pt-1">
                  <button
                    onClick={() => setExpandedResult(null)}
                    className="flex-1 px-3 py-1.5 bg-[var(--bg-secondary)] hover:bg-[var(--bg-tertiary)] text-[var(--text-secondary)] text-xs font-medium rounded-lg transition-colors"
                  >
                    Cancel
                  </button>
                  <button
                    onClick={() => handleInstallClick(result, idx)}
                    disabled={installingTool === result.name}
                    className="flex-1 flex items-center justify-center gap-1 px-3 py-1.5 bg-blue-600 hover:bg-blue-500 disabled:opacity-50 text-white text-xs font-medium rounded-lg transition-colors"
                  >
                    {installingTool === result.name ? (
                      <><Loader2 size={12} className="animate-spin" /> Installing...</>
                    ) : (
                      <><Download size={12} /> Install</>
                    )}
                  </button>
                </div>
              </div>
            )}
            
            {/* URL link */}
            {result.url && (
              <a 
                href={result.url} 
                target="_blank" 
                rel="noopener noreferrer"
                className="text-xs text-blue-400 hover:underline"
              >
                View on GitHub →
              </a>
            )}
          </div>
        ))}
      </div>
      
      {hasMore && (
        <button
          onClick={() => setIsExpanded(!isExpanded)}
          className="w-full text-xs text-blue-400 hover:text-blue-300 transition-colors py-1"
        >
          {isExpanded ? (
            <>▲ Show less</>
          ) : (
            <>▼ Show {results.length - INITIAL_COUNT} more</>
          )}
        </button>
      )}
    </div>
  )
}
