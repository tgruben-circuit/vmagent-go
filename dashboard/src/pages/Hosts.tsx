import { useState, useMemo } from 'react'
import { usePolling } from '../hooks/usePolling'
import type { HostData } from '../types'
import { ResourceBar } from '../components/ResourceBar'
import { StatusBadge } from '../components/StatusBadge'

function relativeTime(iso: string): string {
  const diff = Math.max(0, Math.floor((Date.now() - new Date(iso).getTime()) / 1000))
  if (diff < 60) return `${diff}s ago`
  if (diff < 3600) return `${Math.floor(diff / 60)}m ago`
  return `${Math.floor(diff / 3600)}h ago`
}

function utilization(h: HostData): number {
  const memPct = h.total_memory_mb > 0 ? h.used_memory_mb / h.total_memory_mb : 0
  const cpuPct = h.total_vcpus > 0 ? h.used_vcpus / h.total_vcpus : 0
  return (memPct + cpuPct) / 2
}

type SortKey = 'host_id' | 'status' | 'memory' | 'vcpus' | 'running_vms' | 'last_heartbeat' | 'utilization'
type SortDir = 'asc' | 'desc'

const columns: { key: SortKey; label: string }[] = [
  { key: 'host_id', label: 'Host ID' },
  { key: 'status', label: 'Status' },
  { key: 'memory', label: 'Memory' },
  { key: 'vcpus', label: 'vCPUs' },
  { key: 'running_vms', label: 'Running VMs' },
  { key: 'last_heartbeat', label: 'Last Heartbeat' },
]

export default function Hosts() {
  const { data, loading, error } = usePolling<HostData[]>('/api/v1/hosts', 5000)
  const [sortKey, setSortKey] = useState<SortKey>('utilization')
  const [sortDir, setSortDir] = useState<SortDir>('desc')

  const sorted = useMemo(() => {
    if (!data) return []
    return [...data].sort((a, b) => {
      let cmp = 0
      switch (sortKey) {
        case 'host_id':
          cmp = a.host_id.localeCompare(b.host_id)
          break
        case 'status':
          cmp = a.status.localeCompare(b.status)
          break
        case 'memory':
          cmp = (a.total_memory_mb > 0 ? a.used_memory_mb / a.total_memory_mb : 0) -
                (b.total_memory_mb > 0 ? b.used_memory_mb / b.total_memory_mb : 0)
          break
        case 'vcpus':
          cmp = (a.total_vcpus > 0 ? a.used_vcpus / a.total_vcpus : 0) -
                (b.total_vcpus > 0 ? b.used_vcpus / b.total_vcpus : 0)
          break
        case 'running_vms':
          cmp = a.running_vms.length - b.running_vms.length
          break
        case 'last_heartbeat':
          cmp = new Date(a.last_heartbeat).getTime() - new Date(b.last_heartbeat).getTime()
          break
        case 'utilization':
        default:
          cmp = utilization(a) - utilization(b)
          break
      }
      return sortDir === 'asc' ? cmp : -cmp
    })
  }, [data, sortKey, sortDir])

  function handleSort(key: SortKey) {
    if (sortKey === key) {
      setSortDir(d => (d === 'asc' ? 'desc' : 'asc'))
    } else {
      setSortKey(key)
      setSortDir('desc')
    }
  }

  const arrow = (key: SortKey) =>
    sortKey === key ? (sortDir === 'asc' ? ' ▲' : ' ▼') : ''

  if (loading && !data) {
    return <p className="text-gray-400">Loading hosts…</p>
  }

  if (error && !data) {
    return <p className="text-red-400">Error: {error}</p>
  }

  return (
    <div>
      <h2 className="text-2xl font-bold text-white mb-4">Hosts</h2>
      {error && <p className="text-yellow-400 text-sm mb-2">Refresh error: {error}</p>}
      <div className="bg-gray-900 rounded-xl border border-gray-800 overflow-hidden">
        <table className="w-full text-left text-sm text-gray-300">
          <thead>
            <tr className="bg-gray-800/50 text-xs uppercase text-gray-400">
              {columns.map(col => (
                <th
                  key={col.key}
                  className="px-4 py-3 cursor-pointer select-none whitespace-nowrap"
                  onClick={() => handleSort(col.key)}
                >
                  {col.label}{arrow(col.key)}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {sorted.map(host => (
              <tr
                key={host.host_id}
                className="border-b border-gray-800 hover:bg-gray-800/30"
              >
                <td className="px-4 py-3 font-mono text-white">{host.host_id}</td>
                <td className="px-4 py-3">
                  <StatusBadge status={host.status} />
                </td>
                <td className="px-4 py-3">
                  <ResourceBar used={host.used_memory_mb} total={host.total_memory_mb} />
                </td>
                <td className="px-4 py-3">
                  <ResourceBar used={host.used_vcpus} total={host.total_vcpus} />
                </td>
                <td className="px-4 py-3">{host.running_vms.length}</td>
                <td className="px-4 py-3 text-gray-400">{relativeTime(host.last_heartbeat)}</td>
              </tr>
            ))}
            {sorted.length === 0 && (
              <tr>
                <td colSpan={6} className="px-4 py-8 text-center text-gray-500">
                  No hosts found
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </div>
    </div>
  )
}
