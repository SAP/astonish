import { useState } from 'react'
import MarketplacesAdmin from './MarketplacesAdmin'
import PluginCatalogAdmin from './PluginCatalogAdmin'

/** Settings ▸ Platform ▸ Plugins: platform marketplaces and plugin availability (superadmin). */
export default function PlatformPluginsAdmin() {
  const [refreshKey, setRefreshKey] = useState(0)
  const bump = () => setRefreshKey(k => k + 1)
  return (
    <div className="h-full overflow-y-auto">
      <div className="mx-auto max-w-5xl space-y-6 p-6">
        <div className="space-y-1">
          <h2 className="text-lg font-medium text-foreground">Plugins</h2>
          <p className="text-sm text-muted-foreground">Marketplaces and plugins offered to every organization.</p>
        </div>
        <MarketplacesAdmin scope="platform" onChanged={bump} />
        <PluginCatalogAdmin scope="platform" refreshKey={refreshKey} />
      </div>
    </div>
  )
}
