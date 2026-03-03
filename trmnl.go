package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"time"
)

type TRMNLPusher struct {
	PluginUUID  string
	Store       *Store
	DailyBudget float64
}

type trmnlPayload struct {
	MergeVariables map[string]string `json:"merge_variables"`
}

// Push sends the current usage summary to the TRMNL webhook.
func (t *TRMNLPusher) Push() error {
	today, err := t.Store.GetTodaySummary()
	if err != nil {
		return fmt.Errorf("get today summary: %w", err)
	}

	month, err := t.Store.GetMonthSummary()
	if err != nil {
		return fmt.Errorf("get month summary: %w", err)
	}

	year, err := t.Store.GetYearSummary()
	if err != nil {
		return fmt.Errorf("get year summary: %w", err)
	}

	budgetPct := 0.0
	if t.DailyBudget > 0 {
		budgetPct = today.EstCostUSD / t.DailyBudget * 100
		if budgetPct > 100 {
			budgetPct = 100
		}
	}

	data := map[string]any{
		"Today":       today,
		"Month":       month,
		"Year":        year,
		"DailyBudget": t.DailyBudget,
		"BudgetPct":   budgetPct,
	}

	// Render the TRMNL template to HTML string
	funcMap := template.FuncMap{
		"formatTokens": formatTokens,
		"formatCost":   func(v float64) string { return fmt.Sprintf("$%.2f", v) },
	}

	tmpl, err := template.New("").Funcs(funcMap).ParseFS(templateFS, "templates/trmnl.html")
	if err != nil {
		return fmt.Errorf("parse trmnl template: %w", err)
	}

	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "trmnl.html", data); err != nil {
		return fmt.Errorf("execute trmnl template: %w", err)
	}

	payload := trmnlPayload{
		MergeVariables: map[string]string{
			"markup": buf.String(),
		},
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal payload: %w", err)
	}

	url := fmt.Sprintf("https://usetrmnl.com/api/custom_plugins/%s", t.PluginUUID)
	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("send request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("TRMNL API returned status %d", resp.StatusCode)
	}

	log.Printf("TRMNL push: sent %d bytes of markup, status %d", buf.Len(), resp.StatusCode)
	return nil
}
