interface ResourceBarProps {
  used: number
  total: number
  label?: string
  color?: 'blue' | 'green' | 'yellow' | 'red'
}

function autoColor(pct: number): 'blue' | 'yellow' | 'red' {
  if (pct < 60) return 'blue'
  if (pct < 80) return 'yellow'
  return 'red'
}

const fills: Record<string, string> = {
  blue: 'bg-blue-500',
  green: 'bg-green-500',
  yellow: 'bg-yellow-500',
  red: 'bg-red-500',
}

export function ResourceBar({ used, total, label, color }: ResourceBarProps) {
  const pct = total > 0 ? Math.min((used / total) * 100, 100) : 0
  const c = color ?? autoColor(pct)

  return (
    <div className="min-w-[120px]">
      {label && <span className="text-xs text-gray-400 mb-1 block">{label}</span>}
      <div className="bg-gray-700 rounded-full h-2">
        <div
          className={`${fills[c]} rounded-full h-2 transition-all`}
          style={{ width: `${pct}%` }}
        />
      </div>
      <span className="text-xs text-gray-400">
        {used} / {total}
      </span>
    </div>
  )
}
