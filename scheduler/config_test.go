package scheduler

import (
	"testing"
	"time"
)

func TestDefaultNATSConfig(t *testing.T) {
	c := DefaultNATSConfig()

	assert := func(name, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}

	assert("URL", c.URL, "nats://localhost:4222")
	if c.ConnectTimeout != 5*time.Second {
		t.Errorf("ConnectTimeout = %v, want 5s", c.ConnectTimeout)
	}
	assert("TasksStream", c.TasksStream, "TASKS")
	assert("CommandsStream", c.CommandsStream, "SCHEDULER_COMMANDS")
	assert("AgentsBucket", c.AgentsBucket, "AGENTS")
	assert("HostsBucket", c.HostsBucket, "HOSTS")
	assert("TaskSubmitSubject", c.TaskSubmitSubject, "task.submit")
	assert("AgentEventsSubject", c.AgentEventsSubject, "agent.{agent_id}.events")
	assert("AgentInboxSubject", c.AgentInboxSubject, "agent.{agent_id}.inbox")
	assert("SchedulerCommandsSubject", c.SchedulerCommandsSubject, "scheduler.commands")
	assert("SchedulerEventsSubject", c.SchedulerEventsSubject, "scheduler.events")
}

func TestDefaultSchedulerConfig(t *testing.T) {
	c := DefaultSchedulerConfig()

	if c.SchedulerID != "scheduler-1" {
		t.Errorf("SchedulerID = %q, want %q", c.SchedulerID, "scheduler-1")
	}
	if c.VMManagerMode != "mock" {
		t.Errorf("VMManagerMode = %q, want %q", c.VMManagerMode, "mock")
	}
	if c.VMBaseDir != "/tmp/agent-vms" {
		t.Errorf("VMBaseDir = %q", c.VMBaseDir)
	}
	if c.VMSnapshotDir != "/tmp/agent-snapshots" {
		t.Errorf("VMSnapshotDir = %q", c.VMSnapshotDir)
	}
	if !c.IdleSuspendEnabled {
		t.Error("IdleSuspendEnabled should be true")
	}
	if c.IdleSuspendTimeoutSeconds != 300 {
		t.Errorf("IdleSuspendTimeoutSeconds = %v, want 300", c.IdleSuspendTimeoutSeconds)
	}
	if c.DefaultMemoryMB != 256 {
		t.Errorf("DefaultMemoryMB = %d, want 256", c.DefaultMemoryMB)
	}
	if c.DefaultVCPUs != 1 {
		t.Errorf("DefaultVCPUs = %d, want 1", c.DefaultVCPUs)
	}
	if c.HealthCheckIntervalSeconds != 30.0 {
		t.Errorf("HealthCheckIntervalSeconds = %v, want 30", c.HealthCheckIntervalSeconds)
	}
	if c.ControlServerTimeout != 120*time.Second {
		t.Errorf("ControlServerTimeout = %v, want 120s", c.ControlServerTimeout)
	}
	if c.NodeCommandTimeout != 120*time.Second {
		t.Errorf("NodeCommandTimeout = %v, want 120s", c.NodeCommandTimeout)
	}
	// Embedded NATS config should also have defaults.
	if c.NATS.URL != "nats://localhost:4222" {
		t.Errorf("NATS.URL = %q", c.NATS.URL)
	}
}

func TestDefaultNodeWorkerConfig(t *testing.T) {
	c := DefaultNodeWorkerConfig()

	if c.HostID != "" {
		t.Errorf("HostID = %q, want empty", c.HostID)
	}
	if c.HostIP != "127.0.0.1" {
		t.Errorf("HostIP = %q", c.HostIP)
	}
	if c.VMManagerMode != "mock" {
		t.Errorf("VMManagerMode = %q", c.VMManagerMode)
	}
	if c.SnapshotStoreBackend != "s3" {
		t.Errorf("SnapshotStoreBackend = %q", c.SnapshotStoreBackend)
	}
	if c.SnapshotStoreS3Bucket != "agent-snapshots" {
		t.Errorf("SnapshotStoreS3Bucket = %q", c.SnapshotStoreS3Bucket)
	}
	if c.SnapshotStoreS3EndpointURL != "http://localhost:9000" {
		t.Errorf("SnapshotStoreS3EndpointURL = %q", c.SnapshotStoreS3EndpointURL)
	}
	if c.AgentPortBase != 9100 {
		t.Errorf("AgentPortBase = %d, want 9100", c.AgentPortBase)
	}
	if c.TotalMemoryMB != 4096 {
		t.Errorf("TotalMemoryMB = %d, want 4096", c.TotalMemoryMB)
	}
	if c.TotalVCPUs != 8 {
		t.Errorf("TotalVCPUs = %d, want 8", c.TotalVCPUs)
	}
	if c.HeartbeatIntervalSeconds != 10.0 {
		t.Errorf("HeartbeatIntervalSeconds = %v, want 10", c.HeartbeatIntervalSeconds)
	}
	if c.NATS.URL != "nats://localhost:4222" {
		t.Errorf("NATS.URL = %q", c.NATS.URL)
	}
}

func TestAgentEventsSubjectFor(t *testing.T) {
	c := DefaultNATSConfig()
	got := c.AgentEventsSubjectFor("agent-abc")
	want := "agent.agent-abc.events"
	if got != want {
		t.Errorf("AgentEventsSubjectFor = %q, want %q", got, want)
	}
}

func TestAgentInboxSubjectFor(t *testing.T) {
	c := DefaultNATSConfig()
	got := c.AgentInboxSubjectFor("agent-xyz")
	want := "agent.agent-xyz.inbox"
	if got != want {
		t.Errorf("AgentInboxSubjectFor = %q, want %q", got, want)
	}
}

func TestNodeCommandsSubjectFor(t *testing.T) {
	c := DefaultNATSConfig()
	got := c.NodeCommandsSubjectFor("host-1")
	want := "node.host-1.commands"
	if got != want {
		t.Errorf("NodeCommandsSubjectFor = %q, want %q", got, want)
	}
}

func TestDefaultNodeWorkerConfig_JuiceFS(t *testing.T) {
	c := DefaultNodeWorkerConfig()

	if c.JuiceFSEnabled {
		t.Error("JuiceFSEnabled should default to false")
	}
	if c.JuiceFSMountPoint != "/mnt/juicefs/agents" {
		t.Errorf("JuiceFSMountPoint = %q", c.JuiceFSMountPoint)
	}
	if c.JuiceFSMetaURL != "postgres://juicefs:juicefs@localhost:5432/juicefs?sslmode=disable" {
		t.Errorf("JuiceFSMetaURL = %q", c.JuiceFSMetaURL)
	}
	if c.JuiceFSStorage != "minio" {
		t.Errorf("JuiceFSStorage = %q", c.JuiceFSStorage)
	}
	if c.JuiceFSBucket != "http://localhost:9000/juicefs" {
		t.Errorf("JuiceFSBucket = %q", c.JuiceFSBucket)
	}
}
