// Dev-only fixture entry: see ThemeGallery.tsx.
import { createRoot } from 'react-dom/client'

import Gallery from './ThemeGallery'

createRoot(document.getElementById('root')!).render(<Gallery />)
