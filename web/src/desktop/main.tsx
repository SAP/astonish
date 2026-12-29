import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import '../index.css'
import DesktopApp from './DesktopApp'
import UpdateDialog from './UpdateDialog'
import { applyBrandTheme } from '../themes/brandTheme'

// Apply the brand pack before first paint so CSS vars match the stored theme.
applyBrandTheme()

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <DesktopApp />
    <UpdateDialog />
  </StrictMode>,
)
