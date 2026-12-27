//go:build !desktop

package desktop

import (
	"context"
	"errors"
)

func Run(context.Context, string, []string) error {
	return errors.New("desktop support requires an amux build with the desktop tag")
}
