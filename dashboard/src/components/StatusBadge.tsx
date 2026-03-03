const colorMap: Record<string, string> = {
  running: 'bg-green-500/20 text-green-400 border border-green-500/30',
  active: 'bg-green-500/20 text-green-400 border border-green-500/30',
  idle: 'bg-blue-500/20 text-blue-400 border border-blue-500/30',
  starting: 'bg-blue-500/20 text-blue-400 border border-blue-500/30',
  suspended: 'bg-gray-500/20 text-gray-400 border border-gray-500/30',
  migrating: 'bg-purple-500/20 text-purple-400 border border-purple-500/30',
  unhealthy: 'bg-red-500/20 text-red-400 border border-red-500/30',
  offline: 'bg-red-500/20 text-red-400 border border-red-500/30',
  draining: 'bg-yellow-500/20 text-yellow-400 border border-yellow-500/30',
}

const fallback = 'bg-gray-500/20 text-gray-400 border border-gray-500/30'

export function StatusBadge({ status }: { status: string }) {
  const cls = colorMap[status.toLowerCase()] ?? fallback
  return (
    <span className={`rounded-full px-2.5 py-0.5 text-xs font-medium ${cls}`}>
      {status}
    </span>
  )
}
