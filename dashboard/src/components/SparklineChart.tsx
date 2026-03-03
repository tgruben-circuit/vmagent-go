import { AreaChart, Area, ResponsiveContainer } from 'recharts'

interface SparklineChartProps {
  data: { timestamp: string; value: number }[]
  color?: string
  height?: number
}

export default function SparklineChart({
  data,
  color = '#3b82f6',
  height = 64,
}: SparklineChartProps) {
  const gradientId = `spark-${color.replace('#', '')}`

  return (
    <ResponsiveContainer width="100%" height={height}>
      <AreaChart data={data} margin={{ top: 2, right: 0, bottom: 2, left: 0 }}>
        <defs>
          <linearGradient id={gradientId} x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stopColor={color} stopOpacity={0.4} />
            <stop offset="100%" stopColor={color} stopOpacity={0} />
          </linearGradient>
        </defs>
        <Area
          type="monotone"
          dataKey="value"
          stroke={color}
          strokeWidth={1.5}
          fill={`url(#${gradientId})`}
          isAnimationActive={false}
        />
      </AreaChart>
    </ResponsiveContainer>
  )
}
