package client

import (
	"context"
	"time"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/worktrees"
	"github.com/rs/zerolog/log"
)

const (
	autoPullInterval    = 15 * time.Minute
	autoPullPassTimeout = 5 * time.Minute
)

func startAutoPull(ctx context.Context, directories func() []string, wake <-chan struct{}) func() {
	return watchAutoPull(ctx, autoPullInterval, func() bool {
		return config.Get().AutoPullEnabled()
	}, func(passCtx context.Context) error {
		var extra []string
		if directories != nil {
			extra = directories()
		}
		return worktrees.AutoPullHost(passCtx, extra...)
	}, wake)
}

func watchAutoPull(parent context.Context, interval time.Duration, enabled func() bool, pull func(context.Context) error, wake <-chan struct{}) func() {
	if interval <= 0 {
		interval = autoPullInterval
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		run := func() {
			if enabled != nil && !enabled() {
				return
			}
			passCtx, stopPass := context.WithTimeout(ctx, autoPullPassTimeout)
			if err := pull(passCtx); err != nil && ctx.Err() == nil {
				log.Warn().Err(err).Msg("auto-pull repositories")
			}
			stopPass()
		}
		run()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				run()
			case <-ticker.C:
				run()
			}
		}
	}()
	return func() { cancel(); <-done }
}
