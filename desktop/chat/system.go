package chat

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// retryDelay finds the delay a fleet runner announces before its next attempt.
// It is the part of a repeated failure that differs between attempts.
var retryDelay = regexp.MustCompile(`Retry in ([0-9][0-9.hmsµn]*s)`)

// failurePrefix is the lead-in that the worker and the fleet runner put before
// the cause of a failure.
var failurePrefix = regexp.MustCompile(`^(Agent \S+ failed|Fleet conversation stopped): `)

// attempt is one run of lifecycle steps and the failures that ended it.
type attempt struct {
	id       string
	steps    []Item
	errors   []string
	resolved bool
	lastID   string
}

// Group folds each run of consecutive lifecycle and error items into "system"
// blocks, and drops the ones that carry no text. A run is one block until a
// failure: the steps that follow a failure start the next attempt. Consecutive
// attempts that failed the same way, apart from the announced retry delay, are
// one block that counts them. Other items pass through unchanged.
func Group(items []Item) []Item {
	// Work backwards so recovery can settle earlier failures even when chat
	// messages separate their system blocks. Gateway channels recover separately
	// from the provider process, and from each other.
	recovered := map[string]bool{}
	resolved := map[string]bool{}
	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		key := lifecycleKey(item)
		if item.Status == "worker_connected" {
			recovered[key] = true
		}
		if _, failed := systemText(item); failed {
			resolved[item.ID] = recovered[key]
		}
	}
	grouped := make([]Item, 0, len(items))
	var run []attempt
	flush := func() {
		for start := 0; start < len(run); {
			end := start + 1
			for len(run[start].errors) > 0 && end < len(run) && failureKey(run[end]) == failureKey(run[start]) {
				end++
			}
			grouped = append(grouped, systemBlock(run[start:end]))
			start = end
		}
		run = nil
	}
	for _, item := range items {
		if item.Kind != "state" && item.Kind != "error" {
			flush()
			grouped = append(grouped, item)
			continue
		}
		text, failed := systemText(item)
		if text == "" {
			continue
		}
		if len(run) == 0 || (!failed && len(run[len(run)-1].errors) > 0) {
			run = append(run, attempt{id: item.ID, resolved: true})
		}
		current := &run[len(run)-1]
		current.lastID = item.ID
		if failed {
			current.errors = append(current.errors, text)
			current.resolved = current.resolved && resolved[item.ID]
		} else {
			item.Text = text
			current.steps = append(current.steps, item)
		}
	}
	flush()
	return grouped
}

// lifecycleKey keeps gateway stream/append recovery from clearing provider
// failures. Older records without phase metadata still have a gateway status
// or connection message identifying their channel.
func lifecycleKey(item Item) string {
	var detail struct {
		Phase string `json:"phase"`
	}
	_ = json.Unmarshal(item.Details, &detail)
	if strings.HasPrefix(detail.Phase, "gateway_") {
		return detail.Phase
	}
	if item.Status == "worker_disconnected" || strings.HasPrefix(item.Text, "Gateway connection ") {
		return "gateway"
	}
	return "provider"
}

// systemText is the text a lifecycle or error item shows, and whether it
// reports a failure. An interrupted gateway connection is a failure.
func systemText(item Item) (text string, failed bool) {
	status := strings.ToLower(item.Status)
	failed = item.Kind == "error" || status == "worker_disconnected" || strings.Contains(status, "error") || strings.Contains(status, "failed")
	text = item.Text
	if text == "" {
		text = item.Title
	}
	if text == "" && failed {
		text = item.Status
	}
	return strings.TrimSpace(text), failed
}

// failureKey identifies a failure across attempts: its text without the retry
// delay. An attempt that did not fail has none.
func failureKey(a attempt) string {
	return retryDelay.ReplaceAllString(strings.Join(a.errors, "\n"), "Retry in")
}

// systemBlock describes attempts as one item: a single attempt, or several
// that failed the same way. Its steps and error text are the latest attempt's.
func systemBlock(attempts []attempt) Item {
	latest := attempts[len(attempts)-1]
	block := Item{ID: attempts[0].id, Kind: "system", Failed: len(latest.errors) > 0, Text: strings.Join(latest.errors, "\n\n")}
	block.LastEventID = latest.lastID
	block.Resolved = block.Failed
	for _, a := range attempts {
		block.Resolved = block.Resolved && a.resolved
	}
	for i, step := range latest.steps {
		state := "done"
		if i == len(latest.steps)-1 && step.Status == "worker_starting" {
			state = "running"
			if block.Failed {
				state = "failed"
			}
		}
		block.Steps = append(block.Steps, fmt.Sprintf("%-9s%s", state, step.Text))
	}
	var notes []string
	if !block.Failed {
		last := latest.steps[len(latest.steps)-1]
		block.Title, _, _ = strings.Cut(last.Text, "\n")
		if phase, starting := strings.CutPrefix(last.Text, "Agent starting: "); starting && last.Status == "worker_starting" {
			block.Title = "Agent starting"
			notes = append(notes, phase+"…")
		} else if last.Text == "Agent process connected" {
			block.Title = "Agent started"
		}
		if len(notes) == 0 && len(latest.steps) > 1 {
			notes = append(notes, fmt.Sprintf("%d steps", len(latest.steps)))
		}
		block.Status = strings.Join(notes, " · ")
		return block
	}
	block.Title, _, _ = strings.Cut(failurePrefix.ReplaceAllString(latest.errors[0], ""), "\n")
	if chars := []rune(block.Title); len(chars) > 80 {
		block.Title = string(chars[:79]) + "…"
	}
	if len(attempts) > 1 {
		notes = append(notes, fmt.Sprintf("failed %d times", len(attempts)))
	}
	for _, a := range attempts {
		for _, match := range retryDelay.FindAllString(strings.Join(a.errors, "\n"), -1) {
			if !slices.Contains(block.Notes, match) {
				block.Notes = append(block.Notes, match)
			}
		}
	}
	if next := retryDelay.FindStringSubmatch(block.Text); next != nil {
		notes = append(notes, "next retry in "+next[1])
	}
	block.Status = strings.Join(notes, " · ")
	return block
}
