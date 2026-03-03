import { useState, useMemo } from 'react'
import { usePolling } from '../hooks/usePolling'
import { StatusBadge } from '../components/StatusBadge'
import type { AgentData } from '../types'

const STATUSES = ['All', 'Running', 'Idle', 'Suspended', 'Unhealthy'] as const

type SortKey = 'agent_id' | 'customer_id' | 'status' | 'host_id' | 'last_seen' | 'idle_since' | 'created_at'
type SortDir = 'asc' | 'desc'

function relativeTime(iso: string | null): string {
  if (!iso) return '—'
  const diff = Date.now() - new Date(iso).getTime()
  if (diff < 0) return 'just now'
  const secs = Math.floor(diff / 1000)
  if (secs < 60) return `${secs}s ago`
  const mins = Math.floor(secs / 60)
  if (mins < 60) return `${mins}m ago`
  const hrs = Math.floor(mins / 60)
  if (hrs < 24) return `${hrs}h ago`
  const days = Math.floor(hrs / 24)
  return `${days}d ago`
}

function formatDate(iso: string): string {
  return new Date(iso).toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' })
}

function truncateId(id: string): string {
  return id.length > 8 ? id.slice(0, 8) + '…' : id
}

export default function Agents() {
  const { data, loading, error } = usePolling<AgentData[]>('/api/v1/agents', 5000)
  const [filter, setFilter] = useState<string>('All')
  const [search, setSearch] = useState('')
  const [sortKey, setSortKey] = useState<SortKey>('status')
  const [sortDir, setSortDir] = useState<SortDir>('asc')

  const toggleSort = (key: SortKey) => {
    if (sortKey === key) {
      setSortDir(d => (d === 'asc' ? 'desc' : 'asc'))
    } else {
      setSortKey(key)
      setSortDir('asc')
    }
  }

  const sortIndicator = (key: SortKey) =>
    sortKey === key ? (sortDir === 'asc' ? ' ↑' : ' ↓') : ''

  const agents = useMemo(() => {
    if (!data) return []
    let list = [...data]

    // status filter
    if (filter !== 'All') {
      list = list.filter(a => a.status.toLowerCase() === filter.toLowerCase())
    }

    // search
    if (search) {
      const q = search.toLowerCase()
      list = list.filter(a => a.customer_id.toLowerCase().includes(q))
    }

    // sort
    list.sort((a, b) => {
      let av: string | number = ''
      let bv: string | number = ''
      switch (sortKey) {
        case 'agent_id':    av = a.agent_id; bv = b.agent_id; break
        case 'customer_id': av = a.customer_id; bv = b.customer_id; break
        case 'status':      av = a.status; bv = b.status; break
        case 'host_id':     av = a.host_id; bv = b.host_id; break
        case 'last_seen':   av = a.last_seen; bv = b.last_seen; break
        case 'idle_since':  av = a.idle_since ?? ''; bv = b.idle_since ?? ''; break
        case 'created_at':  av = a.created_at; bv = b.created_at; break
      }
      if (av < bv) return sortDir === 'asc' ? -1 : 1
      if (av > bv) return sortDir === 'asc' ? 1 : -1
      // secondary sort: last_seen desc
      if (sortKey !== 'last_seen') {
        if (a.last_seen > b.last_seen) return -1
        if (a.last_seen < b.last_seen) return 1
      }
      return 0
    })

    return list
  }, [data, filter, search, sortKey, sortDir])

  if (loading && !data) {
    return (
      <div className="flex items-center justify-center h-64">
        <div className="animate-spin rounded-full h-8 w-8 border-b-2 border-blue-500" />
      </div>
    )
  }

  if (error && !data) {
    return (
      <div className="bg-red-500/10 border border-red-500/30 rounded-xl p-6 text-center">
        <p className="text-red-400 font-medium">Failed to load agents</p>
        <p className="text-red-400/70 text-sm mt-1">{error}</p>
      </div>
    )
  }

  const columns: { key: SortKey; label: string }[] = [
    { key: 'agent_id', label: 'Agent ID' },
    { key: 'customer_id', label: 'Customer ID' },
    { key: 'status', label: 'Status' },
    { key: 'host_id', label: 'Host ID' },
    { key: 'last_seen', label: 'Last Seen' },
    { key: 'idle_since', label: 'Idle Since' },
    { key: 'created_at', label: 'Created At' },
  ]

  return (
    <div className="space-y-6">
      {/* Header */}
      <div className="flex items-center justify-between">
        <div>
          <h1 className="text-2xl font-bold text-white">Agents</h1>
          <p className="text-sm text-gray-400 mt-1">
            {agents.length} agent{agents.length !== 1 ? 's' : ''}
            {filter !== 'All' && ` (${filter.toLowerCase()})`}
          </p>
        </div>
      </div>

      {/* Filters row */}
      <div className="flex flex-col sm:flex-row gap-4 items-start sm:items-center">
        {/* Status tabs */}
        <div className="flex gap-2">
          {STATUSES.map(s => (
            <button
              key={s}
              onClick={() => setFilter(s)}
              className={`px-3 py-1.5 rounded-lg text-sm transition-colors ${
                filter === s
                  ? 'bg-blue-600/20 text-blue-400 border border-blue-500/30'
                  : 'text-gray-400 hover:text-gray-200 hover:bg-gray-800'
              }`}
            >
              {s}
            </button>
          ))}
        </div>

        {/* Search */}
        <input
          type="text"
          placeholder="Search by customer ID…"
          value={search}
          onChange={e => setSearch(e.target.value)}
          className="bg-gray-800 border border-gray-700 rounded-lg px-4 py-2 text-sm text-white placeholder-gray-500 focus:border-blue-500 focus:outline-none w-full sm:w-64"
        />
      </div>

      {/* Table */}
      <div className="bg-gray-900 rounded-xl border border-gray-800 overflow-x-auto">
        <table className="w-full text-left">
          <thead>
            <tr className="bg-gray-800/50">
              {columns.map(col => (
                <th
                  key={col.key}
                  onClick={() => toggleSort(col.key)}
                  className="px-4 py-3 text-xs uppercase text-gray-400 font-medium cursor-pointer select-none hover:text-gray-200 whitespace-nowrap"
                >
                  {col.label}{sortIndicator(col.key)}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {agents.length === 0 ? (
              <tr>
                <td colSpan={columns.length} className="px-4 py-8 text-center text-gray-500">
                  No agents found
                </td>
              </tr>
            ) : (
              agents.map(agent => (
                <tr
                  key={agent.agent_id}
                  className="border-b border-gray-800 hover:bg-gray-800/30 transition-colors"
                >
                  <td className="px-4 py-3 text-sm text-white font-mono" title={agent.agent_id}>
                    {truncateId(agent.agent_id)}
                  </td>
                  <td className="px-4 py-3 text-sm text-gray-300">{agent.customer_id}</td>
                  <td className="px-4 py-3">
                    <StatusBadge status={agent.status} />
                  </td>
                  <td className="px-4 py-3 text-sm text-gray-300 font-mono">{agent.host_id}</td>
                  <td className="px-4 py-3 text-sm text-gray-300 whitespace-nowrap">
                    {relativeTime(agent.last_seen)}
                  </td>
                  <td className="px-4 py-3 text-sm text-gray-300 whitespace-nowrap">
                    {relativeTime(agent.idle_since)}
                  </td>
                  <td className="px-4 py-3 text-sm text-gray-300 whitespace-nowrap">
                    {formatDate(agent.created_at)}
                  </td>
                </tr>
              ))
            )}
          </tbody>
        </table>
      </div>
    </div>
  )
}
