package main

import (
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"strconv"
)

//go:embed templates/*
var templateFS embed.FS

type Handler struct {
	store       *Store
	dailyBudget float64
	templates   *template.Template
}

func NewHandler(store *Store, dailyBudget float64) *Handler {
	funcMap := template.FuncMap{
		"formatTokens": formatTokens,
		"formatCost":   func(v float64) string { return fmt.Sprintf("$%.2f", v) },
		"pct": func(v, total float64) float64 {
			if total == 0 {
				return 0
			}
			return v / total * 100
		},
		"shortSession": func(s string) string {
			if len(s) > 8 {
				return s[:8]
			}
			return s
		},
	}

	tmpl, err := template.New("").Funcs(funcMap).ParseFS(templateFS, "templates/*.html")
	if err != nil {
		log.Fatalf("failed to parse templates: %v", err)
	}

	return &Handler{
		store:       store,
		dailyBudget: dailyBudget,
		templates:   tmpl,
	}
}

func (h *Handler) Dashboard(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	today, err := h.store.GetTodaySummary()
	if err != nil {
		http.Error(w, "failed to get today's summary", http.StatusInternalServerError)
		log.Printf("Dashboard error (today): %v", err)
		return
	}

	daily, err := h.store.GetDailyUsage(7)
	if err != nil {
		http.Error(w, "failed to get daily usage", http.StatusInternalServerError)
		log.Printf("Dashboard error (daily): %v", err)
		return
	}

	models, err := h.store.GetModelUsage(7)
	if err != nil {
		http.Error(w, "failed to get model usage", http.StatusInternalServerError)
		log.Printf("Dashboard error (models): %v", err)
		return
	}

	projects, err := h.store.GetProjectUsage(7)
	if err != nil {
		http.Error(w, "failed to get project usage", http.StatusInternalServerError)
		log.Printf("Dashboard error (projects): %v", err)
		return
	}

	sessions, err := h.store.GetRecentSessions(20)
	if err != nil {
		http.Error(w, "failed to get sessions", http.StatusInternalServerError)
		log.Printf("Dashboard error (sessions): %v", err)
		return
	}

	budgetPct := 0.0
	if h.dailyBudget > 0 {
		budgetPct = today.EstCostUSD / h.dailyBudget * 100
		if budgetPct > 100 {
			budgetPct = 100
		}
	}

	data := map[string]any{
		"Today":       today,
		"Daily":       daily,
		"Models":      models,
		"Projects":    projects,
		"Sessions":    sessions,
		"DailyBudget": h.dailyBudget,
		"BudgetPct":   budgetPct,
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := h.templates.ExecuteTemplate(w, "dashboard.html", data); err != nil {
		log.Printf("Template error: %v", err)
	}
}

func (h *Handler) APIUsage(w http.ResponseWriter, r *http.Request) {
	days := 7
	if d := r.URL.Query().Get("days"); d != "" {
		if n, err := strconv.Atoi(d); err == nil && n > 0 && n <= 365 {
			days = n
		}
	}

	daily, err := h.store.GetDailyUsage(days)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	models, err := h.store.GetModelUsage(days)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	projects, err := h.store.GetProjectUsage(days)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	today, err := h.store.GetTodaySummary()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"today":    today,
		"daily":    daily,
		"models":   models,
		"projects": projects,
	})
}

func (h *Handler) APISessions(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if l := r.URL.Query().Get("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}

	sessions, err := h.store.GetRecentSessions(limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"sessions": sessions,
	})
}

func (h *Handler) TRMNLPreview(w http.ResponseWriter, r *http.Request) {
	today, err := h.store.GetTodaySummary()
	if err != nil {
		http.Error(w, "failed to get today's summary", http.StatusInternalServerError)
		return
	}

	month, err := h.store.GetMonthSummary()
	if err != nil {
		http.Error(w, "failed to get month summary", http.StatusInternalServerError)
		return
	}

	year, err := h.store.GetYearSummary()
	if err != nil {
		http.Error(w, "failed to get year summary", http.StatusInternalServerError)
		return
	}

	budgetPct := 0.0
	if h.dailyBudget > 0 {
		budgetPct = today.EstCostUSD / h.dailyBudget * 100
		if budgetPct > 100 {
			budgetPct = 100
		}
	}

	data := map[string]any{
		"Today":       today,
		"Month":       month,
		"Year":        year,
		"DailyBudget": h.dailyBudget,
		"BudgetPct":   budgetPct,
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := h.templates.ExecuteTemplate(w, "trmnl.html", data); err != nil {
		log.Printf("TRMNL template error: %v", err)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func formatTokens(n int64) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	}
	if n >= 1_000 {
		return fmt.Sprintf("%.1fK", float64(n)/1_000)
	}
	return fmt.Sprintf("%d", n)
}
