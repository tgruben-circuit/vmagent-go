interface StatCardProps {
  title: string
  value: string | number
  subtitle?: string
  trend?: 'up' | 'down' | 'flat'
  color?: 'blue' | 'green' | 'yellow' | 'red' | 'purple'
}

const borderColors: Record<string, string> = {
  blue: 'border-t-blue-500',
  green: 'border-t-green-500',
  yellow: 'border-t-yellow-500',
  red: 'border-t-red-500',
  purple: 'border-t-purple-500',
}

const trendIcons: Record<string, string> = {
  up: '↑',
  down: '↓',
  flat: '→',
}

const trendColors: Record<string, string> = {
  up: 'text-green-400',
  down: 'text-red-400',
  flat: 'text-gray-400',
}

export default function StatCard({ title, value, subtitle, trend, color = 'blue' }: StatCardProps) {
  return (
    <div
      className={`bg-gray-900 rounded-xl border border-gray-800 border-t-2 ${borderColors[color]} p-6`}
    >
      <p className="text-sm text-gray-400">{title}</p>
      <div className="mt-2 flex items-baseline gap-2">
        <span className="text-3xl font-bold text-white">{value}</span>
        {trend && (
          <span className={`text-sm font-medium ${trendColors[trend]}`}>
            {trendIcons[trend]}
          </span>
        )}
      </div>
      {subtitle && <p className="mt-1 text-xs text-gray-500">{subtitle}</p>}
    </div>
  )
}
