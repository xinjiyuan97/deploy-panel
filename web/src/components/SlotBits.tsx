import { Circle } from 'lucide-react'

import type { SlotView } from '@/lib/api'

import { Badge, cn, type BadgeTone } from './ui'

/**
 * The colour language used everywhere slots appear: blue = stable slot's tint,
 * amber = canary. Deliberately not "green = good": both slots are running, and
 * the interesting question is which one is taking traffic.
 */
export const SLOT_COLORS = {
  blue: { bar: 'bg-cc-accent', text: 'text-cc-accent', dot: 'text-cc-accent' },
  green: { bar: 'bg-cc-success', text: 'text-cc-success', dot: 'text-cc-success' },
} as const

export function unitTone(slot: SlotView): BadgeTone {
  if (slot.unit.active_state === 'active') return 'success'
  if (slot.unit.active_state === 'failed') return 'danger'
  if (slot.unit.active_state === 'activating') return 'warning'
  return 'neutral'
}

export function unitLabel(slot: SlotView): string {
  const { active_state: state, sub_state: sub } = slot.unit
  if (!state) return '未知'
  if (state === 'active' && sub === 'running') return '运行中'
  if (state === 'failed') return '失败'
  if (state === 'activating') return '启动中'
  if (state === 'inactive') return '未运行'
  return `${state}/${sub}`
}

export function SlotBadge({ slot }: { slot: SlotView }) {
  return (
    <div className="flex items-center gap-1.5 rounded-cc-sm bg-cc-subtle px-2 py-1 text-xs">
      <Circle
        size={8}
        className={cn('fill-current', SLOT_COLORS[slot.slot].dot)}
        strokeWidth={0}
      />
      <span className="font-medium text-cc-fg">{slot.slot}</span>
      <span className="font-mono text-cc-faint">:{slot.port}</span>
      {slot.release && <span className="text-cc-muted">{slot.release.version}</span>}
      <Badge tone={unitTone(slot)}>{unitLabel(slot)}</Badge>
      {slot.is_active && <Badge tone="accent">稳定</Badge>}
    </div>
  )
}

/**
 * The traffic split, drawn to scale.
 *
 * A number ("canary 20%") is easy to misread at a glance; a bar makes "almost
 * everything is on the new version" and "a trickle is on the new version"
 * different shapes rather than different digits.
 */
export function WeightBar({
  stableSlot,
  canaryWeight,
  stableVersion,
  canaryVersion,
}: {
  stableSlot: 'blue' | 'green'
  canaryWeight: number
  stableVersion?: string
  canaryVersion?: string
}) {
  const canarySlot = stableSlot === 'blue' ? 'green' : 'blue'
  const stableWeight = 100 - canaryWeight

  return (
    <div>
      <div className="flex h-2 overflow-hidden rounded-full bg-cc-sunken">
        <div
          className={cn('transition-all duration-300', SLOT_COLORS[stableSlot].bar)}
          style={{ width: `${stableWeight}%` }}
        />
        <div
          className={cn('transition-all duration-300', SLOT_COLORS[canarySlot].bar)}
          style={{ width: `${canaryWeight}%` }}
        />
      </div>
      <div className="mt-1.5 flex flex-wrap items-center justify-between gap-2 text-[11px]">
        <span className={SLOT_COLORS[stableSlot].text}>
          稳定 {stableSlot} · {stableWeight}%
          {stableVersion && <span className="ml-1 text-cc-faint">{stableVersion}</span>}
        </span>
        <span className={canaryWeight > 0 ? SLOT_COLORS[canarySlot].text : 'text-cc-faint'}>
          灰度 {canarySlot} · {canaryWeight}%
          {canaryVersion && <span className="ml-1 text-cc-faint">{canaryVersion}</span>}
        </span>
      </div>
    </div>
  )
}
