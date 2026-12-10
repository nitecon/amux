package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/nitecon/amux/config"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

func toolsCommsCommand() *cli.Command {
	bindingFlags := func() []cli.Flag {
		return []cli.Flag{&cli.StringFlag{Name: "agent-id", Usage: "Must match the bound native session"}}
	}
	writeFlags := func() []cli.Flag {
		return append(bindingFlags(), &cli.StringFlag{Name: "subject"}, &cli.StringFlag{Name: "hostname"}, &cli.StringFlag{Name: "event-at"})
	}
	commands := []*cli.Command{}
	for _, name := range []string{"send", "reply", "action"} {
		name := name
		count := 1
		arguments := "CONTENT"
		if name != "send" {
			count = 2
			arguments = "ID CONTENT"
		}
		commands = append(commands, &cli.Command{Name: name, ArgsUsage: arguments, Flags: writeFlags(), Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := exactArguments(cmd, count); err != nil {
				return err
			}
			project, origin, err := tools.NativeSessionContext(ctx, cmd.String("project"), cmd.String("agent-id"), true)
			if err != nil {
				return err
			}
			var id int64
			if count == 2 {
				id, err = strconv.ParseInt(cmd.Args().Get(0), 10, 64)
				if err != nil || id <= 0 {
					return fmt.Errorf("message ID must be a positive integer")
				}
			}
			var subject, hostname, event *string
			for _, option := range []struct {
				name   string
				target **string
			}{{"subject", &subject}, {"hostname", &hostname}, {"event-at", &event}} {
				if cmd.IsSet(option.name) {
					value := cmd.String(option.name)
					*option.target = &value
				}
			}
			subject, hostname, at, err := tools.CommsMetadata(subject, hostname, event)
			if err != nil {
				return err
			}
			content := cmd.Args().Get(count - 1)
			input := gatewayclient.ProjectMessageInput{Body: &content, Subject: subject, Hostname: hostname, EventAt: at}
			client, err := configuredGateway()
			if err != nil {
				return err
			}
			var receipt *gatewayclient.ProjectMessageReceipt
			switch name {
			case "send":
				receipt, err = client.SendProjectMessage(ctx, project, input, *origin)
			case "reply":
				receipt, err = client.ReplyToProjectMessage(ctx, project, id, input, *origin)
			case "action":
				receipt, err = client.TakeProjectMessageAction(ctx, project, id, input, *origin)
			}
			if err != nil {
				return err
			}
			if name == "send" {
				_, err = fmt.Fprintf(cmd.Writer, "sent (id=%d, ident=%s)\n", receipt.MessageID, project)
			} else if name == "reply" {
				_, err = fmt.Fprintf(cmd.Writer, "reply sent (id=%d, parent=%d)\n", receipt.MessageID, *receipt.ParentMessageID)
			} else {
				_, err = fmt.Fprintf(cmd.Writer, "action signal sent (id=%d, parent=%d)\n", receipt.MessageID, *receipt.ParentMessageID)
			}
			return err
		}})
	}
	commands = append(commands, &cli.Command{Name: "recv", Flags: bindingFlags(), Action: func(ctx context.Context, cmd *cli.Command) error {
		if err := noArguments(cmd); err != nil {
			return err
		}
		project, origin, err := tools.NativeSessionContext(ctx, cmd.String("project"), cmd.String("agent-id"), true)
		if err != nil {
			return err
		}
		client, err := configuredGateway()
		if err != nil {
			return err
		}
		messages, err := client.UnreadProjectMessages(ctx, project, *origin)
		if err != nil {
			return err
		}
		_, err = fmt.Fprint(cmd.Writer, tools.RenderUnreadMessages(messages.Messages))
		return err
	}})
	for _, name := range []string{"confirm", "resolve"} {
		name := name
		commands = append(commands, &cli.Command{Name: name, ArgsUsage: "ID", Flags: bindingFlags(), Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := exactArguments(cmd, 1); err != nil {
				return err
			}
			id, err := strconv.ParseInt(cmd.Args().First(), 10, 64)
			if err != nil || id <= 0 {
				return fmt.Errorf("message ID must be a positive integer")
			}
			project, origin, err := tools.NativeSessionContext(ctx, cmd.String("project"), cmd.String("agent-id"), true)
			if err != nil {
				return err
			}
			client, err := configuredGateway()
			if err != nil {
				return err
			}
			var changed bool
			if name == "confirm" {
				changed, err = client.ConfirmProjectMessage(ctx, project, id, *origin)
			} else {
				changed, err = client.ResolveProjectMessage(ctx, project, id, *origin)
			}
			if err != nil {
				return err
			}
			if name == "confirm" {
				if changed {
					_, err = fmt.Fprintf(cmd.Writer, "confirmed (id=%d)\n", id)
				} else {
					_, err = fmt.Fprintf(cmd.Writer, "already confirmed or not found (id=%d)\n", id)
				}
			} else if changed {
				_, err = fmt.Fprintf(cmd.Writer, "resolved message %d\n", id)
			} else {
				_, err = fmt.Fprintf(cmd.Writer, "message %d was already resolved (or not found)\n", id)
			}
			return err
		}})
	}
	commands = append(commands, &cli.Command{Name: "list", Flags: []cli.Flag{&cli.StringFlag{Name: "state", Value: "unresolved"}, &cli.StringFlag{Name: "kind"}, &cli.Uint64Flag{Name: "limit", Value: 50}}, Action: func(ctx context.Context, cmd *cli.Command) error {
		if err := noArguments(cmd); err != nil {
			return err
		}
		project, _, err := tools.NativeSessionContext(ctx, cmd.String("project"), "", false)
		if err != nil {
			return err
		}
		client, err := configuredGateway()
		if err != nil {
			return err
		}
		var kinds []string
		for _, kind := range strings.Split(cmd.String("kind"), ",") {
			if kind = strings.TrimSpace(kind); kind != "" {
				kinds = append(kinds, kind)
			}
		}
		limit := cmd.Uint64("limit")
		list, err := client.ListProjectMessageThreads(ctx, project, gatewayclient.ProjectMessageListQuery{State: cmd.String("state"), Kinds: kinds, Limit: &limit})
		if err != nil {
			return err
		}
		_, err = fmt.Fprint(cmd.Writer, tools.RenderMessageThreads(*list))
		return err
	}})
	commands = append(commands, &cli.Command{Name: "whoami", Action: func(ctx context.Context, cmd *cli.Command) error {
		if err := noArguments(cmd); err != nil {
			return err
		}
		project, origin, err := tools.NativeSessionContext(ctx, cmd.String("project"), "", false)
		if err != nil {
			project = ""
		}
		endpoint, configured := "", false
		if path, e := config.DefaultClientPath(); e == nil {
			if settings, e := config.ReadClient(path); e == nil {
				endpoint = settings.GatewayEndpoint
				if _, effective, e := gatewayclient.NewForProfile(settings.GatewayEndpoint, settings.EnrolledProfile, os.Getenv(settings.APIKeyEnv)); e == nil {
					endpoint, configured = effective, true
				}
			}
		}
		_, err = fmt.Fprint(cmd.Writer, tools.RenderCommsWhoami(project, origin, endpoint, configured))
		return err
	}})
	return &cli.Command{Name: "comms", Usage: "Communicate through the configured project gateway", Flags: []cli.Flag{&cli.StringFlag{Name: "project", Usage: "Gateway project (defaults to the bound worker or Amux-owned checkout)"}}, Commands: commands}
}
