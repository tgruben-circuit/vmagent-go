// Command guest-agent runs inside a Firecracker microVM.
//
// It mounts the state ext4 drive, starts an AgentRuntime with the Ollama
// LLM backend, and serves the ControlServer on TCP so the host-side
// NodeWorker can reach it.
//
// The VM's init process (a shell script) launches this binary after
// mounting filesystems and configuring networking.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/tgruben/vmagent-go/agent"
)

func main() {
	listenAddr := flag.String("listen", ":8080", "Control server listen address")
	stateDBPath := flag.String("state-db", "/data/state.db", "Path to SQLite state database")
	customerID := flag.String("customer-id", "", "Customer ID (read from /data/customer_id if empty)")
	ollamaURL := flag.String("ollama-url", "http://192.168.1.205:11434", "Ollama server URL")
	llmModel := flag.String("model", "qwen3.5:35b", "LLM model name")
	llmMode := flag.String("llm-mode", "ollama", "LLM mode: mock or ollama")
	flag.Parse()

	log.SetFlags(log.LstdFlags | log.Lshortfile)
	log.Println("guest-agent starting")

	// Resolve customer ID from file if not provided.
	if *customerID == "" {
		data, err := os.ReadFile("/data/customer_id")
		if err == nil {
			*customerID = string(data)
		}
	}
	if *customerID == "" {
		*customerID = "unknown"
	}

	// Read agent ID from file if available.
	agentID := ""
	if data, err := os.ReadFile("/data/agent_id"); err == nil {
		agentID = string(data)
	}

	log.Printf("customer_id=%s agent_id=%s state_db=%s", *customerID, agentID, *stateDBPath)

	// Build LLM client.
	var llmClient agent.LLMClient
	switch *llmMode {
	case "ollama":
		tools := []agent.OllamaTool{agent.ClassifyTicketOllamaTool()}
		llmClient = agent.NewOllamaLLMClient(*ollamaURL, tools)
		log.Printf("using Ollama LLM at %s model=%s", *ollamaURL, *llmModel)
	default:
		llmClient = &agent.MockLLMClient{}
		log.Println("using mock LLM")
	}

	cfg := agent.AgentConfig{
		StateDBPath: *stateDBPath,
		CustomerID:  *customerID,
		Model:       *llmModel,
	}

	runtime, err := agent.NewAgentRuntime(cfg, llmClient)
	if err != nil {
		log.Fatalf("create runtime: %v", err)
	}

	// Register tools.
	runtime.RegisterTool(agent.NewClassifyTicketTool())

	// Initialize state if fresh.
	if val, _ := runtime.State().GetConfig("customer_id"); val == nil {
		_ = runtime.State().Initialize(*customerID, "")
		_ = runtime.State().Commit()
	}

	// Start control server.
	control := agent.NewControlServer(runtime, agent.WithAddr(*listenAddr))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() {
		if err := control.Start(ctx); err != nil {
			log.Fatalf("control server: %v", err)
		}
	}()

	// Start runtime.
	go func() {
		if err := runtime.Run(ctx); err != nil {
			log.Printf("runtime exited: %v", err)
		}
	}()

	log.Printf("guest-agent ready on %s", *listenAddr)

	// Write a health marker for the host to check.
	_ = os.WriteFile("/tmp/agent-ready", []byte("ok"), 0644)

	// Signal handling.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	sig := <-sigCh
	fmt.Printf("\nreceived %v, shutting down\n", sig)
	cancel()

	runtime.RequestShutdown()
	_ = control.Stop(context.Background())
	log.Println("guest-agent stopped")
}
