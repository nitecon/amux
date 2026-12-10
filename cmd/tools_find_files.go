package main

import (
	"context"
	"io"

	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

func toolsFindFilesCommand() *cli.Command {
	return &cli.Command{Name: "find-files", Usage: "Find current checkout files by name, extension, or size", Flags: []cli.Flag{&cli.StringFlag{Name: "pattern"}, &cli.StringFlag{Name: "extension"}, &cli.Uint64Flag{Name: "min-size"}, &cli.Uint64Flag{Name: "max-size"}, &cli.Uint64Flag{Name: "limit", Value: 20}}, Action: func(ctx context.Context, cmd *cli.Command) error {
		if err := noArguments(cmd); err != nil {
			return err
		}
		options := tools.FindFilesOptions{Limit: cmd.Uint64("limit")}
		if cmd.IsSet("pattern") {
			v := cmd.String("pattern")
			options.Pattern = &v
		}
		if cmd.IsSet("extension") {
			v := cmd.String("extension")
			options.Extension = &v
		}
		if cmd.IsSet("min-size") {
			v := cmd.Uint64("min-size")
			options.MinSize = &v
		}
		if cmd.IsSet("max-size") {
			v := cmd.Uint64("max-size")
			options.MaxSize = &v
		}
		output, err := tools.FindFiles(ctx, cmd.String("directory"), options)
		if err != nil {
			return err
		}
		_, err = io.WriteString(cmd.Writer, output)
		return err
	}}
}
