import { usePolling } from '../hooks/usePolling'
import type { MigrationEvent } from '../types'

const BADGE_STYLES: Record<string, string> = {
  migrate:
    'bg-purple-500/20 text-purple-400 border border-purple-500/30',
  suspend:
    'bg-yellow-500/20 text-yellow-400 border border-yellow-500/30',
  drain:
    'bg-red-500/20 text-red-400 border border-red-500/30',
}

const DOT_COLORS: Record<string, string> = {
  migrate: 'bg-purple-500',
  suspend: 'bg-yellow-500',
  drain: 'bg-red-500',
}

function relativeTime(ts: string): string {
  const diff = Date.now() - new Date(ts).getTime()
  const seconds = Math.floor(diff / 1000)
  if (seconds < 60) return `${seconds}s ago`
  const minutes = Math.floor(seconds / 60)
  if (minutes < 60) return `${minutes}m ago`
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return `${hours}h ago`
  const days = Math.floor(hours / 24)
  return `${days}d ago`
}

function EventCard({ event }: { event: MigrationEvent }) {
  const badge = BADGE_STYLES[event.type] ?? 'bg-gray-500/20 text-gray-400 border border-gray-500/30'
  const dot = DOT_COLORS[event.type] ?? 'bg-gray-500'
  const d = event.details ?? {}

  return (
    <div className="relative pl-8 pb-3">
      {/* timeline line */}
      <div className="absolute left-[7px] top-4 bottom-0 w-px bg-gray-800" />
      {/* timeline dot */}
      <div
        className={`absolute left-0 top-[18px] h-[15px] w-[15px] rounded-full ring-4 ring-gray-950 ${dot}`}
      />

      <div className="bg-gray-900 rounded-xl border border-gray-800 p-4 mb-3">
        <div className="flex flex-wrap items-center gap-3 mb-2">
          <span
            className={`rounded-full px-2.5 py-0.5 text-xs font-medium ${badge}`}
          >
            {event.type}
          </span>
          <span
            className="text-sm text-gray-400"
            title={new Date(event.timestamp).toLocaleString()}
          >
            {relativeTime(event.timestamp)}
          </span>
          <span className="text-xs text-gray-500">
            {new Date(event.timestamp).toLocaleString()}
          </span>
        </div>

        <div className="text-sm text-gray-300 space-y-1">
          <p>
            <span className="text-gray-500">Agent:</span>{' '}
            <span className="font-mono">{event.agent_id.slice(0, 8)}</span>
          </p>
          {d.source_host && (
            <p>
              <span className="text-gray-500">Source:</span>{' '}
              <span className="font-mono">{d.source_host}</span>
            </p>
          )}
          {d.target_host && (
            <p>
              <span className="text-gray-500">Target:</span>{' '}
              <span className="font-mono">{d.target_host}</span>
            </p>
          )}
          {d.duration && (
            <p>
              <span className="text-gray-500">Duration:</span> {d.duration}
            </p>
          )}
          {d.status && (
            <p>
              <span className="text-gray-500">Status:</span> {d.status}
            </p>
          )}
        </div>
      </div>
    </div>
  )
}

export default function Migrations() {
  const { data, loading, error } = usePolling<MigrationEvent[]>(
    '/api/v1/migrations/recent',
    5000,
  )

  return (
    <div>
      <h2 className="text-2xl font-bold text-white mb-6">Migration Log</h2>

      {loading && !data && (
        <p className="text-gray-400">Loading migrations…</p>
      )}

      {error && (
        <div className="rounded-xl border border-red-800 bg-red-900/30 p-4 text-red-400 mb-4">
          Error: {error}
        </div>
      )}

      {data && data.length === 0 && (
        <div className="flex flex-col items-center justify-center py-20 text-gray-500">
          <svg
            className="h-12 w-12 mb-4 text-gray-700"
            fill="none"
            stroke="currentColor"
            viewBox="0 0 24 24"
          >
            <path
              strokeLinecap="round"
              strokeLinejoin="round"
              strokeWidth={1.5}
              d="M8 7h12m-12 5h12m-12 5h12M4 7h.01M4 12h.01M4 17h.01"
            />
          </svg>
          <p className="text-lg">No migration events yet</p>
        </div>
      )}

      {data && data.length > 0 && (
        <div className="relative">
          {data.map((event) => (
            <EventCard key={event.id} event={event} />
          ))}
        </div>
      )}
    </div>
  )
}
