import { Circle, ImageIcon, Minus, MousePointer2, Square, Type } from 'lucide-react'

export const SHAPE_TOOLS = [
  { id: 'select', icon: MousePointer2, label: 'Select' },
  { id: 'text', icon: Type, label: 'Text' },
  { id: 'rect', icon: Square, label: 'Rectangle' },
  { id: 'circle', icon: Circle, label: 'Circle' },
  { id: 'line', icon: Minus, label: 'Line' },
  { id: 'image', icon: ImageIcon, label: 'Image' },
] as const

export type ShapeToolId = (typeof SHAPE_TOOLS)[number]['id']

export const SHAPE_DEFAULTS: Record<string, { tag: string; w: number; h: number; defaults: Record<string, string> }> = {
  rect: { tag: 'ast-shape', w: 300, h: 200, defaults: { kind: 'rect', fill: '#4F46E5', geom: 'rect' } },
  circle: { tag: 'ast-shape', w: 200, h: 200, defaults: { kind: 'ellipse', fill: '#4F46E5', geom: 'ellipse' } },
  line: { tag: 'ast-shape', w: 300, h: 2, defaults: { kind: 'line', line: '#000000', 'line-width': '2', geom: 'line' } },
  text: { tag: 'ast-text', w: 400, h: 60, defaults: { size: '32', weight: '400', align: 'left' } },
}
