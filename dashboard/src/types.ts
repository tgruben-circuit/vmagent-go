export interface OverviewData {
  hosts_total: number
  hosts_active: number
  agents_total: number
  agents_by_status: Record<string, number>
  resources: {
    total_memory_mb: number
    used_memory_mb: number
    total_vcpus: number
    used_vcpus: number
  }
  task_rate_per_min: number
}

export interface HostData {
  host_id: string
  status: string
  total_memory_mb: number
  used_memory_mb: number
  total_vcpus: number
  used_vcpus: number
  running_vms: string[]
  last_heartbeat: string
}

export interface AgentData {
  agent_id: string
  customer_id: string
  status: string
  host_id: string
  vm_id: string
  control_url: string
  memory_mb: number
  vcpus: number
  last_seen: string
  idle_since: string | null
  created_at: string
}

export interface TaskEvent {
  id: string
  type: string
  timestamp: string
  agent_id: string
  host_id: string
  details: Record<string, any>
}

export interface MigrationEvent {
  id: string
  type: string
  timestamp: string
  agent_id: string
  host_id: string
  details: Record<string, any>
}

export interface TimeSeriesPoint {
  timestamp: string
  value: number
}
