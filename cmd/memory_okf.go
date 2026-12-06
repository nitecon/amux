package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
	"github.com/urfave/cli/v3"
)

func memoryOKFCommand() *cli.Command {
	return &cli.Command{Name: "okf", Usage: "Validate memory OKF documents", Commands: []*cli.Command{{
		Name: "validate", Usage: "Validate an OKF Markdown document", ArgsUsage: "FILE",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.NArg() != 1 {
				message := "error: the following required arguments were not provided:\n  <FILE>"
				if cmd.NArg() > 1 {
					message = fmt.Sprintf("error: unexpected argument '%s' found", cmd.Args().Get(1))
				}
				if _, err := fmt.Fprintf(cmd.ErrWriter, "%s\n\nUsage: %s <FILE>\n\nFor more information, try '--help'.\n", message, cmd.FullName()); err != nil {
					return err
				}
				return cli.Exit("", 2)
			}
			var reader io.Reader = cmd.Reader
			if cmd.Args().First() != "-" {
				file, err := storage.OpenAsset(cmd.Args().First())
				if err != nil {
					return memoryOKFError(cmd, err, false)
				}
				defer file.Close()
				reader = file
			}
			count, err := memory.ValidateOKF(ctx, reader)
			if err != nil {
				var inputErr *memory.OKFInputError
				return memoryOKFError(cmd, err, !errors.As(err, &inputErr))
			}
			_, err = fmt.Fprintf(cmd.Writer, "<result status=\"okf_valid\" diagnostics=\"%d\"/>\n", count)
			return err
		},
	}}}
}

func memoryOKFError(cmd *cli.Command, err error, validation bool) error {
	if validation {
		if _, writeErr := fmt.Fprintln(cmd.ErrWriter, "Error: Configuration error: "+err.Error()); writeErr != nil {
			return writeErr
		}
		return cli.Exit("", 1)
	}
	var assetErr *storage.AssetTypeError
	if errors.As(err, &assetErr) && assetErr.Mode.IsDir() {
		if runtime.GOOS == "windows" {
			err = syscall.Errno(5)
		} else {
			err = syscall.EISDIR
		}
	}
	message := err.Error()
	var errno syscall.Errno
	if errors.As(err, &errno) {
		message = errno.Error()
		if first, size := utf8.DecodeRuneInString(message); size > 0 {
			message = string(unicode.ToUpper(first)) + message[size:]
		}
		message = fmt.Sprintf("%s (os error %d)", message, errno)
	}
	if _, writeErr := fmt.Fprintf(cmd.ErrWriter, "Error: IO error: %s\n\nCaused by:\n    %s\n", message, message); writeErr != nil {
		return writeErr
	}
	return cli.Exit("", 1)
}
