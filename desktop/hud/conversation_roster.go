package hud

import (
	"image/color"
	"slices"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/storage"
)

// rosterMachine is one machine in Network Agents with its chat agents.
type rosterMachine struct {
	host, platform string
	agents         []conversationAgentTab
}

func agentHostname(agent storage.AgentPresence) string {
	if agent.Hostname != nil && strings.TrimSpace(*agent.Hostname) != "" {
		return strings.TrimSpace(*agent.Hostname)
	}
	return "unknown machine"
}

// rosterMachines groups agents by machine in the order given. A filter keeps
// the agents whose machine, name or provider contains it.
func rosterMachines(agents []conversationAgentTab, filter string) []rosterMachine {
	query := strings.ToLower(strings.TrimSpace(filter))
	var machines []rosterMachine
	for _, tab := range agents {
		host, origin := agentHostname(tab.agent), tab.agent.Origin
		if !slices.ContainsFunc([]string{host, tab.name, origin.Provider, providerConversationLabel(origin.Provider)}, func(field string) bool {
			return strings.Contains(strings.ToLower(field), query)
		}) {
			continue
		}
		index := slices.IndexFunc(machines, func(machine rosterMachine) bool { return machine.host == host && machine.platform == origin.OS })
		if index < 0 {
			machines = append(machines, rosterMachine{host: host, platform: origin.OS})
			index = len(machines) - 1
		}
		machines[index].agents = append(machines[index].agents, tab)
	}
	return machines
}

// agentRoster is the Chat view's Network Agents panel: the chat agents on
// other machines, grouped by machine, and the toolbar button that shows or
// hides it.
type agentRoster struct {
	agents   []conversationAgentTab
	open     func(storage.AgentPresence)
	opened   []conversationAgentTab
	selected string

	pane, machines *fyne.Container
	filter         *widget.Entry
	toggle         *tapSurface
	count          *canvas.Text
}

func newAgentRoster(open func(storage.AgentPresence)) *agentRoster {
	r := &agentRoster{open: open, machines: container.New(layout.NewCustomPaddedVBoxLayout(10)), filter: widget.NewEntry()}
	r.filter.SetPlaceHolder("Filter machine or agent…")
	r.filter.OnChanged = func(string) { r.render() }
	title := container.New(layout.NewCustomPaddedHBoxLayout(6),
		container.NewCenter(chatText("NETWORK AGENTS", 11, chatBright, fyne.TextStyle{Bold: true})),
		container.NewCenter(chatChip(nil, "online", chatEmeraldText, tint(chatEmerald, 38), tint(chatEmerald, 76))))
	heading := container.New(layout.NewCustomPaddedLayout(8, 6, 12, 12), container.New(layout.NewCustomPaddedVBoxLayout(3),
		title, chatText("Click an agent to open its chat in a tab", 11, chatDim, fyne.TextStyle{})))
	edge := canvas.NewRectangle(chatBorder)
	edge.SetMinSize(fyne.NewSize(1, 0))
	body := container.NewBorder(
		container.NewVBox(heading, widget.NewSeparator(), container.New(layout.NewCustomPaddedLayout(8, 8, 10, 10), r.filter), widget.NewSeparator()),
		nil, nil, nil, container.NewVScroll(container.New(layout.NewCustomPaddedLayout(10, 10, 10, 10), r.machines)))
	r.pane = container.NewStack(container.NewGridWrap(fyne.NewSize(268, 0)), canvas.NewRectangle(chatBackground), container.NewBorder(nil, nil, edge, nil, body))

	r.count = chatText("0", 10, chatCyanText, fyne.TextStyle{Monospace: true})
	r.toggle = newTapSurface(chatSurface(chatCard, tint(chatCyan, 102), 5), container.New(layout.NewCustomPaddedLayout(4, 4, 10, 8),
		container.New(layout.NewCustomPaddedHBoxLayout(6),
			container.NewCenter(chatIcon(theme.NewColoredResource(theme.ComputerIcon(), theme.ColorNamePrimary), 14)),
			container.NewCenter(chatText("Network Agents", 12, chatBody, fyne.TextStyle{})),
			container.NewCenter(container.NewStack(chatSurface(tint(chatCyan, 38), color.Transparent, 4), container.New(layout.NewCustomPaddedLayout(1, 1, 6, 6), r.count))))),
		func() { r.setVisible(!r.pane.Visible()) })
	return r
}

// setVisible shows or hides the panel and marks the toolbar button to match.
func (r *agentRoster) setVisible(visible bool) {
	r.toggle.background.StrokeColor = chatBorderStrong
	if visible {
		r.toggle.background.StrokeColor = tint(chatCyan, 102)
		r.pane.Show()
	} else {
		r.pane.Hide()
	}
	r.toggle.background.Refresh()
}

// show redraws the panel for the open tabs and the selected chat.
func (r *agentRoster) show(opened []conversationAgentTab, selected string) {
	r.opened, r.selected = opened, selected
	r.render()
}

func (r *agentRoster) render() {
	machines := rosterMachines(r.agents, r.filter.Text)
	r.machines.RemoveAll()
	shown := 0
	for _, machine := range machines {
		shown += len(machine.agents)
		header := container.NewBorder(nil, nil,
			container.NewCenter(chatIcon(platformIcon(machine.platform), 15)),
			container.New(layout.NewCustomPaddedHBoxLayout(5), chatDot(chatEmerald, 6),
				container.NewCenter(chatText(strconv.Itoa(len(machine.agents)), 10, chatMuted, fyne.TextStyle{Monospace: true}))),
			container.New(layout.NewCustomPaddedLayout(0, 0, 4, 0), chatText(shorten(machine.host, 26), 12, chatBright, fyne.TextStyle{Bold: true})))
		rows := container.New(layout.NewCustomPaddedVBoxLayout(4))
		for _, tab := range machine.agents {
			rows.Add(r.agentRow(tab))
		}
		r.machines.Add(container.NewStack(chatSurface(chatPanel, chatBorder, 8), container.New(layout.NewCustomPaddedVBoxLayout(0),
			container.New(layout.NewCustomPaddedLayout(8, 8, 10, 10), header), widget.NewSeparator(),
			container.New(layout.NewCustomPaddedLayout(6, 6, 6, 6), rows))))
	}
	if len(machines) == 0 {
		message := "No chat agents on other machines are online."
		if strings.TrimSpace(r.filter.Text) != "" {
			message = "No agents match “" + strings.TrimSpace(r.filter.Text) + "”."
		}
		empty := widget.NewLabel(message)
		empty.Wrapping = fyne.TextWrapWord
		empty.Importance = widget.LowImportance
		r.machines.Add(empty)
	}
	r.machines.Refresh()
	r.count.Text = strconv.Itoa(shown)
	r.count.Refresh()
}

func (r *agentRoster) agentRow(tab conversationAgentTab) fyne.CanvasObject {
	id := *tab.agent.AgentID
	open := slices.ContainsFunc(r.opened, func(opened conversationAgentTab) bool { return *opened.agent.AgentID == id })
	state, stateColor, dot := tab.agent.State, color.Color(chatDim), color.Color(chatDim)
	switch state {
	case "busy":
		state, stateColor, dot = "working", chatAmber, chatAmber
	case "idle":
		dot = chatEmerald
	}
	fill, stroke, name := color.Color(color.Transparent), color.Color(color.Transparent), chatBody
	trail := container.New(layout.NewCustomPaddedHBoxLayout(6))
	switch {
	case id == r.selected:
		fill, stroke, name = tint(chatIndigo, 46), tint(chatIndigo, 140), chatBright
		trail.Add(container.NewCenter(chatChip(nil, "OPEN", chatIndigoText, tint(chatIndigo, 64), tint(chatIndigo, 102))))
	case open:
		fill, stroke, name = chatCard, chatBorderStrong, chatBright
		trail.Add(container.NewCenter(chatChip(nil, "OPEN", chatBody, chatRaised, chatBorderStrong)))
	}
	trail.Add(chatDot(dot, 8))
	detail := container.New(layout.NewCustomPaddedHBoxLayout(0),
		chatText(providerConversationLabel(tab.agent.Origin.Provider)+" · ", 10, chatDim, fyne.TextStyle{}),
		chatText(state, 10, stateColor, fyne.TextStyle{}))
	text := container.New(layout.NewCustomPaddedVBoxLayout(1), chatText(shorten(tab.name, 22), 12, name, fyne.TextStyle{}), detail)
	return newTapSurface(chatSurface(fill, stroke, 6), container.New(layout.NewCustomPaddedLayout(6, 6, 8, 8),
		container.NewBorder(nil, nil, container.NewCenter(chatIcon(providerIcon(tab.agent.Origin.Provider), 16)), trail,
			container.New(layout.NewCustomPaddedLayout(0, 0, 4, 0), text))),
		func() { r.open(tab.agent) })
}
