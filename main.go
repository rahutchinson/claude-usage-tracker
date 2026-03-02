package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func main() {
	port := flag.Int("port", 8080, "HTTP server port")
	claudeDir := flag.String("claude-dir", "", "Path to Claude config directory (default: ~/.claude)")
	trmnlUUID := flag.String("trmnl-uuid", "", "TRMNL plugin settings UUID for webhook push")
	trmnlInterval := flag.Duration("trmnl-interval", 15*time.Minute, "TRMNL push interval")
	dailyBudget := flag.Float64("daily-budget", 10.00, "Daily budget in USD for progress bar")
	dbPath := flag.String("db", "usage.db", "Path to SQLite database file")
	flag.Parse()

	// Resolve Claude directory
	if *claudeDir == "" {
		if env := os.Getenv("CLAUDE_DIR"); env != "" {
			*claudeDir = env
		} else {
			home, err := os.UserHomeDir()
			if err != nil {
				log.Fatalf("cannot determine home directory: %v", err)
			}
			*claudeDir = filepath.Join(home, ".claude")
		}
	}

	// Override from environment
	if env := os.Getenv("TRMNL_PLUGIN_UUID"); env != "" && *trmnlUUID == "" {
		*trmnlUUID = env
	}
	if env := os.Getenv("PORT"); env != "" {
		var p int
		if _, err := fmt.Sscanf(env, "%d", &p); err == nil {
			*port = p
		}
	}
	if env := os.Getenv("DAILY_BUDGET_USD"); env != "" {
		var b float64
		if _, err := fmt.Sscanf(env, "%f", &b); err == nil {
			*dailyBudget = b
		}
	}

	projectsDir := filepath.Join(*claudeDir, "projects")
	if _, err := os.Stat(projectsDir); os.IsNotExist(err) {
		log.Fatalf("Claude projects directory not found: %s", projectsDir)
	}

	// Initialize SQLite store
	store, err := NewStore(*dbPath)
	if err != nil {
		log.Fatalf("failed to initialize database: %v", err)
	}
	defer store.Close()

	// Initial parse
	parser := &Parser{ProjectsDir: projectsDir}
	log.Printf("Parsing JSONL files from %s ...", projectsDir)
	messages, err := parser.ParseAll()
	if err != nil {
		log.Printf("Warning: initial parse encountered errors: %v", err)
	}
	if len(messages) > 0 {
		inserted, err := store.InsertMessages(messages)
		if err != nil {
			log.Printf("Warning: failed to store messages: %v", err)
		} else {
			log.Printf("Stored %d new messages (out of %d parsed)", inserted, len(messages))
		}
	}

	// Background re-scan every 2 minutes
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() {
		ticker := time.NewTicker(2 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				msgs, err := parser.ParseAll()
				if err != nil {
					log.Printf("Re-scan error: %v", err)
					continue
				}
				if len(msgs) > 0 {
					inserted, err := store.InsertMessages(msgs)
					if err != nil {
						log.Printf("Re-scan store error: %v", err)
					} else if inserted > 0 {
						log.Printf("Re-scan: stored %d new messages", inserted)
					}
				}
			}
		}
	}()

	// TRMNL push scheduler
	if *trmnlUUID != "" {
		trmnl := &TRMNLPusher{
			PluginUUID:  *trmnlUUID,
			Store:       store,
			DailyBudget: *dailyBudget,
		}
		go func() {
			// Push immediately on startup
			if err := trmnl.Push(); err != nil {
				log.Printf("TRMNL push error: %v", err)
			} else {
				log.Println("TRMNL push: success")
			}

			ticker := time.NewTicker(*trmnlInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if err := trmnl.Push(); err != nil {
						log.Printf("TRMNL push error: %v", err)
					} else {
						log.Println("TRMNL push: success")
					}
				}
			}
		}()
		log.Printf("TRMNL push enabled (interval: %s)", *trmnlInterval)
	}

	// HTTP server
	handler := NewHandler(store, *dailyBudget)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", handler.Dashboard)
	mux.HandleFunc("GET /api/usage", handler.APIUsage)
	mux.HandleFunc("GET /api/sessions", handler.APISessions)
	mux.HandleFunc("GET /trmnl/preview", handler.TRMNLPreview)

	server := &http.Server{
		Addr:    fmt.Sprintf(":%d", *port),
		Handler: mux,
	}

	// Graceful shutdown
	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh
		log.Println("Shutting down...")
		cancel()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		server.Shutdown(shutdownCtx)
	}()

	log.Printf("Starting server on http://localhost:%d", *port)
	if err := server.ListenAndServe(); err != http.ErrServerClosed {
		log.Fatalf("Server error: %v", err)
	}
}
