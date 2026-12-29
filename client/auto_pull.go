package client

import (
	"context"
	"time"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/worktrees"
	"github.com/rs/zerolog/log"
)

const autoPullInterval = 15 * time.Minute

type autoPullCommand struct {
	enable bool
	done   chan struct{}
}

type autoPullRunner struct {
	stop     func()
	commands chan autoPullCommand
	stopped  <-chan struct{}
}

// setEnabled applies an auto-pull state transition. Disabling cancels any
// active pass and waits for it to stop before returning so an in-flight fetch
// cannot advance to a merge after the setting reports disabled.
func (r *autoPullRunner) setEnabled(ctx context.Context, enabled bool) {
	if r == nil {
		return
	}
	cmd := autoPullCommand{enable: enabled, done: make(chan struct{})}
	select {
	case r.commands <- cmd:
	case <-r.stopped:
		return
	case <-ctx.Done():
		return
	}
	select {
	case <-cmd.done:
	case <-r.stopped:
	case <-ctx.Done():
	}
}

func startAutoPull(ctx context.Context, directories func() []string) *autoPullRunner {
	return watchAutoPull(ctx, autoPullInterval, func() bool {
		return config.Get().AutoPullEnabled()
	}, func(passCtx context.Context) error {
		var extra []string
		if directories != nil {
			extra = directories()
		}
		return worktrees.AutoPullHost(passCtx, extra...)
	})
}

func watchAutoPull(parent context.Context, interval time.Duration, enabled func() bool, pull func(context.Context) error) *autoPullRunner {
	if interval <= 0 {
		interval = autoPullInterval
	}
	ctx, cancel := context.WithCancel(parent)
	commands := make(chan autoPullCommand)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		var (
			passCancel context.CancelFunc
			passDone   chan struct{}
		)
		startPass := func() {
			if passDone != nil || (enabled != nil && !enabled()) {
				return
			}
			var passCtx context.Context
			passCtx, passCancel = context.WithCancel(ctx)
			done := make(chan struct{})
			passDone = done
			go func() {
				defer close(done)
				if err := pull(passCtx); err != nil && passCtx.Err() == nil {
					log.Warn().Err(err).Msg("auto-pull repositories")
				}
			}()
		}
		cancelPass := func() {
			if passDone == nil {
				return
			}
			passCancel()
			<-passDone
			passCancel = nil
			passDone = nil
		}
		startPass()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				cancelPass()
				return
			case <-passDone:
				passCancel()
				passCancel = nil
				passDone = nil
			case cmd := <-commands:
				if cmd.enable {
					startPass()
				} else {
					cancelPass()
				}
				close(cmd.done)
			case <-ticker.C:
				startPass()
			}
		}
	}()
	return &autoPullRunner{
		stop:     func() { cancel(); <-stopped },
		commands: commands,
		stopped:  stopped,
	}
}
