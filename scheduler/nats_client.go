package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"

	"github.com/nats-io/nats.go"
)

// NATSClient wraps a NATS connection with JetStream streams and KV buckets
// for the scheduler communication layer.
type NATSClient struct {
	config        NATSConfig
	nc            *nats.Conn
	js            nats.JetStreamContext
	kvAgents      nats.KeyValue
	kvHosts       nats.KeyValue
	subscriptions []*nats.Subscription
	mu            sync.Mutex
}

// NewNATSClient creates a new NATSClient (not yet connected).
func NewNATSClient(config NATSConfig) *NATSClient {
	return &NATSClient{config: config}
}

// Connect dials NATS, creates the JetStream context, provisions streams
// and KV buckets. The context is used only for cancellation; NATS itself
// uses config.ConnectTimeout.
func (c *NATSClient) Connect(ctx context.Context) error {
	nc, err := nats.Connect(c.config.URL, nats.Timeout(c.config.ConnectTimeout))
	if err != nil {
		return fmt.Errorf("nats connect: %w", err)
	}
	c.nc = nc

	js, err := nc.JetStream()
	if err != nil {
		c.nc.Close()
		return fmt.Errorf("jetstream context: %w", err)
	}
	c.js = js

	slog.Info("connected to NATS", "url", c.config.URL)

	// Provision JetStream streams.
	if err := c.ensureStream(c.config.TasksStream, []string{"agent.*.inbox"}, nats.WorkQueuePolicy); err != nil {
		c.nc.Close()
		return fmt.Errorf("ensure tasks stream: %w", err)
	}
	if err := c.ensureStream(c.config.CommandsStream, []string{"scheduler.commands"}, nats.LimitsPolicy); err != nil {
		c.nc.Close()
		return fmt.Errorf("ensure commands stream: %w", err)
	}

	// Provision KV buckets.
	kvAgents, err := c.ensureKV(c.config.AgentsBucket)
	if err != nil {
		c.nc.Close()
		return fmt.Errorf("ensure agents KV: %w", err)
	}
	c.kvAgents = kvAgents

	kvHosts, err := c.ensureKV(c.config.HostsBucket)
	if err != nil {
		c.nc.Close()
		return fmt.Errorf("ensure hosts KV: %w", err)
	}
	c.kvHosts = kvHosts

	slog.Info("NATS streams and KV buckets ready")
	return nil
}

// Close unsubscribes all managed subscriptions and drains the connection.
func (c *NATSClient) Close() error {
	c.mu.Lock()
	subs := c.subscriptions
	c.subscriptions = nil
	c.mu.Unlock()

	for _, sub := range subs {
		_ = sub.Unsubscribe()
	}

	if c.nc != nil && !c.nc.IsClosed() {
		if err := c.nc.Drain(); err != nil {
			return fmt.Errorf("nats drain: %w", err)
		}
		slog.Info("NATS connection drained and closed")
	}
	return nil
}

// ── Publish ────────────────────────────────────────────────────────────────

// PublishTask publishes a task to an agent's inbox via JetStream.
func (c *NATSClient) PublishTask(agentID string, payload map[string]any) error {
	subject := c.config.AgentInboxSubjectFor(agentID)
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal task: %w", err)
	}
	if _, err := c.js.Publish(subject, data); err != nil {
		return fmt.Errorf("publish task to %s: %w", subject, err)
	}
	slog.Debug("published task", "subject", subject)
	return nil
}

// PublishEvent publishes an event on an agent's event channel via core NATS.
func (c *NATSClient) PublishEvent(agentID string, event map[string]any) error {
	subject := c.config.AgentEventsSubjectFor(agentID)
	data, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("marshal event: %w", err)
	}
	if err := c.nc.Publish(subject, data); err != nil {
		return fmt.Errorf("publish event to %s: %w", subject, err)
	}
	return nil
}

// PublishSchedulerEvent publishes a scheduler-level event via core NATS.
func (c *NATSClient) PublishSchedulerEvent(event map[string]any) error {
	data, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("marshal scheduler event: %w", err)
	}
	if err := c.nc.Publish(c.config.SchedulerEventsSubject, data); err != nil {
		return fmt.Errorf("publish scheduler event: %w", err)
	}
	return nil
}

// ── Subscribe ──────────────────────────────────────────────────────────────

// SubscribeAgentEvents subscribes to a single agent's events.
func (c *NATSClient) SubscribeAgentEvents(agentID string, handler nats.MsgHandler) (*nats.Subscription, error) {
	subject := c.config.AgentEventsSubjectFor(agentID)
	return c.subscribe(subject, handler)
}

// SubscribeAllAgentEvents subscribes to all agent events via wildcard.
func (c *NATSClient) SubscribeAllAgentEvents(handler nats.MsgHandler) (*nats.Subscription, error) {
	return c.subscribe("agent.*.events", handler)
}

// SubscribeCommands subscribes to scheduler commands.
func (c *NATSClient) SubscribeCommands(handler nats.MsgHandler) (*nats.Subscription, error) {
	return c.subscribe(c.config.SchedulerCommandsSubject, handler)
}

// SubscribeTaskSubmit subscribes to task.submit for request/reply.
// The handler should use msg.Respond to reply.
func (c *NATSClient) SubscribeTaskSubmit(handler nats.MsgHandler) (*nats.Subscription, error) {
	return c.subscribe(c.config.TaskSubmitSubject, handler)
}

// SubscribeNodeCommands subscribes to node.{hostID}.commands for worker RPC.
func (c *NATSClient) SubscribeNodeCommands(hostID string, handler nats.MsgHandler) (*nats.Subscription, error) {
	subject := c.config.NodeCommandsSubjectFor(hostID)
	return c.subscribe(subject, handler)
}

// ── Accessors ──────────────────────────────────────────────────────────────

// Conn returns the underlying NATS connection.
func (c *NATSClient) Conn() *nats.Conn    { return c.nc }
func (c *NATSClient) Config() NATSConfig { return c.config }

// JS returns the JetStream context.
func (c *NATSClient) JS() nats.JetStreamContext { return c.js }

// KVAgents returns the AGENTS KV bucket.
func (c *NATSClient) KVAgents() nats.KeyValue { return c.kvAgents }

// KVHosts returns the HOSTS KV bucket.
func (c *NATSClient) KVHosts() nats.KeyValue { return c.kvHosts }

// ── Internal helpers ───────────────────────────────────────────────────────

func (c *NATSClient) subscribe(subject string, handler nats.MsgHandler) (*nats.Subscription, error) {
	sub, err := c.nc.Subscribe(subject, handler)
	if err != nil {
		return nil, fmt.Errorf("subscribe %s: %w", subject, err)
	}
	c.mu.Lock()
	c.subscriptions = append(c.subscriptions, sub)
	c.mu.Unlock()
	return sub, nil
}

func (c *NATSClient) ensureStream(name string, subjects []string, retention nats.RetentionPolicy) error {
	cfg := &nats.StreamConfig{
		Name:      name,
		Subjects:  subjects,
		Retention: retention,
	}
	_, err := c.js.AddStream(cfg)
	if err != nil {
		// Stream may already exist — try update.
		_, err = c.js.UpdateStream(cfg)
	}
	return err
}

func (c *NATSClient) ensureKV(bucket string) (nats.KeyValue, error) {
	kv, err := c.js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket})
	if err != nil {
		// Bucket may already exist — try to get it.
		kv, err = c.js.KeyValue(bucket)
	}
	return kv, err
}
