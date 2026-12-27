package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/desktop"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/providers/process"
	"github.com/nitecon/amux/tools"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/urfave/cli/v3"
)

var (
	version = "source"
)

func loadCommandGateway() (*gatewayclient.Client, error) {
	if err := config.LoadDefaultClient(); err != nil {
		return nil, err
	}
	return gatewayclient.FromConfig()
}

func setLogger() {
	zerolog.TimeFieldFormat = time.RFC3339Nano
	log.Logger = log.Output(zerolog.ConsoleWriter{Out: os.Stderr})
	zerolog.SetGlobalLevel(zerolog.InfoLevel)
}
func main() {
	setLogger()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if os.Getenv(process.ManagedMCPEnv) == "1" {
		if err := newMCPCommand(&sdk.StdioTransport{}).Run(ctx, os.Args); err != nil {
			log.Error().Err(err).Msg("amux MCP")
			os.Exit(1)
		}
		return
	}
	// Managed MCP servers inherit this process's PATH, so only the parent reads it.
	process.UseLoginShellPath(ctx)
	root := newCommand()
	if err := root.Run(ctx, splitToolsShortValues(root, os.Args)); err != nil {
		log.Error().Err(err).Msg("amux")
		os.Exit(1)
	}
}

func newCommand() *cli.Command {
	return newCommandWithCheckout(tools.CheckoutTools{})
}

func newCommandWithCheckout(checkout tools.CheckoutTools) *cli.Command {
	cmd := &cli.Command{
		Name:    "amux",
		Usage:   "Run the Amux desktop, server, or headless client",
		Version: version,
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:    "debug",
				Aliases: []string{"d"},
				Usage:   "Enable debug logging",
			},
		},
		Before: func(ctx context.Context, cmd *cli.Command) (context.Context, error) {
			zerolog.SetGlobalLevel(zerolog.InfoLevel)
			if cmd.Bool("debug") {
				zerolog.SetGlobalLevel(zerolog.DebugLevel)
			}
			return ctx, nil
		},
		Action: startDesktop,
		Commands: []*cli.Command{updateCommand(), uninstallCommand(), fleetCommand(), conversationCommand(), scheduleCommand(), tasksCommand(),
			toolsCommand(checkout),
			memoryCommand(), serverCommand(), headlessCommand(),
		},
	}
	return cmd
}

func noArguments(cmd *cli.Command) error {
	if cmd.Args().Len() != 0 {
		return fmt.Errorf("unexpected argument %q", cmd.Args().First())
	}
	return nil
}

func startDesktop(ctx context.Context, cmd *cli.Command) error {
	if err := noArguments(cmd); err != nil {
		return err
	}
	return desktop.Run(ctx, version, os.Args[1:])
}

func requiredOperand(cmd *cli.Command, label string) error {
	if cmd.NArg() == 1 {
		return nil
	}
	message := fmt.Sprintf("error: the following required arguments were not provided:\n  <%s>", label)
	if cmd.NArg() > 1 {
		message = fmt.Sprintf("error: unexpected argument '%s' found", cmd.Args().Get(1))
	}
	if _, err := fmt.Fprintf(cmd.ErrWriter, "%s\n\nUsage: %s <%s>\n\nFor more information, try '--help'.\n", message, cmd.FullName(), label); err != nil {
		return err
	}
	return cli.Exit("", 2)
}
