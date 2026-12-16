// Package social selects and initializes external messaging adapters.
package social

import (
	"context"
	"fmt"
)

// Adapter is a configured social integration.
type Adapter interface {
	Outbound
	Inbound
}

// Inbound restores room cursors and reads messages from a provider.
type Inbound interface {
	RegisterRoom(roomID string, afterID *string) error
	Run(context.Context, chan<- InboundEvent) error
}

// AdapterConfig contains resolved credentials and room provisioning settings.
type AdapterConfig struct {
	Token      string
	ServerID   string
	CategoryID string
}

var builtins = map[string]func(AdapterConfig) (Adapter, error){
	"discord": openDiscord,
}

// Configured initializes the enabled adapters, keyed by their project channel
// name. Initialization validates settings without contacting a provider.
func Configured(settings map[string]AdapterConfig) (map[string]Adapter, error) {
	adapters := make(map[string]Adapter, len(settings))
	for name, options := range settings {
		open, ok := builtins[name]
		if !ok {
			return nil, fmt.Errorf("unknown social adapter %q", name)
		}
		adapter, err := open(options)
		if err != nil {
			return nil, fmt.Errorf("configure social adapter %q: %w", name, err)
		}
		adapters[name] = adapter
	}
	return adapters, nil
}

// InboundMessage is a provider message adapted for the durable channel event.
type InboundMessage struct {
	ID         string
	Content    string
	Sender     string
	AuthorKind string
}

// InboundEvent identifies the provider room that produced a message.
type InboundEvent struct {
	ChannelName string
	RoomID      string
	Message     InboundMessage
}

// OutboundMessage is the structured agent message sent to a provider.
type OutboundMessage struct {
	AgentID  string
	Hostname string
	Subject  string
	Body     string
	EventAt  int64
}

// Outbound provisions project rooms and sends text or structured messages.
type Outbound interface {
	EnsureRoom(context.Context, string) (string, error)
	Send(context.Context, string, *string, OutboundMessage) (string, error)
	SendText(context.Context, string, *string, string) (string, error)
}
