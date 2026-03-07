// Command demo orchestrates the ticket-triage migration demo.
//
// It submits 20 support tickets as tasks, monitors progress, triggers a
// live migration mid-way, and prints the final classification report.
//
// Usage:
//
//	./demo -nats-url nats://localhost:4222 -tickets demo/tickets.json
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/tgruben/vmagent-go/agent"
)

func main() {
	natsURL := flag.String("nats-url", "nats://localhost:4222", "NATS server URL")
	ticketPath := flag.String("tickets", "demo/tickets.json", "Path to tickets.json")
	migrateAfter := flag.Int("migrate-after", 8, "Trigger migration after N tickets completed")
	targetHost := flag.String("target-host", "host-2", "Target host for migration")
	flag.Parse()

	ctx := context.Background()

	// ── Load tickets ───────────────────────────────────────────
	tickets, err := agent.LoadTickets(*ticketPath)
	if err != nil {
		log.Fatalf("load tickets: %v", err)
	}
	fmt.Printf("\n\033[1m📋 Loaded %d support tickets\033[0m\n\n", len(tickets))

	// ── Connect to NATS ────────────────────────────────────────
	nc, err := nats.Connect(*natsURL, nats.Timeout(5*time.Second))
	if err != nil {
		log.Fatalf("connect NATS: %v", err)
	}
	defer nc.Close()
	fmt.Printf("✅ Connected to NATS at %s\n", *natsURL)

	// ── Submit all tickets as tasks ─────────────────────────────
	customerID := "demo-customer-1"
	sessionID := fmt.Sprintf("demo-%d", time.Now().Unix())

	for i, ticket := range tickets {
		payload := map[string]any{
			"customer_id": customerID,
			"session_id":  sessionID,
			"type":        "ticket_triage",
			"message": fmt.Sprintf(
				"Classify this support ticket by calling the classify_ticket tool with the appropriate priority, category, and a one-sentence summary.\n\n%s",
				ticket.FormatForLLM(),
			),
		}

		data, _ := json.Marshal(payload)
		resp, err := nc.Request("task.submit", data, 10*time.Second)
		if err != nil {
			log.Fatalf("submit ticket %s: %v", ticket.ID, err)
		}

		var result map[string]any
		_ = json.Unmarshal(resp.Data, &result)

		if i == 0 {
			// Wait for the agent to be fully created before submitting more.
			time.Sleep(2 * time.Second)
			fmt.Printf("✅ Agent created, submitting remaining tickets...")
		}
		if i == len(tickets)-1 {
			fmt.Printf("\n✅ All %d tickets submitted\n\n", len(tickets))
		}
	}

	// ── Monitor progress ────────────────────────────────────────
	fmt.Print("\033[1m⏳ Processing tickets...\033[0m\n\n")

	// We'll poll the scheduler API for agent info.
	var agentID, controlURL, currentHost string
	migrated := false

	for {
		time.Sleep(2 * time.Second)

		// Get agents from scheduler API
		agents := getAgents()
		if len(agents) == 0 {
			continue
		}

		// Find our agent
		for _, a := range agents {
			if cid, ok := a["customer_id"].(string); ok && cid == customerID {
				agentID, _ = a["agent_id"].(string)
				if u, ok := a["control_url"].(string); ok && u != "" {
					controlURL = u
				}
				if h, ok := a["host_id"].(string); ok {
					currentHost = h
				}
				break
			}
		}

		if controlURL == "" {
			continue
		}

		// Get agent status
		status := getAgentStatus(controlURL)
		if status == nil {
			continue
		}

		completed := countCompleted(status)
		total := len(tickets)
		agentStatus, _ := status["status"].(string)

		printProgress(currentHost, completed, total, agentStatus)

		// Trigger migration?
		if !migrated && completed >= *migrateAfter && agentStatus != "paused" {
			// Pick the OTHER host — if target matches current, flip it.
			migTarget := *targetHost
			if currentHost == migTarget {
				if migTarget == "host-2" {
					migTarget = "host-1"
				} else {
					migTarget = "host-2"
				}
			}
			fmt.Printf("\n\n\033[1;33m⚡ MIGRATING AGENT %s: %s → %s\033[0m\n", agentID, currentHost, migTarget)
			if err := triggerMigration(ctx, nc, agentID, migTarget); err != nil {
				fmt.Printf("   \033[31m✗ Migration failed: %v\033[0m\n", err)
			} else {
				migrated = true
				fmt.Printf("   \033[32m✓ Migration command sent\033[0m\n")
				// Wait for migration to complete
				waitForMigration(customerID, migTarget)
				// Update control URL
				for retries := 0; retries < 15; retries++ {
					time.Sleep(2 * time.Second)
					agentsNew := getAgents()
					for _, a := range agentsNew {
						if cid, ok := a["customer_id"].(string); ok && cid == customerID {
							if u, ok := a["control_url"].(string); ok && u != "" {
								controlURL = u
							}
							if h, ok := a["host_id"].(string); ok {
								currentHost = h
							}
						}
					}
					if currentHost == migTarget {
						break
					}
				}
				fmt.Printf("   \033[32m✓ Agent resumed on %s\033[0m\n\n", currentHost)
			}
		}

		// Done?
		if completed >= total {
			fmt.Println()
			printReport(controlURL)
			break
		}
	}
}

// ── Helpers ─────────────────────────────────────────────────

func getAgents() []map[string]any {
	resp, err := http.Get("http://localhost:8080/api/v1/agents")
	if err != nil {
		return nil
	}
	defer resp.Body.Close()

	var agents []map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&agents)
	return agents
}

func getAgentStatus(controlURL string) map[string]any {
	resp, err := http.Get(controlURL + "/status")
	if err != nil {
		return nil
	}
	defer resp.Body.Close()

	var status map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&status)
	return status
}

func countCompleted(status map[string]any) int {
	// The status endpoint returns task stats. We count completed tasks.
	// Since each ticket = one task, completed tasks = tickets processed.
	if stats, ok := status["task_stats"].(map[string]any); ok {
		if done, ok := stats["done"].(float64); ok {
			return int(done)
		}
	}
	// Fallback: query the state endpoint for task count
	return 0
}

func printProgress(host string, completed, total int, status string) {
	barWidth := 30
	pct := float64(completed) / float64(total)
	filled := int(pct * float64(barWidth))
	bar := strings.Repeat("█", filled) + strings.Repeat("░", barWidth-filled)

	hostColor := "34" // blue
	statusIcon := "🔄"
	if status == "idle" {
		statusIcon = "💤"
	} else if status == "running" {
		statusIcon = "⚡"
	} else if status == "paused" {
		statusIcon = "⏸️ "
		hostColor = "33" // yellow
	}

	fmt.Printf("\r\033[K\033[1;%sm%s %s\033[0m  [%s]  %d/%d tickets  %s",
		hostColor, strings.ToUpper(host), statusIcon, bar, completed, total, status)
}

func triggerMigration(ctx context.Context, nc *nats.Conn, agentID, targetHost string) error {
	cmd := map[string]any{
		"command":        "migrate",
		"agent_id":       agentID,
		"target_host_id": targetHost,
	}
	data, _ := json.Marshal(cmd)
	_, err := nc.Request("scheduler.commands", data, 30*time.Second)
	return err
}

func waitForMigration(customerID, targetHost string) {
	fmt.Printf("   ├── Waiting for migration to complete...\n")
	for i := 0; i < 30; i++ {
		time.Sleep(2 * time.Second)
		agents := getAgents()
		for _, a := range agents {
			if cid, ok := a["customer_id"].(string); ok && cid == customerID {
				st, _ := a["status"].(string)
				hid, _ := a["host_id"].(string)
				fmt.Printf("   │   status=%s host=%s\n", st, hid)
				if hid == targetHost && (st == "running" || st == "idle") {
					return
				}
			}
		}
	}
}

func printReport(controlURL string) {
	fmt.Println("\033[1m📊 Final Triage Report\033[0m")
	fmt.Println(strings.Repeat("─", 60))

	// Get the state export
	resp, err := http.Get(controlURL + "/state?format=json")
	if err != nil {
		fmt.Printf("Error getting state: %v\n", err)
		return
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)

	var state map[string]any
	_ = json.Unmarshal(body, &state)

	// Count tool call results for classifications
	if tools, ok := state["tool_usage_stats"].([]any); ok {
		for _, t := range tools {
			if tm, ok := t.(map[string]any); ok {
				name, _ := tm["tool_name"].(string)
				count, _ := tm["count"].(float64)
				fmt.Printf("   Tool %-20s  calls: %.0f\n", name, count)
			}
		}
	}

	// Show task stats
	if tasks, ok := state["task_stats"].(map[string]any); ok {
		fmt.Printf("\n   Tasks completed: %.0f\n", tasks["done"])
		if failed, ok := tasks["failed"].(float64); ok && failed > 0 {
			fmt.Printf("   Tasks failed:    %.0f\n", failed)
		}
	}

	fmt.Println(strings.Repeat("─", 60))
	fmt.Println("\033[32m✅ Demo complete — all tickets processed across both hosts!\033[0m")
}
