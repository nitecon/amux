package hud

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/storage"
)

// machineRow is one editable line of the machine list. Limit holds the text
// as typed, so an invalid entry survives reordering until it is saved.
type machineRow struct {
	Hostname string
	Limit    string
}

// machineRows lists the saved machines in rank order, followed by known
// machines that have no saved entry yet with the default limit.
func machineRows(saved []storage.MachineSetting, known []string) []machineRow {
	rows := make([]machineRow, 0, len(saved)+len(known))
	seen := make(map[string]bool, len(saved)+len(known))
	for _, setting := range saved {
		seen[strings.ToLower(setting.Hostname)] = true
		rows = append(rows, machineRow{Hostname: setting.Hostname, Limit: strconv.Itoa(setting.MaxTaskAgents)})
	}
	for _, hostname := range known {
		if key := strings.ToLower(hostname); hostname != "" && !seen[key] {
			seen[key] = true
			rows = append(rows, machineRow{Hostname: hostname, Limit: strconv.Itoa(storage.DefaultMaxTaskAgents)})
		}
	}
	return rows
}

// moveMachineRow returns the list with one row moved up (delta -1) or down
// (delta 1). A move past either end returns the list unchanged.
func moveMachineRow(rows []machineRow, index, delta int) []machineRow {
	target := index + delta
	if index < 0 || index >= len(rows) || target < 0 || target >= len(rows) {
		return rows
	}
	moved := append([]machineRow(nil), rows...)
	moved[index], moved[target] = moved[target], moved[index]
	return moved
}

// machineSettingsFromRows converts the edited rows to the list the server
// stores, in the displayed order.
func machineSettingsFromRows(rows []machineRow) ([]storage.MachineSetting, error) {
	settings := make([]storage.MachineSetting, 0, len(rows))
	for _, row := range rows {
		limit, err := strconv.Atoi(strings.TrimSpace(row.Limit))
		if err != nil || limit < 1 || limit > 1000 {
			return nil, fmt.Errorf("max task agents for %s must be a number from 1 to 1000", row.Hostname)
		}
		settings = append(settings, storage.MachineSetting{Hostname: row.Hostname, MaxTaskAgents: limit})
	}
	return settings, nil
}

type machineSettingsPanel struct {
	browser   *Browser
	list      *fyne.Container
	save      *widget.Button
	refresh   *widget.Button
	status    *widget.Label
	accordion *widget.Accordion

	rows       []machineRow
	busy       bool
	dirty      bool
	closed     bool
	generation uint64
}

func newMachineSettingsPanel(browser *Browser) *machineSettingsPanel {
	p := &machineSettingsPanel{browser: browser, list: container.NewVBox(), status: widget.NewLabel("Loading machines…")}
	p.status.Wrapping = fyne.TextWrapWord
	note := widget.NewLabel("Tasks go to the first machine in this list that can run them and has fewer running task agents than its limit. Machines that are not saved yet rank last with a limit of 50.")
	note.Wrapping = fyne.TextWrapWord
	p.save = widget.NewButton("Save machines", p.saveRows)
	p.refresh = widget.NewButton("Reload machines", func() { p.reload(true) })
	p.accordion = widget.NewAccordion(widget.NewAccordionItem("Machines", container.NewVBox(
		note, p.list, container.NewHBox(p.save, p.refresh), p.status)))
	p.updateControls()
	return p
}

func (p *machineSettingsPanel) render() {
	p.list.RemoveAll()
	for i, row := range p.rows {
		limit := widget.NewEntry()
		limit.SetText(row.Limit)
		limit.OnChanged = func(text string) { p.rows[i].Limit, p.dirty = text, true }
		up := widget.NewButtonWithIcon("", theme.MoveUpIcon(), func() { p.move(i, -1) })
		down := widget.NewButtonWithIcon("", theme.MoveDownIcon(), func() { p.move(i, 1) })
		if p.busy || i == 0 {
			up.Disable()
		}
		if p.busy || i == len(p.rows)-1 {
			down.Disable()
		}
		if p.busy {
			limit.Disable()
		}
		name := widget.NewLabel(fmt.Sprintf("%d. %s", i+1, row.Hostname))
		p.list.Add(container.NewBorder(nil, nil, name,
			container.NewHBox(widget.NewLabel("Max task agents"), container.NewGridWrap(fyne.NewSize(72, limit.MinSize().Height), limit), up, down)))
	}
	p.list.Refresh()
}

func (p *machineSettingsPanel) move(index, delta int) {
	p.rows, p.dirty = moveMachineRow(p.rows, index, delta), true
	p.render()
}

func (p *machineSettingsPanel) updateControls() {
	if p.busy || p.closed {
		p.save.Disable()
		p.refresh.Disable()
	} else {
		p.save.Enable()
		p.refresh.Enable()
	}
}

func (p *machineSettingsPanel) start(message string) uint64 {
	p.generation++
	p.busy = true
	p.status.SetText(message)
	p.updateControls()
	p.render()
	return p.generation
}

// finish applies a server answer unless a newer request replaced it.
func (p *machineSettingsPanel) finish(generation uint64, rows []machineRow, message string, err error) {
	if p.closed || generation != p.generation {
		return
	}
	p.busy = false
	if err != nil {
		p.status.SetText(message + ": " + err.Error())
	} else {
		p.rows, p.dirty = rows, false
		p.status.SetText(message)
	}
	p.updateControls()
	p.render()
}

// reload reads the server list. Only an explicit reload discards unsaved edits.
func (p *machineSettingsPanel) reload(explicit bool) {
	if p.closed || p.busy || (p.dirty && !explicit) {
		return
	}
	generation := p.start("Loading machines…")
	if !p.browser.launch(func(ctx context.Context) {
		saved, known, err := p.browser.client.MachineSettings(ctx)
		p.browser.dispatch(func() {
			if err != nil {
				p.finish(generation, nil, "Could not load machines", err)
				return
			}
			p.finish(generation, machineRows(saved, known), "Machines loaded.", nil)
		})
	}) {
		p.finish(generation, nil, "Machines are unavailable until the browser is started", fmt.Errorf("not started"))
	}
}

func (p *machineSettingsPanel) saveRows() {
	if p.closed || p.busy {
		return
	}
	settings, err := machineSettingsFromRows(p.rows)
	if err != nil {
		p.status.SetText("Could not save machines: " + err.Error())
		return
	}
	generation := p.start("Saving machines…")
	if !p.browser.launch(func(ctx context.Context) {
		saved, err := p.browser.client.SetMachineSettings(ctx, settings)
		p.browser.dispatch(func() {
			if err != nil {
				p.finish(generation, nil, "Could not save machines", err)
				return
			}
			p.finish(generation, machineRows(saved, nil), "Machines saved.", nil)
		})
	}) {
		p.finish(generation, nil, "Could not save machines", fmt.Errorf("the browser is not started"))
	}
}

func (p *machineSettingsPanel) close() {
	p.closed = true
	p.updateControls()
}
