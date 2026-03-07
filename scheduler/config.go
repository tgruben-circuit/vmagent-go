package scheduler

import (
	"strings"
	"time"

	"github.com/tgruben/vmagent-go/vm"
)

// NATSConfig holds NATS connection and topology settings.
type NATSConfig struct {
	URL                      string        // NATS server URL
	ConnectTimeout           time.Duration // connection timeout
	TasksStream              string        // JetStream stream for agent task inboxes
	CommandsStream           string        // JetStream stream for scheduler commands
	AgentsBucket             string        // KV bucket for agent state
	HostsBucket              string        // KV bucket for host state
	TaskSubmitSubject        string        // subject for task submission (req/reply)
	AgentEventsSubject       string        // subject pattern for agent events
	AgentInboxSubject        string        // subject pattern for agent task inbox
	SchedulerCommandsSubject string        // subject for scheduler commands
	SchedulerEventsSubject   string        // subject for scheduler events
}

// DefaultNATSConfig returns a NATSConfig with production defaults.
func DefaultNATSConfig() NATSConfig {
	return NATSConfig{
		URL:                      "nats://localhost:4222",
		ConnectTimeout:           5 * time.Second,
		TasksStream:              "TASKS",
		CommandsStream:           "SCHEDULER_COMMANDS",
		AgentsBucket:             "AGENTS",
		HostsBucket:              "HOSTS",
		TaskSubmitSubject:        "task.submit",
		AgentEventsSubject:       "agent.{agent_id}.events",
		AgentInboxSubject:        "agent.{agent_id}.inbox",
		SchedulerCommandsSubject: "scheduler.commands",
		SchedulerEventsSubject:   "scheduler.events",
	}
}

// AgentEventsSubjectFor returns the events subject for a specific agent.
func (c NATSConfig) AgentEventsSubjectFor(agentID string) string {
	return strings.Replace(c.AgentEventsSubject, "{agent_id}", agentID, 1)
}

// AgentInboxSubjectFor returns the inbox subject for a specific agent.
func (c NATSConfig) AgentInboxSubjectFor(agentID string) string {
	return strings.Replace(c.AgentInboxSubject, "{agent_id}", agentID, 1)
}

// NodeCommandsSubjectFor returns the commands subject for a specific host.
func (c NATSConfig) NodeCommandsSubjectFor(hostID string) string {
	return "node." + hostID + ".commands"
}

// SchedulerConfig holds top-level scheduler configuration.
type SchedulerConfig struct {
	NATS                       NATSConfig
	SchedulerID                string
	VMManagerMode              string  // "mock" or "firecracker"
	VMBaseDir                  string
	VMSnapshotDir              string
	IdleSuspendEnabled         bool
	IdleSuspendTimeoutSeconds  float64
	DefaultMemoryMB            int
	DefaultVCPUs               int
	HealthCheckIntervalSeconds float64
	ControlServerTimeout       time.Duration
	NodeCommandTimeout         time.Duration
	APIListenAddr              string
}

// DefaultSchedulerConfig returns a SchedulerConfig with production defaults.
func DefaultSchedulerConfig() SchedulerConfig {
	return SchedulerConfig{
		NATS:                       DefaultNATSConfig(),
		SchedulerID:                "scheduler-1",
		VMManagerMode:              "mock",
		VMBaseDir:                  "/tmp/agent-vms",
		VMSnapshotDir:              "/tmp/agent-snapshots",
		IdleSuspendEnabled:         true,
		IdleSuspendTimeoutSeconds:  300,
		DefaultMemoryMB:            256,
		DefaultVCPUs:               1,
		HealthCheckIntervalSeconds: 30.0,
		ControlServerTimeout:       120 * time.Second,
		NodeCommandTimeout:         120 * time.Second,
		APIListenAddr:              ":8080",
	}
}

// NodeWorkerConfig holds configuration for a per-host NodeWorker process.
type NodeWorkerConfig struct {
	HostID                     string
	HostIP                     string
	NATS                       NATSConfig
	VMManagerMode              string
	VMBaseDir                  string
	VMSnapshotDir              string
	SnapshotStoreBackend       string
	SnapshotStoreS3Bucket      string
	SnapshotStoreS3EndpointURL string
	AgentPortBase              int
	TotalMemoryMB              int
	TotalVCPUs                 int
	HeartbeatIntervalSeconds   float64
	MetricsListenAddr          string
	LLMMode   string // "mock" or "ollama"
	OllamaURL string // Ollama server URL (default http://192.168.1.205:11434)
	LLMModel  string // model name for Ollama (default qwen3.5:35b)
	// Firecracker settings (only used when VMManagerMode=firecracker)
	FirecrackerBin  string // path to firecracker binary
	KernelPath      string // path to vmlinux kernel
	RootfsPath      string // path to rootfs.ext4
	TapDeviceName   string // pre-existing TAP device name (e.g. vmtap0)
	JuiceFSEnabled    bool
	JuiceFSMountPoint string
	JuiceFSMetaURL    string
	JuiceFSStorage    string
	JuiceFSBucket     string
	JuiceFSAccessKey  string
	JuiceFSSecretKey  string
	JuiceFSVolumeName string
}

// DefaultNodeWorkerConfig returns a NodeWorkerConfig with production defaults.
func DefaultNodeWorkerConfig() NodeWorkerConfig {
	return NodeWorkerConfig{
		HostID:                     "",
		HostIP:                     "127.0.0.1",
		NATS:                       DefaultNATSConfig(),
		VMManagerMode:              "mock",
		VMBaseDir:                  "/tmp/agent-vms",
		VMSnapshotDir:              "/tmp/agent-snapshots",
		SnapshotStoreBackend:       "s3",
		SnapshotStoreS3Bucket:      "agent-snapshots",
		SnapshotStoreS3EndpointURL: "http://localhost:9000",
		AgentPortBase:              9100,
		TotalMemoryMB:              4096,
		TotalVCPUs:                 8,
		HeartbeatIntervalSeconds:   10.0,
		MetricsListenAddr:          ":9090",
		LLMMode:           "mock",
		OllamaURL:         "http://192.168.1.205:11434",
		LLMModel:          "qwen3.5:35b",
		FirecrackerBin:    "firecracker",
		KernelPath:        "",
		RootfsPath:        "",
		TapDeviceName:     "vmtap0",
		JuiceFSEnabled:    false,
		JuiceFSMountPoint: "/mnt/juicefs/agents",
		JuiceFSMetaURL:    "postgres://juicefs:juicefs@localhost:5432/juicefs?sslmode=disable",
		JuiceFSStorage:    "minio",
		JuiceFSBucket:     "http://localhost:9000/juicefs",
		JuiceFSAccessKey:  "minioadmin",
		JuiceFSSecretKey:  "minioadmin",
		JuiceFSVolumeName: "agent-volumes",
	}
}

// JuiceFSCfg builds a vm.JuiceFSConfig from the worker config.
func (c NodeWorkerConfig) JuiceFSCfg() vm.JuiceFSConfig {
	return vm.JuiceFSConfig{
		MetaURL:    c.JuiceFSMetaURL,
		Storage:    c.JuiceFSStorage,
		Bucket:     c.JuiceFSBucket,
		AccessKey:  c.JuiceFSAccessKey,
		SecretKey:  c.JuiceFSSecretKey,
		VolumeName: c.JuiceFSVolumeName,
		MountPoint: c.JuiceFSMountPoint,
	}
}
