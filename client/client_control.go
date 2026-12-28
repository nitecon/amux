package client

import (
	"context"

	"github.com/nitecon/amux/client/control"
)

type clientReload struct {
	change *control.CheckoutChange
	reply  chan string
}

func submitClientReload(ctx context.Context, reloads chan<- clientReload, stopped <-chan struct{}, change *control.CheckoutChange) (string, error) {
	reply := make(chan string, 1)
	select {
	case reloads <- clientReload{change: change, reply: reply}:
	case <-stopped:
		return "", control.ErrStopping
	case <-ctx.Done():
		return "", ctx.Err()
	}
	select {
	case result := <-reply:
		return result, nil
	case <-stopped:
		return "", control.ErrStopping
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
