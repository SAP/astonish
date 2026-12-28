import { useState } from 'react'
import InheritedPlatformPlugins from './InheritedPlatformPlugins'
import MarketplacesAdmin from './MarketplacesAdmin'
import PluginCatalogAdmin from './PluginCatalogAdmin'

/**
 * Settings ▸ Organization ▸ Plugins: org marketplaces and plugins, plus the
 * platform plugins this organization inherits. Never shows platform controls.
 */
export default function OrgPluginsAdmin() {
  const [refreshKey, setRefreshKey] = useState(0)
  const bump = () => setRefreshKey(k => k + 1)
  return (
    <div className="h-full overflow-y-auto">
      <div className="mx-auto max-w-5xl space-y-10 p-6">
        <section className="space-y-3" aria-label="Organization marketplaces">
          <h2 className="text-lg font-medium text-foreground">Organization marketplaces</h2>
          <MarketplacesAdmin scope="org" onChanged={bump} />
        </section>
        <section className="space-y-3" aria-label="Organization plugins">
          <h2 className="text-lg font-medium text-foreground">Organization plugins</h2>
          <PluginCatalogAdmin scope="org" refreshKey={refreshKey} />
        </section>
        <section className="space-y-3" aria-label="Inherited from platform">
          <div className="space-y-1">
            <h2 className="text-lg font-medium text-foreground">Inherited from platform</h2>
            <p className="text-sm text-muted-foreground">Platform plugins offered to this organization. Hide any you don’t want members to see.</p>
          </div>
          <InheritedPlatformPlugins />
        </section>
      </div>
    </div>
  )
}
