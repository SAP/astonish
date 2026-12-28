import { cn } from '@/lib/utils'

const HEX_COLOR = /^#[0-9a-fA-F]{6}$/
const IMAGE_DATA_URI = /^data:image\/(png|jpeg|webp);base64,/

interface PluginIconProps {
  name: string
  iconDataUri?: string
  brandColor?: string
  size?: number
  className?: string
}

/** A plugin's logo tile, or a monogram on its brand colour when there is no logo. */
export default function PluginIcon({ name, iconDataUri, brandColor, size = 40, className }: PluginIconProps) {
  const dims = { width: size, height: size }
  if (iconDataUri && IMAGE_DATA_URI.test(iconDataUri)) {
    return (
      <img
        src={iconDataUri}
        alt=""
        aria-hidden="true"
        style={dims}
        className={cn('shrink-0 rounded-lg border border-border bg-background object-contain', className)}
      />
    )
  }
  const branded = brandColor !== undefined && HEX_COLOR.test(brandColor)
  const letter = (name.trim()[0] ?? '?').toUpperCase()
  return (
    <div
      aria-hidden="true"
      data-testid="plugin-monogram"
      style={branded ? { ...dims, backgroundColor: brandColor } : dims}
      className={cn(
        'flex shrink-0 items-center justify-center rounded-lg font-semibold',
        branded ? 'text-primary-foreground' : 'bg-muted text-muted-foreground',
        className,
      )}
    >
      <span style={{ fontSize: Math.round(size * 0.45) }}>{letter}</span>
    </div>
  )
}
