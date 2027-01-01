import { useCallback, useState } from 'react'

import {
  CodeView, cloudSelectionFromPath, parseCloudSelection, type CloudSelection, type CodeViewId,
} from './cloudSelection'

// The Code tab's Local/Cloud choice and Cloud selection last for the window
// (sessionStorage); the collapsed groups are remembered (localStorage).
const VIEW_KEY = 'astonish-desktop-code-view'
const CLOUD_SEL_KEY = 'astonish-desktop-cloud-selection'
const COLLAPSED_KEY = 'astonish-desktop-code-collapsed'

function read(storage: () => Storage, key: string): string | null {
  try { return storage().getItem(key) } catch { return null }
}
function write(storage: () => Storage, key: string, value: string): void {
  try { storage().setItem(key, value) } catch { /* storage unavailable */ }
}
const session = () => window.sessionStorage
const local = () => window.localStorage

export interface CodeGroupsCollapsed { local: boolean; cloud: boolean }

export interface CloudSelectionState {
  codeView: CodeViewId
  cloudSel: CloudSelection | null
  /** Shows a Cloud page in the main area. */
  selectCloud: (sel: CloudSelection) => void
  /** Shows the Local half (a repository or session was chosen). */
  showLocal: () => void
  /** CodeCloudMain's onNavigate: a web Code route opens in the Cloud area; other routes are ignored. */
  navigateCloud: (path: string) => void
  collapsed: CodeGroupsCollapsed
  toggleGroup: (group: keyof CodeGroupsCollapsed) => void
}

/** The desktop Code tab's Cloud selection and group state. */
export default function useCloudSelection(): CloudSelectionState {
  const [codeView, setCodeView] = useState<CodeViewId>(() => (read(session, VIEW_KEY) === CodeView.Cloud ? CodeView.Cloud : CodeView.Local))
  const [cloudSel, setCloudSel] = useState<CloudSelection | null>(() => parseCloudSelection(read(session, CLOUD_SEL_KEY)))
  const [collapsed, setCollapsed] = useState<CodeGroupsCollapsed>(() => {
    try {
      const v = JSON.parse(read(local, COLLAPSED_KEY) ?? '{}') as Partial<CodeGroupsCollapsed>
      return { local: v.local === true, cloud: v.cloud === true }
    } catch {
      return { local: false, cloud: false }
    }
  })

  const setView = useCallback((v: CodeViewId) => { setCodeView(v); write(session, VIEW_KEY, v) }, [])
  const selectCloud = useCallback((sel: CloudSelection) => {
    setCloudSel(sel)
    write(session, CLOUD_SEL_KEY, JSON.stringify(sel))
    setView(CodeView.Cloud)
  }, [setView])
  const showLocal = useCallback(() => setView(CodeView.Local), [setView])
  const navigateCloud = useCallback((path: string) => {
    const sel = cloudSelectionFromPath(path)
    if (sel) selectCloud(sel)
  }, [selectCloud])
  const toggleGroup = useCallback((group: keyof CodeGroupsCollapsed) => {
    setCollapsed(prev => {
      const next = { ...prev, [group]: !prev[group] }
      write(local, COLLAPSED_KEY, JSON.stringify(next))
      return next
    })
  }, [])

  return { codeView, cloudSel, selectCloud, showLocal, navigateCloud, collapsed, toggleGroup }
}
