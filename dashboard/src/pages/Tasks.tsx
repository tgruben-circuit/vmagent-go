import { useMemo } from 'react'
import {
  AreaChart,
  Area,
  XAxis,
  YAxis,
  Tooltip,
  ResponsiveContainer,
  CartesianGrid,
} from 'recharts'
import { usePolling } from '../hooks/usePolling'
import type { TaskEvent, TimeSeriesPoint } from '../types'

/* ── helpers ─────────────────────────────────────────── */

function relativeTime(ts: string): string {
  const diff = Date.now() - new Date(ts).getTime()
  if (diff < 0) return 'just now'
  const sec = Math.floor(diff / 1000)
  if (sec < 60) return `${sec}s ago`
  const min = Math.floor(sec / 60)
  if (min < 60) return `${min}m ago`
  const hr = Math.floor(min / 60)
  if (hr < 24) return `${hr}h ago`
  return `${Math.floor(hr / 24)}d ago`
}

function formatMs(v: number): string {
  return `${Math.round(v)} ms`
}

function truncate(s: string, n = 12): string {
  return s.length > n ? s.slice(0, n) + '…' : s
}

function chartTime(ts: string): string {
  const d = new Date(ts)
  const h = d.getHours().toString().padStart(2, '0')
  const m = d.getMinutes().toString().padStart(2, '0')
  const sec = d.getSeconds().toString().padStart(2, '0')
  return `${h}:${m}:${sec}`
}

/* ── status badge ────────────────────────────────────── */

function StatusText({ status }: { status: string }) {
  const lower = status.toLowerCase()
  let color = 'text-gray-400'
  if (lower === 'success' || lower === 'completed') color = 'text-green-400'
  else if (lower === 'error' || lower === 'failed') color = 'text-red-400'
  else if (lower === 'running' || lower === 'pending') color = 'text-yellow-400'
  return <span className={`font-medium ${color}`}>{status}</span>
}

/* ── sub-components ──────────────────────────────────── */

function ChartCard({
  title,
  children,
}: {
  title: string
  children: React.ReactNode
}) {
  return (
    <div className="bg-gray-900 rounded-xl border border-gray-800 p-6">
      <h3 className="text-sm font-semibold text-gray-300 mb-4">{title}</h3>
      {children}
    </div>
  )
}

interface TSChartProps {
  data: TimeSeriesPoint[]
  color: string
  gradientId: string
  loading: boolean
  error: string | null
}

function TSAreaChart({ data, color, gradientId, loading, error }: TSChartProps) {
  const mapped = useMemo(
    () => data.map((p) => ({ time: chartTime(p.timestamp), value: p.value })),
    [data],
  )

  if (loading && data.length === 0)
    return <p className="text-gray-500 text-sm">Loading…</p>
  if (error && data.length === 0)
    return <p className="text-red-400 text-sm">Error: {error}</p>
  if (data.length === 0)
    return <p className="text-gray-500 text-sm">No data yet</p>

  return (
    <ResponsiveContainer width="100%" height={220}>
      <AreaChart data={mapped}>
        <defs>
          <linearGradient id={gradientId} x1="0" y1="0" x2="0" y2="1">
            <stop offset="5%" stopColor={color} stopOpacity={0.3} />
            <stop offset="95%" stopColor={color} stopOpacity={0} />
          </linearGradient>
        </defs>
        <CartesianGrid strokeDasharray="3 3" stroke="#374151" />
        <XAxis
          dataKey="time"
          tick={{ fill: '#9ca3af', fontSize: 11 }}
          stroke="#4b5563"
        />
        <YAxis
          tick={{ fill: '#9ca3af', fontSize: 11 }}
          stroke="#4b5563"
        />
        <Tooltip
          contentStyle={{
            backgroundColor: '#1f2937',
            border: '1px solid #374151',
            borderRadius: '0.5rem',
            color: '#e5e7eb',
            fontSize: 12,
          }}
        />
        <Area
          type="monotone"
          dataKey="value"
          stroke={color}
          strokeWidth={2}
          fill={`url(#${gradientId})`}
        />
      </AreaChart>
    </ResponsiveContainer>
  )
}

/* ── main page ───────────────────────────────────────── */

export default function Tasks() {
  const {
    data: recentTasks,
    loading: tasksLoading,
    error: tasksError,
  } = usePolling<TaskEvent[]>('/api/v1/tasks/recent', 5_000)

  const {
    data: durationSeries,
    loading: durLoading,
    error: durError,
  } = usePolling<TimeSeriesPoint[]>(
    '/api/v1/metrics/timeseries?metric=task_duration_ms&window=5m&bucket=10s',
    10_000,
  )

  const {
    data: rateSeries,
    loading: rateLoading,
    error: rateError,
  } = usePolling<TimeSeriesPoint[]>(
    '/api/v1/metrics/timeseries?metric=tasks_submitted&window=5m&bucket=10s',
    10_000,
  )

  return (
    <div className="space-y-6">
      {/* title */}
      <h2 className="text-2xl font-bold text-white">Task Activity</h2>

      {/* charts */}
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-6">
        <ChartCard title="Task Duration (ms)">
          <TSAreaChart
            data={durationSeries ?? []}
            color="#3b82f6"
            gradientId="gradDuration"
            loading={durLoading}
            error={durError}
          />
        </ChartCard>

        <ChartCard title="Tasks Submitted (rate)">
          <TSAreaChart
            data={rateSeries ?? []}
            color="#22c55e"
            gradientId="gradRate"
            loading={rateLoading}
            error={rateError}
          />
        </ChartCard>
      </div>

      {/* recent tasks table */}
      <div className="bg-gray-900 rounded-xl border border-gray-800 overflow-hidden">
        <div className="px-6 py-4 border-b border-gray-800">
          <h3 className="text-sm font-semibold text-gray-300">Recent Tasks</h3>
        </div>

        {tasksLoading && !recentTasks && (
          <p className="px-6 py-8 text-gray-500 text-sm">Loading…</p>
        )}

        {tasksError && !recentTasks && (
          <p className="px-6 py-8 text-red-400 text-sm">Error: {tasksError}</p>
        )}

        {recentTasks && recentTasks.length === 0 && (
          <p className="px-6 py-8 text-gray-500 text-sm">No recent tasks</p>
        )}

        {recentTasks && recentTasks.length > 0 && (
          <table className="w-full text-sm text-left">
            <thead>
              <tr className="bg-gray-800/50 text-xs uppercase text-gray-400">
                <th className="px-6 py-3 font-medium">Time</th>
                <th className="px-6 py-3 font-medium">Agent ID</th>
                <th className="px-6 py-3 font-medium">Status</th>
                <th className="px-6 py-3 font-medium text-right">Duration</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-gray-800">
              {recentTasks.map((t) => (
                <tr key={t.id} className="hover:bg-gray-800/30 transition-colors">
                  <td className="px-6 py-3 text-gray-400 whitespace-nowrap">
                    {relativeTime(t.timestamp)}
                  </td>
                  <td className="px-6 py-3 text-gray-300 font-mono text-xs">
                    {truncate(t.agent_id)}
                  </td>
                  <td className="px-6 py-3">
                    <StatusText status={t.details?.status ?? t.type} />
                  </td>
                  <td className="px-6 py-3 text-gray-300 text-right font-mono text-xs">
                    {t.details?.duration_ms != null
                      ? formatMs(t.details.duration_ms)
                      : '—'}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </div>
  )
}
