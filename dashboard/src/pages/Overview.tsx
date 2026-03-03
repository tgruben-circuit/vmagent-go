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
import type { OverviewData, TimeSeriesPoint } from '../types'
import StatCard from '../components/StatCard'
import SparklineChart from '../components/SparklineChart'

const statusColors: Record<string, string> = {
  running: 'bg-green-500',
  idle: 'bg-blue-500',
  starting: 'bg-yellow-500',
  stopped: 'bg-gray-500',
  error: 'bg-red-500',
}

function SkeletonCard() {
  return (
    <div className="bg-gray-900 rounded-xl border border-gray-800 p-6 animate-pulse">
      <div className="h-4 w-24 bg-gray-800 rounded" />
      <div className="mt-3 h-8 w-20 bg-gray-800 rounded" />
      <div className="mt-2 h-3 w-32 bg-gray-800 rounded" />
    </div>
  )
}

export default function Overview() {
  const {
    data: overview,
    loading: overviewLoading,
    error: overviewError,
  } = usePolling<OverviewData>('/api/v1/overview', 5000)

  const {
    data: tsData,
    loading: tsLoading,
  } = usePolling<TimeSeriesPoint[]>(
    '/api/v1/metrics/timeseries?metric=tasks_submitted&window=5m&bucket=10s',
    10000,
  )

  const utilization =
    overview && overview.resources.total_vcpus > 0
      ? Math.round(
          ((overview.resources.used_vcpus / overview.resources.total_vcpus +
            overview.resources.used_memory_mb / overview.resources.total_memory_mb) /
            2) *
            100,
        )
      : 0

  const agentStatuses = overview?.agents_by_status ?? {}
  const totalAgentsForBar = Object.values(agentStatuses).reduce((a, b) => a + b, 0) || 1

  // Format timestamp for chart axis
  const formatTime = (ts: unknown) => {
    if (typeof ts !== 'string') return String(ts ?? '')
    try {
      const d = new Date(ts)
      return `${d.getMinutes().toString().padStart(2, '0')}:${d.getSeconds().toString().padStart(2, '0')}`
    } catch {
      return ts
    }
  }

  if (overviewError) {
    return (
      <div className="flex flex-col items-center justify-center gap-4 py-20">
        <div className="rounded-full bg-red-500/10 p-4">
          <svg className="h-8 w-8 text-red-400" fill="none" viewBox="0 0 24 24" stroke="currentColor">
            <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M12 9v2m0 4h.01M21 12a9 9 0 11-18 0 9 9 0 0118 0z" />
          </svg>
        </div>
        <p className="text-gray-400">Failed to load overview data</p>
        <p className="text-sm text-gray-600">{overviewError}</p>
      </div>
    )
  }

  return (
    <div className="space-y-6">
      <h1 className="text-2xl font-bold text-white">Cluster Overview</h1>

      {/* Stat cards */}
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
        {overviewLoading ? (
          <>
            <SkeletonCard />
            <SkeletonCard />
            <SkeletonCard />
            <SkeletonCard />
          </>
        ) : (
          <>
            <StatCard
              title="Total Hosts"
              value={overview?.hosts_total ?? 0}
              subtitle={`${overview?.hosts_active ?? 0} active`}
              color="blue"
            />
            <StatCard
              title="Active Agents"
              value={overview?.agents_total ?? 0}
              subtitle={`${Object.keys(agentStatuses).length} statuses`}
              color="green"
            />
            <StatCard
              title="Tasks / min"
              value={overview?.task_rate_per_min ?? 0}
              color="yellow"
            />
            <StatCard
              title="Resource Utilization"
              value={`${utilization}%`}
              subtitle={`${overview?.resources.used_vcpus ?? 0}/${overview?.resources.total_vcpus ?? 0} vCPUs · ${overview?.resources.used_memory_mb ?? 0}/${overview?.resources.total_memory_mb ?? 0} MB`}
              color="purple"
            />
          </>
        )}
      </div>

      {/* Sparkline preview row */}
      {!overviewLoading && tsData && tsData.length > 0 && (
        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
          <div className="bg-gray-900 rounded-xl border border-gray-800 p-4">
            <p className="text-xs text-gray-500 mb-1">Task rate (5m)</p>
            <SparklineChart data={tsData} color="#eab308" height={48} />
          </div>
        </div>
      )}

      {/* Task rate chart */}
      <div className="bg-gray-900 rounded-xl border border-gray-800 p-6">
        <h2 className="text-sm font-medium text-gray-400 mb-4">Task Rate — Last 5 Minutes</h2>
        {tsLoading && !tsData ? (
          <div className="h-48 flex items-center justify-center">
            <div className="h-6 w-6 border-2 border-blue-500 border-t-transparent rounded-full animate-spin" />
          </div>
        ) : tsData && tsData.length > 0 ? (
          <ResponsiveContainer width="100%" height={200}>
            <AreaChart data={tsData} margin={{ top: 4, right: 8, bottom: 0, left: 0 }}>
              <defs>
                <linearGradient id="taskGrad" x1="0" y1="0" x2="0" y2="1">
                  <stop offset="0%" stopColor="#3b82f6" stopOpacity={0.3} />
                  <stop offset="100%" stopColor="#3b82f6" stopOpacity={0} />
                </linearGradient>
              </defs>
              <CartesianGrid strokeDasharray="3 3" stroke="#1f2937" />
              <XAxis
                dataKey="timestamp"
                tickFormatter={formatTime}
                tick={{ fill: '#6b7280', fontSize: 11 }}
                axisLine={false}
                tickLine={false}
              />
              <YAxis
                tick={{ fill: '#6b7280', fontSize: 11 }}
                axisLine={false}
                tickLine={false}
                width={36}
              />
              <Tooltip
                contentStyle={{
                  backgroundColor: '#111827',
                  border: '1px solid #374151',
                  borderRadius: '0.5rem',
                  fontSize: 12,
                }}
                labelFormatter={formatTime}
              />
              <Area
                type="monotone"
                dataKey="value"
                stroke="#3b82f6"
                strokeWidth={2}
                fill="url(#taskGrad)"
                isAnimationActive={false}
              />
            </AreaChart>
          </ResponsiveContainer>
        ) : (
          <p className="text-sm text-gray-600 py-8 text-center">No time-series data available</p>
        )}
      </div>

      {/* Agent status breakdown */}
      <div className="bg-gray-900 rounded-xl border border-gray-800 p-6">
        <h2 className="text-sm font-medium text-gray-400 mb-4">Agent Status Breakdown</h2>
        {overviewLoading ? (
          <div className="h-6 bg-gray-800 rounded-full animate-pulse" />
        ) : Object.keys(agentStatuses).length > 0 ? (
          <>
            {/* Horizontal bar */}
            <div className="flex h-4 w-full overflow-hidden rounded-full">
              {Object.entries(agentStatuses).map(([status, count]) => (
                <div
                  key={status}
                  className={`${statusColors[status] ?? 'bg-gray-600'} transition-all`}
                  style={{ width: `${(count / totalAgentsForBar) * 100}%` }}
                  title={`${status}: ${count}`}
                />
              ))}
            </div>
            {/* Legend */}
            <div className="mt-3 flex flex-wrap gap-4">
              {Object.entries(agentStatuses).map(([status, count]) => (
                <div key={status} className="flex items-center gap-2 text-sm text-gray-400">
                  <span
                    className={`inline-block h-3 w-3 rounded-full ${statusColors[status] ?? 'bg-gray-600'}`}
                  />
                  <span className="capitalize">{status}</span>
                  <span className="text-gray-600">{count}</span>
                </div>
              ))}
            </div>
          </>
        ) : (
          <p className="text-sm text-gray-600">No agent data</p>
        )}
      </div>
    </div>
  )
}
