package gateway

import (
	"context"
	"errors"
	"fmt"

	"github.com/nitecon/amux/controllers"
	"github.com/nitecon/amux/fism"
	"github.com/nitecon/amux/social"
	"github.com/nitecon/amux/storage"
	"github.com/rs/zerolog/log"
)

const socialInboundQueueSize = 256

type socialRoomRegistrar interface {
	RegisterRoom(roomID string, afterID *string) error
}

// registerSocialRooms restores the provider's per-room message cursors before
// its inbound loop begins. AllProjects intentionally includes __global__.
func registerSocialRooms(ctx context.Context, store *storage.Store, name string, adapter socialRoomRegistrar) error {
	if ctx == nil || store == nil || adapter == nil {
		return fmt.Errorf("social room registration requires context, store, and provider")
	}
	projects, err := store.AllProjects(ctx)
	if err != nil {
		return fmt.Errorf("list projects for %s ingress: %w", name, err)
	}
	for _, project := range projects {
		if project.ChannelName != name || project.RoomID == "" {
			continue
		}
		if err := adapter.RegisterRoom(project.RoomID, project.LastMsgID); err != nil {
			log.Warn().Ctx(ctx).Str("project", project.Ident).Err(err).Str("adapter", name).Msg("skip invalid social project room")
		}
	}
	return nil
}

type socialIngress struct {
	providerDone chan error
	sourceDone   chan error
}

func startSocialIngress(ctx context.Context, name string, adapter social.Inbound, emitter controllers.EventEmitter, registry *fism.Registry) *socialIngress {
	events := make(chan social.InboundEvent, socialInboundQueueSize)
	run := &socialIngress{providerDone: make(chan error, 1), sourceDone: make(chan error, 1)}
	go func() {
		run.sourceDone <- controllers.RunInboundSource(ctx, emitter, registry, events)
	}()
	go func() {
		err := adapter.Run(ctx, events)
		close(events)
		if err != nil && !(ctx.Err() != nil && errors.Is(err, context.Canceled)) {
			log.Error().Ctx(ctx).Err(err).Str("adapter", name).Msg("social inbound source stopped")
		} else if err == nil && ctx.Err() == nil {
			log.Error().Ctx(ctx).Str("adapter", name).Msg("social inbound source stopped unexpectedly")
		}
		run.providerDone <- err
	}()
	return run
}
