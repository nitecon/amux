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
	commands := []*cli.Command{{
		Name: "get", Usage: "Read the stored gateway OKF document snapshot", ArgsUsage: "MEMORY_ID",
		Flags: memoryScopeFlags(),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := requiredOperand(cmd, "MEMORY_ID"); err != nil {
				return err
			}
			project, err := commandMemoryProject(ctx, cmd)
			if err != nil {
				return err
			}
			gateway, err := configuredGateway()
			if err != nil {
				return err
			}
			bundle, err := memory.LoadOKFCurrentBundle(ctx, gateway, project)
			if err != nil {
				return err
			}
			document, err := bundle.Document(cmd.Args().First())
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.Writer, document)
			return err
		},
	}, {
		Name: "validate", Usage: "Validate an OKF Markdown document", ArgsUsage: "FILE",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := requiredOperand(cmd, "FILE"); err != nil {
				return err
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
	}}
	commands = append(commands, memoryOKFPutCommand(), memoryOKFExportCommand(), memoryOKFImportCommand())
	return &cli.Command{Name: "okf", Usage: "Manage current memory OKF documents", Commands: append(commands, memoryOKFReadCommands()...)}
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
