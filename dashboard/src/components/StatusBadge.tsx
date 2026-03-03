interface StatusBadgeProps {
  status: string
}

const colorMap: Record<string, string> = {
  active: 'bg-green-500/20 text-green-400',
  running: 'bg-green-500/20 text-green-400',
  draining: 'bg-yellow-500/20 text-yellow-400',
  offline: 'bg-red-500/20 text-red-400',
  unhealthy: 'bg-red-500/20 text-red-400',
  idle: 'bg-blue-500/20 text-blue-400',
  starting: 'bg-blue-500/20 text-blue-400',
  suspended: 'bg-gray-500/20 text-gray-400',
  migrating: 'bg-purple-500/20 text-purple-400',
}

const fallback = 'bg-gray-500/20 text-gray-400'

export function StatusBadge({ status }: StatusBadgeProps) {
  const classes = colorMap[status.toLowerCase()] ?? fallback
  return (
    <span className={`rounded-full px-2.5 py-0.5 text-xs font-medium ${classes}`}>
      {status}
    </span>
  )
}
