import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import '../index.css'
import DesktopApp from './DesktopApp'
import UpdateDialog from './UpdateDialog'
import { applyBrandTheme } from '../themes/brandTheme'
import { installDesktopStudio } from './studioRouter'

// Apply the brand pack before first paint so CSS vars match the stored theme.
applyBrandTheme()
// Studio chat's API calls and file saves go through the local engine.
installDesktopStudio()

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <DesktopApp />
    <UpdateDialog />
  </StrictMode>,
)
