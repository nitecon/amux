package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/nitecon/amux/config"
	client "github.com/nitecon/amux/gateway/client"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

func toolsCommand(checkout tools.CheckoutTools) *cli.Command {
	return &cli.Command{
		Name:  "tools",
		Usage: "Read, inspect, and index checkout files",
		// Legacy callers group short flags, such as `grep -il`.
		UseShortOptionHandling: true,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "directory", Value: ".", Usage: "Checkout directory"},
		},
		Commands: append(append(codeGraphCommands(checkout), textToolCommands()...), []*cli.Command{
			knowledgeCommand(checkout),
			toolsSessionCommand(),
			toolsSpecsCommand(),
			toolsArtifactsCommand(),
			toolsReviewsCommand(),
			toolsCommsCommand(),
			toolsFindFilesCommand(),
			toolsOKFCommand(checkout),
			toolsPatternsCommand(),
			toolsSyncCommand(),
			{
				Name: "summary", Usage: "Summarize current checkout files", ArgsUsage: "[PATH]",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if cmd.Args().Len() > 1 {
						return fmt.Errorf("unexpected argument %q", cmd.Args().Get(1))
					}
					output, err := tools.Summary(ctx, cmd.String("directory"), cmd.Args().First())
					if err != nil {
						return err
					}
					_, err = io.WriteString(cmd.Writer, output)
					return err
				},
			},
			{
				Name: "cp", Usage: "Copy a file or merge a directory", ArgsUsage: "SOURCE DESTINATION",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 2); err != nil {
						return err
					}
					source, destination := cmd.Args().Get(0), cmd.Args().Get(1)
					if err := tools.Copy(ctx, cmd.String("directory"), source, destination); err != nil {
						return err
					}
					_, err := fmt.Fprintf(cmd.Writer, "Copied %s -> %s\n", source, destination)
					return err
				},
			},
			{
				Name: "mv", Usage: "Move a file or directory", ArgsUsage: "SOURCE DESTINATION",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 2); err != nil {
						return err
					}
					source, destination := cmd.Args().Get(0), cmd.Args().Get(1)
					if err := tools.Move(ctx, cmd.String("directory"), source, destination); err != nil {
						return err
					}
					_, err := fmt.Fprintf(cmd.Writer, "Moved %s -> %s\n", source, destination)
					return err
				},
			},
			{
				Name: "mkdir", Usage: "Create a directory and its parents", ArgsUsage: "PATH",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 1); err != nil {
						return err
					}
					path := cmd.Args().First()
					if err := tools.Mkdir(ctx, cmd.String("directory"), path); err != nil {
						return err
					}
					_, err := fmt.Fprintf(cmd.Writer, "Created %s\n", path)
					return err
				},
			},
			{
				Name: "rm", Usage: "Remove a file or directory", ArgsUsage: "PATH",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 1); err != nil {
						return err
					}
					path := cmd.Args().First()
					if err := tools.Remove(ctx, cmd.String("directory"), path); err != nil {
						return err
					}
					_, err := fmt.Fprintf(cmd.Writer, "Removed %s\n", path)
					return err
				},
			},
			{
				Name: "tree", Usage: "Show the checkout directory tree", ArgsUsage: "[PATH]",
				Flags: []cli.Flag{&cli.IntFlag{Name: "depth", Aliases: []string{"d"}, Value: 3}, &cli.IntFlag{Name: "max-files", Aliases: []string{"m"}, Value: 20}},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if cmd.Args().Len() > 1 {
						return fmt.Errorf("unexpected argument %q", cmd.Args().Get(1))
					}
					output, err := tools.Tree(ctx, cmd.String("directory"), cmd.Args().First(), cmd.Int("depth"), cmd.Int("max-files"))
					if err != nil {
						return err
					}
					_, err = io.WriteString(cmd.Writer, output)
					return err
				},
			},
			{
				Name: "list", Usage: "List checkout directory entries", ArgsUsage: "[PATH]",
				Flags: []cli.Flag{&cli.BoolFlag{Name: "sizes", Aliases: []string{"s"}}, &cli.BoolFlag{Name: "all", Aliases: []string{"a"}}},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if cmd.Args().Len() > 1 {
						return fmt.Errorf("unexpected argument %q", cmd.Args().Get(1))
					}
					output, err := tools.List(ctx, cmd.String("directory"), cmd.Args().First(), cmd.Bool("sizes"), cmd.Bool("all"))
					if err != nil {
						return err
					}
					_, err = io.WriteString(cmd.Writer, output)
					return err
				},
			},
			{
				Name: "search", Usage: "Search symbols, files or knowledge in this checkout", ArgsUsage: "QUERY",
				Flags: []cli.Flag{&cli.StringFlag{Name: "project", Usage: "Gateway project; omitted uses a fresh local snapshot"}, &cli.StringFlag{Name: "type", Aliases: []string{"t"}, Value: "symbol"}, &cli.StringFlag{Name: "file", Aliases: []string{"f"}}, &cli.StringFlag{Name: "kind"}, &cli.StringFlag{Name: "namespace"}, &cli.StringFlag{Name: "status"}, &cli.StringFlag{Name: "origin"}, &cli.StringFlag{Name: "language"}, &cli.StringFlag{Name: "relation"}, &cli.IntFlag{Name: "limit", Aliases: []string{"l"}, Value: 20}},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 1); err != nil {
						return err
					}
					gateway, err := optionalToolsGateway(cmd)
					if err != nil {
						return err
					}
					optional := func(name string) *string {
						if !cmd.IsSet(name) {
							return nil
						}
						value := cmd.String(name)
						return &value
					}
					output, err := checkout.Search(ctx, gateway, cmd.String("project"), cmd.String("directory"), cmd.Args().First(), tools.SearchOptions{Type: cmd.String("type"), File: optional("file"), Kind: optional("kind"), Namespace: optional("namespace"), Status: optional("status"), Origin: optional("origin"), Language: optional("language"), Relation: optional("relation"), Limit: cmd.Int("limit")})
					if err != nil {
						return err
					}
					_, err = io.WriteString(cmd.Writer, output)
					return err
				},
			},
			{
				Name: "symbol", Usage: "Extract a symbol from a file or this checkout", ArgsUsage: "NAME",
				Flags: []cli.Flag{&cli.StringFlag{Name: "project"}, &cli.StringFlag{Name: "file", Aliases: []string{"f"}}, &cli.StringFlag{Name: "type", Aliases: []string{"t"}, Usage: "Keep only this symbol kind, such as fn, method, struct or type"}},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 1); err != nil {
						return err
					}
					var output string
					var err error
					if err := validateOptionalToolsProject(cmd); err != nil {
						return err
					}
					if cmd.String("file") != "" {
						output, err = tools.Symbol(ctx, cmd.String("directory"), cmd.Args().First(), cmd.String("file"), cmd.String("type"))
					} else {
						gateway, connectionErr := optionalToolsGateway(cmd)
						if connectionErr != nil {
							return connectionErr
						}
						output, err = checkout.SymbolLookup(ctx, gateway, cmd.String("project"), cmd.String("directory"), cmd.Args().First(), cmd.String("type"))
					}
					if err != nil {
						return err
					}
					if cmd.String("file") != "" {
						if gateway, e := optionalToolsGateway(cmd); e == nil {
							checkout.ObserveKnowledgePaths(ctx, gateway, cmd.String("project"), cmd.String("directory"), []string{cmd.String("file")})
						}
					}
					_, err = io.WriteString(cmd.Writer, output)
					return err
				},
			},
			{
				Name: "index", Usage: "Index the selected checkout locally or in its gateway project",
				Flags: []cli.Flag{&cli.StringFlag{Name: "project", Usage: "Gateway project; omitted uses a temporary local snapshot"}, &cli.BoolFlag{Name: "rebuild", Hidden: true, Usage: "Accepted for legacy callers; every index is already a fresh snapshot"}},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := noArguments(cmd); err != nil {
						return err
					}
					gateway, err := optionalToolsGateway(cmd)
					if err != nil {
						return err
					}
					if gateway == nil {
						output, err := checkout.RefreshIndex(ctx, nil, "", cmd.String("directory"), nil, false)
						if err != nil {
							return err
						}
						_, err = io.WriteString(cmd.Writer, output)
						return err
					}
					index, err := checkout.Index(ctx, gateway, cmd.String("project"), cmd.String("directory"))
					if err != nil {
						return err
					}
					_, err = fmt.Fprintf(cmd.Writer, "Indexed %d files for %s (%s).\n", len(index.Files), index.ProjectIdent, index.ContentFingerprint)
					return err
				},
			},
			{
				Name: "symbols", Usage: "List symbols in a source file", ArgsUsage: "FILE",
				Flags: []cli.Flag{&cli.StringFlag{Name: "project"}, &cli.StringFlag{Name: "type", Aliases: []string{"t"}, Usage: "Keep only this symbol kind, such as fn, method, struct or type"}},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 1); err != nil {
						return err
					}
					if err := validateOptionalToolsProject(cmd); err != nil {
						return err
					}
					output, err := tools.Symbols(ctx, cmd.String("directory"), cmd.Args().First(), cmd.String("type"))
					if err != nil {
						return err
					}
					if gateway, e := optionalToolsGateway(cmd); e == nil {
						checkout.ObserveKnowledgePaths(ctx, gateway, cmd.String("project"), cmd.String("directory"), []string{cmd.Args().First()})
					}
					_, err = io.WriteString(cmd.Writer, output)
					return err
				},
			},
			{
				Name:      "read",
				Usage:     "Read a file or gateway-bound knowledge document",
				ArgsUsage: "FILE_OR_RESOURCE",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "lines", Usage: "Line or range: N, START:END, START:, :END"},
					&cli.StringFlag{Name: "project", Usage: "Gateway project for virtual resources; omitted uses local checkout"},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 1); err != nil {
						return err
					}
					return toolsDocument(ctx, cmd, checkout, "read", cmd.Args().First(), cmd.String("lines"))
				},
			},
			{
				Name:  "doc",
				Usage: "Read Markdown outlines and sections",
				Commands: []*cli.Command{
					{
						Name:      "outline",
						Usage:     "Show a Markdown heading outline",
						ArgsUsage: "FILE_OR_RESOURCE",
						Flags:     []cli.Flag{&cli.StringFlag{Name: "project", Usage: "Gateway project for virtual resources; omitted uses local checkout"}},
						Action: func(ctx context.Context, cmd *cli.Command) error {
							if err := exactArguments(cmd, 1); err != nil {
								return err
							}
							return toolsDocument(ctx, cmd, checkout, "outline", cmd.Args().First(), "")
						},
					},
					{
						Name:      "section",
						Usage:     "Return a Markdown section by heading",
						ArgsUsage: "FILE_OR_RESOURCE HEADING",
						Flags:     []cli.Flag{&cli.StringFlag{Name: "project", Usage: "Gateway project for virtual resources; omitted uses local checkout"}},
						Action: func(ctx context.Context, cmd *cli.Command) error {
							if err := exactArguments(cmd, 2); err != nil {
								return err
							}
							return toolsDocument(ctx, cmd, checkout, "section", cmd.Args().Get(0), cmd.Args().Get(1))
						},
					},
				},
			},
		}...),
	}
}

func configuredGateway() (*gatewayclient.Client, error) {
	client, err := loadCommandGateway()
	if err != nil {
		return nil, err
	}
	// Every gateway command carries the caller: the bound worker when there
	// is one, otherwise the human caller of this enrolled device.
	return client.WithCaller(tools.BoundCaller()), nil
}

func exactArguments(cmd *cli.Command, count int) error {
	if cmd.Args().Len() < count {
		return fmt.Errorf("missing required argument")
	}
	if cmd.Args().Len() > count {
		return fmt.Errorf("unexpected argument %q", cmd.Args().Get(count))
	}
	return nil
}

func artifactWriteFlags() []cli.Flag {
	return append(specMutationFlags(), &cli.StringFlag{Name: "body"}, &cli.StringFlag{Name: "body-file"}, &cli.StringFlag{Name: "target-kind", Value: "artifact"}, &cli.StringFlag{Name: "target-id"}, &cli.StringFlag{Name: "child-address"}, &cli.StringFlag{Name: "parent-comment-id"}, &cli.StringFlag{Name: "note"})
}
func toolsArtifactsCommand() *cli.Command {
	var cmds []*cli.Command
	for _, entry := range []struct {
		name  string
		count int
		args  string
	}{{"list", 0, ""}, {"get", 1, "<ARTIFACT_ID>"}, {"versions", 1, "<ARTIFACT_ID>"}, {"diff", 3, "<ARTIFACT_ID> <FROM_VERSION_ID> <TO_VERSION_ID>"}, {"comments", -1, "<ARTIFACT_ID> <list|add|resolve|reopen> [COMMENT_ID]"}, {"comment", 1, "<ARTIFACT_ID>"}} {
		entry := entry
		flags := specIdentityFlags()
		if entry.name == "list" {
			flags = append(flags, &cli.StringFlag{Name: "kind"}, &cli.StringFlag{Name: "subkind"}, &cli.StringFlag{Name: "status", Aliases: []string{"lifecycle-state"}}, &cli.StringFlag{Name: "label"}, &cli.StringFlag{Name: "actor", Aliases: []string{"actor-id"}}, &cli.StringFlag{Name: "query", Aliases: []string{"q"}})
		}
		if entry.name == "comments" || entry.name == "comment" {
			flags = artifactWriteFlags()
		}
		cmds = append(cmds, &cli.Command{Name: entry.name, ArgsUsage: entry.args, Flags: flags, Action: func(ctx context.Context, cmd *cli.Command) error {
			op := entry.name
			id := cmd.Args().Get(0)
			commentID := ""
			if op == "comments" {
				if cmd.Args().Len() < 2 {
					return fmt.Errorf("provide artifact ID and comment action")
				}
				op = cmd.Args().Get(1)
				switch op {
				case "list", "add":
					if cmd.Args().Len() != 2 {
						return fmt.Errorf("unexpected comment arguments")
					}
				case "resolve", "reopen":
					if cmd.Args().Len() != 3 {
						return fmt.Errorf("comment ID required")
					}
					commentID = cmd.Args().Get(2)
				default:
					return fmt.Errorf("unknown comment action %q", op)
				}
			} else if err := exactArguments(cmd, entry.count); err != nil {
				return err
			}
			if op == "comment" {
				op = "add"
			}
			if entry.name == "comments" || entry.name == "comment" {
				invalid := []string{"body", "body-file", "target-kind", "target-id", "child-address", "parent-comment-id"}
				if op == "add" {
					invalid = []string{"note"}
				}
				if op == "list" {
					invalid = append(invalid, "note", "actor-display-name", "idempotency-key", "workflow-run-id")
				}
				for _, name := range invalid {
					if cmd.IsSet(name) {
						return fmt.Errorf("--%s is not supported for comment %s", name, op)
					}
				}
			}
			project, origin, err := tools.NativeSessionContext(ctx, cmd.String("project"), cmd.String("agent-id"), true)
			if err != nil {
				return err
			}
			var input client.ArtifactCommentInput
			if op == "add" {
				body, e := tools.ReviewPayload(ctx, cmd.String("directory"), specOptional(cmd, "body"), specOptional(cmd, "body-file"), true)
				if e != nil {
					return e
				}
				kind, target, e := tools.ArtifactCommentTarget(id, cmd.String("target-kind"), cmd.String("target-id"))
				if e != nil {
					return e
				}
				input = client.ArtifactCommentInput{TargetKind: kind, TargetID: target, Body: *body, ChildAddress: specOptional(cmd, "child-address"), ParentCommentID: specOptional(cmd, "parent-comment-id"), ActorDisplayName: specOptional(cmd, "actor-display-name")}
			}
			c, err := configuredGateway()
			if err != nil {
				return err
			}
			var raw []byte
			render := entry.name
			opts := client.ArtifactMutationOptions{IdempotencyKey: cmd.String("idempotency-key"), WorkflowRunID: cmd.String("workflow-run-id")}
			switch {
			case entry.name == "list":
				v, e := c.ListArtifacts(ctx, project, *origin, storage.ArtifactFilters{Kind: cmd.String("kind"), Subkind: cmd.String("subkind"), LifecycleState: cmd.String("status"), Label: cmd.String("label"), ActorID: cmd.String("actor"), Query: cmd.String("query")})
				err = e
				if err == nil {
					raw = v.Raw
				}
			case entry.name == "get":
				v, e := c.GetArtifact(ctx, project, id, *origin)
				err = e
				if err == nil {
					raw = v.Raw
				}
			case entry.name == "versions":
				v, e := c.ArtifactVersions(ctx, project, id, *origin)
				err = e
				if err == nil {
					raw = v.Raw
				}
			case entry.name == "diff":
				v, e := c.DiffArtifact(ctx, project, id, cmd.Args().Get(1), cmd.Args().Get(2), *origin)
				err = e
				if err == nil {
					raw = v.Raw
				}
			case op == "list":
				v, e := c.ArtifactComments(ctx, project, id, *origin)
				err = e
				if err == nil {
					raw = v.Raw
				}
				render = "comments"
			case op == "add":
				v, e := c.AddArtifactComment(ctx, project, id, *origin, input, opts)
				err = e
				if err == nil {
					raw = v.Raw
				}
				render = "added"
			case op == "resolve":
				v, e := c.ResolveArtifactComment(ctx, project, id, commentID, *origin, client.ArtifactCommentNote{Note: specOptional(cmd, "note"), ActorDisplayName: specOptional(cmd, "actor-display-name")}, opts)
				err = e
				if err == nil {
					raw = v.Raw
				}
				render = "resolved"
			case op == "reopen":
				v, e := c.ReopenArtifactComment(ctx, project, id, commentID, *origin, client.ArtifactCommentNote{Note: specOptional(cmd, "note"), ActorDisplayName: specOptional(cmd, "actor-display-name")}, opts)
				err = e
				if err == nil {
					raw = v.Raw
				}
				render = "reopened"
			}
			if err != nil {
				return err
			}
			output, err := tools.RenderArtifact(render, project, id, raw)
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.Writer, output)
			return err
		}})
	}
	return &cli.Command{Name: "artifacts", Usage: "Inspect bound-project artifacts and comments", Commands: cmds}
}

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
			switch name {
			case "send":
				_, err = fmt.Fprintf(cmd.Writer, "sent (id=%d, ident=%s)\n", receipt.MessageID, project)
			case "reply":
				_, err = fmt.Fprintf(cmd.Writer, "reply sent (id=%d, parent=%d)\n", receipt.MessageID, *receipt.ParentMessageID)
			default:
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
				if client, e := gatewayclient.FromSettings(settings); e == nil {
					endpoint, configured = client.Endpoint(), true
				}
			}
		}
		_, err = fmt.Fprint(cmd.Writer, tools.RenderCommsWhoami(project, origin, endpoint, configured))
		return err
	}})
	return &cli.Command{Name: "comms", Usage: "Communicate through the configured project gateway", Flags: []cli.Flag{&cli.StringFlag{Name: "project", Usage: "Gateway project (defaults to the bound worker or Amux-owned checkout)"}}, Commands: commands}
}

// toolsDocument dispatches an existing path before resolving virtual knowledge.
func toolsDocument(ctx context.Context, cmd *cli.Command, checkout tools.CheckoutTools, operation, target, option string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	directory, project := cmd.String("directory"), cmd.String("project")
	if err := validateOptionalToolsProject(cmd); err != nil {
		return err
	}
	var output string
	var err error
	physical := tools.CheckoutTargetExists(directory, target)
	if physical {
		switch operation {
		case "read":
			output, err = tools.Read(ctx, directory, target, option)
		case "outline":
			output, err = tools.Outline(ctx, directory, target)
		case "section":
			output, err = tools.Section(ctx, directory, target, option)
		}
	} else {
		var snapshot *tools.KnowledgeSnapshot
		gateway, connectErr := optionalToolsGateway(cmd)
		if connectErr != nil {
			return connectErr
		}
		snapshot, err = checkout.LoadKnowledgeSnapshot(ctx, gateway, project, directory, nil)
		if err != nil {
			return err
		}
		switch operation {
		case "read":
			output, err = snapshot.ReadDocument(ctx, target, option)
		case "outline":
			output, err = snapshot.OutlineDocument(ctx, target)
		case "section":
			output, err = snapshot.SectionDocument(ctx, target, option)
		}
	}
	if err != nil {
		return err
	}
	if operation == "read" && physical {
		if gateway, e := optionalToolsGateway(cmd); e == nil {
			checkout.ObserveKnowledgePaths(ctx, gateway, project, directory, []string{target})
		}
	}
	_, err = io.WriteString(cmd.Writer, output)
	return err
}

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

// codeGraphCommands are thin CLI adapters over checkout-backed code graphs.
func codeGraphCommands(checkout tools.CheckoutTools) []*cli.Command {
	action := func(ctx context.Context, cmd *cli.Command) error { return runCodeGraphCommand(ctx, cmd, checkout) }
	project := func() cli.Flag {
		return &cli.StringFlag{Name: "project", Usage: "Gateway project; omitted uses a fresh local snapshot"}
	}
	limit := func() cli.Flag {
		return &cli.IntFlag{Name: "limit", Aliases: []string{"l"}, Value: 20, Usage: "Maximum edges to return"}
	}
	const resource = "RESOURCE"
	const description = "Accepts a current checkout resource URI or an unambiguous name."
	return []*cli.Command{
		{Name: "graph", Usage: "Traverse checkout code relationships", Description: description, ArgsUsage: resource,
			Flags: []cli.Flag{project(), &cli.StringFlag{Name: "relation", Aliases: []string{"r"}, Usage: "Relationship type"}, &cli.StringFlag{Name: "direction", Aliases: []string{"d"}, Value: "both", Usage: "Direction: in, out, or both"}, &cli.IntFlag{Name: "depth", Aliases: []string{"D"}, Value: 1, Usage: "Maximum traversal depth"}, limit()}, Action: action},
		{Name: "refs", Usage: "Show incoming and outgoing code calls", Description: description, ArgsUsage: resource,
			Flags: []cli.Flag{project(), limit(), &cli.BoolFlag{Name: "all", Usage: "Include unresolved references"}}, Action: action},
		{Name: "imports", Usage: "Show incoming and outgoing code imports", Description: description, ArgsUsage: resource,
			Flags: []cli.Flag{project(), limit()}, Action: action},
		{Name: "impls", Usage: "Show code inheritance and implementation relationships", Description: description, ArgsUsage: resource,
			Flags: []cli.Flag{project(), limit()}, Action: action},
	}
}

func runCodeGraphCommand(ctx context.Context, cmd *cli.Command, checkout tools.CheckoutTools) error {
	if err := exactArguments(cmd, 1); err != nil {
		return err
	}
	gateway, err := optionalToolsGateway(cmd)
	if err != nil {
		return err
	}
	project, directory, resource := cmd.String("project"), cmd.String("directory"), cmd.Args().First()
	var output string
	switch cmd.Name {
	case "graph":
		output, err = checkout.Graph(ctx, gateway, project, directory, resource, tools.GraphOptions{Relation: cmd.String("relation"), Direction: cmd.String("direction"), Depth: cmd.Int("depth"), Limit: cmd.Int("limit")})
	case "refs":
		output, err = checkout.Refs(ctx, gateway, project, directory, resource, cmd.Int("limit"), cmd.Bool("all"))
	case "imports":
		output, err = checkout.Imports(ctx, gateway, project, directory, resource, cmd.Int("limit"))
	case "impls":
		output, err = checkout.Implementations(ctx, gateway, project, directory, resource, cmd.Int("limit"))
	default:
		return fmt.Errorf("unknown code graph command %q", cmd.Name)
	}
	if err != nil {
		return err
	}
	_, err = io.WriteString(cmd.Writer, output)
	return err
}

func knowledgeCommand(checkout tools.CheckoutTools) *cli.Command {
	action := func(ctx context.Context, cmd *cli.Command) error { return runKnowledgeCommand(ctx, cmd, checkout) }
	return &cli.Command{Name: "knowledge", Usage: "Read knowledge from the selected checkout", Description: "Without --import-directory, reads the composed checkout. With --import-directory, reads that completed Git-backed import only.", Flags: []cli.Flag{
		&cli.StringFlag{Name: "project", Usage: "Gateway project (defaults to the bound worker or Amux-owned checkout; a local snapshot elsewhere)"},
		&cli.StringFlag{Name: "import-directory", Usage: "Relative checkout path of a completed knowledge import"},
	}, Commands: []*cli.Command{
		{Name: "get", Usage: "Show a compact knowledge card", ArgsUsage: "RESOURCE", Flags: []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "Emit the full resource, its direct edges and access count as JSON"}}, Action: action},
		{Name: "graph", Usage: "Traverse links within the selected knowledge source", ArgsUsage: "RESOURCE", Flags: []cli.Flag{
			&cli.StringFlag{Name: "relation", Aliases: []string{"r"}},
			&cli.StringFlag{Name: "direction", Aliases: []string{"d"}, Value: "both", Usage: "Direction: in, out, or both"},
			&cli.IntFlag{Name: "depth", Aliases: []string{"D"}, Value: 1},
			&cli.IntFlag{Name: "limit", Aliases: []string{"l"}, Value: 20},
		}, Action: action},
	}}
}

func runKnowledgeCommand(ctx context.Context, cmd *cli.Command, checkout tools.CheckoutTools) error {
	if err := exactArguments(cmd, 1); err != nil {
		return err
	}
	directory, query := cmd.String("directory"), cmd.Args().First()
	if err := validateOptionalToolsProject(cmd); err != nil {
		return err
	}
	project, err := tools.OptionalProject(ctx, cmd.String("project"))
	if err != nil {
		return err
	}
	var output string
	if importDir := cmd.String("import-directory"); importDir != "" {
		var catalog *tools.ImportedKnowledge
		var e error
		if project != "" {
			catalog, e = tools.LoadImportedKnowledge(ctx, directory, importDir, project)
		} else {
			catalog, e = tools.LoadLocalImportedKnowledge(ctx, directory, importDir)
		}
		if e != nil {
			return e
		}
		if cmd.Name == "get" && cmd.Bool("json") {
			output, err = catalog.CardJSON(ctx, query)
		} else if cmd.Name == "get" {
			output, err = catalog.Card(ctx, query)
		} else {
			output, err = catalog.Graph(ctx, query, tools.GraphOptions{Relation: cmd.String("relation"), Direction: cmd.String("direction"), Depth: cmd.Int("depth"), Limit: cmd.Int("limit")})
		}
	} else {
		// The interface stays genuinely nil for a local snapshot.
		var gateway tools.IndexGateway
		if project != "" {
			client, e := configuredGateway()
			if e != nil {
				return e
			}
			gateway = client
		}
		catalog, e := checkout.LoadKnowledgeSnapshot(ctx, gateway, project, directory, nil)
		if e != nil {
			return e
		}
		if cmd.Name == "get" && cmd.Bool("json") {
			output, err = catalog.CardJSON(ctx, query)
		} else if cmd.Name == "get" {
			output, err = catalog.Card(ctx, query)
		} else {
			output, err = catalog.Graph(ctx, query, tools.GraphOptions{Relation: cmd.String("relation"), Direction: cmd.String("direction"), Depth: cmd.Int("depth"), Limit: cmd.Int("limit")})
		}
	}
	if err != nil {
		return err
	}
	_, err = io.WriteString(cmd.Writer, output)
	return err
}

func validateOptionalToolsProject(cmd *cli.Command) error {
	if cmd.IsSet("project") && strings.TrimSpace(cmd.String("project")) == "" {
		return fmt.Errorf("--project must not be empty")
	}
	return nil
}

// optionalToolsGateway leaves the interface genuinely nil for local operations.
func optionalToolsGateway(cmd *cli.Command) (tools.IndexGateway, error) {
	if err := validateOptionalToolsProject(cmd); err != nil {
		return nil, err
	}
	if !cmd.IsSet("project") {
		return nil, nil
	}
	return configuredGateway()
}

func toolsOKFCommand(checkout tools.CheckoutTools) *cli.Command {
	return &cli.Command{Name: "okf", Usage: "Inspect checkout OKF bundles", Commands: []*cli.Command{{
		Name: "validate", Usage: "Validate and summarize a bundle without changing the index", ArgsUsage: "PATH",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := requiredOperand(cmd, "PATH"); err != nil {
				return err
			}
			output, err := tools.ValidateKnowledgeBundle(ctx, cmd.String("directory"), cmd.Args().First())
			if err != nil {
				if _, writeErr := fmt.Fprintf(cmd.ErrWriter, "invalid OKF bundle: %v\n", err); writeErr != nil {
					return writeErr
				}
				return cli.Exit("", 2)
			}
			_, err = io.WriteString(cmd.Writer, output)
			return err
		},
	}, {
		Name: "import", Usage: "Preview or create authored knowledge files in the selected Git checkout", ArgsUsage: "PATH",
		Flags: []cli.Flag{&cli.StringFlag{Name: "project", Required: true, Usage: "Gateway repository project"}, &cli.BoolFlag{Name: "apply", Usage: "Create files after checking all paths"}},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := requiredOperand(cmd, "PATH"); err != nil {
				return err
			}
			gateway, err := configuredGateway()
			if err != nil {
				return err
			}
			output, err := checkout.ImportKnowledgeBundle(ctx, gateway, cmd.String("project"), cmd.String("directory"), cmd.Args().First(), cmd.Bool("apply"))
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.Writer, output)
			return err
		},
	}, {
		Name: "export", Usage: "Export a bundle or current synthesized knowledge without overwriting files", ArgsUsage: "[PATH]",
		Flags: []cli.Flag{&cli.StringFlag{Name: "destination", Aliases: []string{"d"}, Required: true, Usage: "Checkout-relative destination"}, &cli.BoolFlag{Name: "with-index"}, &cli.StringFlag{Name: "project", Usage: "Gateway project; omitted uses local checkout"}},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() > 1 {
				return fmt.Errorf("expected at most one bundle path")
			}
			if err := validateOptionalToolsProject(cmd); err != nil {
				return err
			}
			var gateway tools.IndexGateway
			if cmd.Args().Len() == 0 {
				client, err := optionalToolsGateway(cmd)
				if err != nil {
					return err
				}
				gateway = client
			}
			output, err := checkout.ExportKnowledgeBundle(ctx, gateway, cmd.String("project"), cmd.String("directory"), cmd.Args().First(), cmd.String("destination"), cmd.Bool("with-index"))
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.Writer, output)
			return err
		},
	}}}
}

func patternCatalogCommands() []*cli.Command {
	var commands []*cli.Command
	for _, entry := range []struct {
		name  string
		count int
		args  string
	}{{"list", 0, ""}, {"search", 1, "<QUERY>"}, {"get", 1, "<ID>"}, {"create", 0, ""}, {"update", 1, "<ID>"}, {"delete", 1, "<ID>"}, {"comments", 1, "<ID>"}, {"comment", 2, "<ID> <CONTENT>"}} {
		entry := entry
		flags := []cli.Flag{&cli.StringFlag{Name: "agent-id"}}
		switch entry.name {
		case "list", "search":
			version, state := &cli.StringFlag{Name: "version"}, &cli.StringFlag{Name: "state"}
			if entry.name == "list" {
				version.Value = "latest"
				state.Value = "active"
			}
			flags = append(flags, &cli.StringFlag{Name: "label"}, &cli.StringFlag{Name: "category"}, version, state)
			if entry.name == "search" {
				flags = append(flags, &cli.StringFlag{Name: "superseded-by"})
			}
		case "create", "update":
			title, body := &cli.StringFlag{Name: "title"}, &cli.StringFlag{Name: "body-file"}
			version, state := &cli.StringFlag{Name: "version"}, &cli.StringFlag{Name: "state"}
			if entry.name == "create" {
				title.Required = true
				body.Required = true
				version.Value = "draft"
				state.Value = "active"
			}
			flags = append(flags, title, body, &cli.StringFlag{Name: "slug"}, &cli.StringFlag{Name: "summary"}, &cli.StringSliceFlag{Name: "label"}, &cli.StringSliceFlag{Name: "category"}, version, state)
		}
		commands = append(commands, &cli.Command{Name: entry.name, ArgsUsage: entry.args, Flags: flags, Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := exactArguments(cmd, entry.count); err != nil {
				return err
			}
			_, origin, err := tools.NativeSessionContext(ctx, "", cmd.String("agent-id"), true)
			if err != nil {
				return err
			}
			var body *string
			if cmd.IsSet("body-file") {
				value, e := tools.TextPayload(ctx, cmd.String("directory"), cmd.String("body-file"))
				if e != nil {
					return e
				}
				body = &value
			}
			c, err := configuredGateway()
			if err != nil {
				return err
			}
			id := cmd.Args().Get(0)
			var text string
			switch entry.name {
			case "list", "search":
				var query *string
				if entry.name == "search" {
					q := id
					query = &q
				}
				label := specOptional(cmd, "label")
				category := specOptional(cmd, "category")
				if label == nil && category != nil {
					value := "category:" + *category
					label = &value
				}
				version, state := specOptional(cmd, "version"), specOptional(cmd, "state")
				if entry.name == "list" {
					v, s := cmd.String("version"), cmd.String("state")
					version, state = &v, &s
				}
				items, e := c.ListPatterns(ctx, *origin, storage.PatternFilters{Query: query, Label: label, Version: version, State: state, SupersededBy: specOptional(cmd, "superseded-by")})
				err = e
				if err == nil {
					text = tools.RenderPatternSummaries(items, category)
				}
			case "get":
				p, e := c.GetPattern(ctx, *origin, id)
				err = e
				if err == nil {
					text = tools.RenderPattern(*p)
				}
			case "create":
				p, e := c.CreatePattern(ctx, *origin, gatewayclient.PatternCreate{Title: cmd.String("title"), Slug: specOptional(cmd, "slug"), Summary: specOptional(cmd, "summary"), Body: *body, Labels: tools.PatternLabels(cmd.StringSlice("label"), cmd.StringSlice("category")), Version: cmd.String("version"), State: cmd.String("state")})
				err = e
				if err == nil {
					text = tools.RenderPatternMutation("created", *p)
				}
			case "update":
				p, e := c.UpdatePattern(ctx, *origin, id, gatewayclient.PatternUpdate{Title: specOptional(cmd, "title"), Slug: specOptional(cmd, "slug"), Summary: specOptional(cmd, "summary"), Body: body, Labels: tools.PatternLabels(cmd.StringSlice("label"), cmd.StringSlice("category")), Version: specOptional(cmd, "version"), State: specOptional(cmd, "state")})
				err = e
				if err == nil {
					text = tools.RenderPatternMutation("updated", *p)
				}
			case "delete":
				_, err = c.DeletePattern(ctx, *origin, id)
				if err == nil {
					text = fmt.Sprintf("deleted pattern %s\n", id)
				}
			case "comments":
				items, e := c.PatternComments(ctx, *origin, id)
				err = e
				if err == nil {
					text = tools.RenderPatternComments(items)
				}
			case "comment":
				p, e := c.CommentPattern(ctx, *origin, id, cmd.Args().Get(1))
				err = e
				if err == nil {
					text = fmt.Sprintf("comment added to pattern %s\n", p.PatternID)
				}
			}
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.Writer, text)
			return err
		}})
	}
	return commands
}

func toolsPatternsCommand() *cli.Command {
	file := func() cli.Flag { return &cli.StringFlag{Name: "file", Required: true, Usage: "Checkout pattern file"} }
	validate := &cli.Command{Name: "validate", Usage: "Validate an offline pattern file", Flags: []cli.Flag{file()}, Action: func(ctx context.Context, cmd *cli.Command) error {
		if err := noArguments(cmd); err != nil {
			return err
		}
		patterns, err := tools.LoadPatterns(ctx, cmd.String("directory"), cmd.String("file"), tools.PatternOverrides{})
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(cmd.Writer, "valid pattern publish file: %d pattern(s)\n", len(patterns))
		return err
	}}
	preview := &cli.Command{Name: "preview", Usage: "Preview an offline pattern file", Flags: patternSourceFlags(), Action: func(ctx context.Context, cmd *cli.Command) error {
		if err := noArguments(cmd); err != nil {
			return err
		}
		o := patternSourceOverrides(cmd)
		patterns, err := tools.LoadPatterns(ctx, cmd.String("directory"), cmd.String("file"), o)
		if err != nil {
			return err
		}
		output, err := tools.PreviewPatterns(patterns)
		if err != nil {
			return err
		}
		_, err = io.WriteString(cmd.Writer, output)
		return err
	}}
	return &cli.Command{Name: "patterns", Usage: "Inspect and publish patterns", Commands: append(append([]*cli.Command{validate, preview}, patternRemoteCommands()...), patternCatalogCommands()...)}
}

func patternSourceFlags() []cli.Flag {
	return []cli.Flag{&cli.StringFlag{Name: "file", Required: true, Usage: "Checkout pattern file"}, &cli.StringFlag{Name: "title"}, &cli.StringFlag{Name: "slug"}, &cli.StringFlag{Name: "summary"}, &cli.StringSliceFlag{Name: "label"}, &cli.StringSliceFlag{Name: "category"}, &cli.StringFlag{Name: "version", Value: "latest"}, &cli.StringFlag{Name: "state", Value: "active"}, &cli.StringFlag{Name: "author"}}
}
func patternSourceOverrides(cmd *cli.Command) tools.PatternOverrides {
	o := tools.PatternOverrides{Labels: cmd.StringSlice("label"), Categories: cmd.StringSlice("category"), Version: cmd.String("version"), State: cmd.String("state")}
	for _, p := range []struct {
		name string
		dst  **string
	}{{"title", &o.Title}, {"slug", &o.Slug}, {"summary", &o.Summary}, {"author", &o.Author}} {
		if cmd.IsSet(p.name) {
			v := cmd.String(p.name)
			*p.dst = &v
		}
	}
	return o
}

type standalonePatternGateway struct{ client *gatewayclient.Client }

func (g standalonePatternGateway) Get(ctx context.Context, id string) (*storage.Pattern, error) {
	p, err := g.client.GetStandalonePattern(ctx, id)
	var response *gatewayclient.HTTPError
	if errors.As(err, &response) && response.Status == http.StatusNotFound {
		return nil, nil
	}
	return p, err
}
func (g standalonePatternGateway) Create(ctx context.Context, p tools.Pattern) (*storage.Pattern, error) {
	return g.client.CreateStandalonePattern(ctx, gatewayclient.PatternCreate{Title: p.Title, Slug: p.Slug, Summary: p.Summary, Body: p.Body, Labels: tools.PatternLabels(p.Labels, p.Categories), Version: *p.Version, State: *p.State}, p.Author)
}
func (g standalonePatternGateway) Update(ctx context.Context, id string, p tools.Pattern) (*storage.Pattern, error) {
	return g.client.UpdateStandalonePattern(ctx, id, gatewayclient.PatternUpdate{Title: &p.Title, Slug: p.Slug, Summary: p.Summary, Body: &p.Body, Labels: tools.PatternLabels(p.Labels, p.Categories), Version: p.Version, State: p.State})
}
func patternRemoteCommands() []*cli.Command {
	return []*cli.Command{
		{Name: "publish", Usage: "Publish patterns from a checkout file", Flags: patternSourceFlags(), Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := noArguments(cmd); err != nil {
				return err
			}
			c, err := configuredGateway()
			if err != nil {
				return err
			}
			result, opErr := tools.PublishPatterns(ctx, standalonePatternGateway{c}, cmd.String("directory"), cmd.String("file"), patternSourceOverrides(cmd))
			if opErr == nil || len(result.Items) > 0 {
				if err = writeMemoryJSON(cmd, result); err != nil {
					return errors.Join(opErr, err)
				}
			}
			if opErr != nil {
				return opErr
			}
			return nil
		}},
		{Name: "check", Usage: "Check the selected checkout's .patterns file", Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := noArguments(cmd); err != nil {
				return err
			}
			c, err := configuredGateway()
			if err != nil {
				return err
			}
			checks, err := tools.CheckPatterns(ctx, standalonePatternGateway{c}, cmd.String("directory"))
			if err != nil {
				return err
			}
			return writeMemoryJSON(cmd, checks)
		}},
		{Name: "use", Usage: "Record a pattern in the selected checkout", ArgsUsage: "ID", Flags: []cli.Flag{&cli.StringSliceFlag{Name: "path"}}, Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := exactArguments(cmd, 1); err != nil {
				return err
			}
			c, err := configuredGateway()
			if err != nil {
				return err
			}
			usage, err := tools.UsePattern(ctx, standalonePatternGateway{c}, cmd.String("directory"), cmd.Args().First(), cmd.StringSlice("path"))
			if err != nil {
				return err
			}
			return writeMemoryJSON(cmd, usage)
		}},
	}
}

func reviewBodyFlags() []cli.Flag {
	return []cli.Flag{&cli.StringFlag{Name: "body"}, &cli.StringFlag{Name: "body-file"}, &cli.StringFlag{Name: "body-format", Value: "markdown"}}
}
func reviewSetFlags() []cli.Flag {
	return []cli.Flag{&cli.StringFlag{Name: "read-set"}, &cli.StringFlag{Name: "read-set-file"}}
}
func reviewMutationFlags(workflow bool) []cli.Flag {
	flags := []cli.Flag{&cli.StringFlag{Name: "project", Usage: "Gateway project (defaults to the bound worker or Amux-owned checkout)"}, &cli.StringFlag{Name: "agent-id"}, &cli.StringFlag{Name: "actor-display-name"}, &cli.StringFlag{Name: "idempotency-key"}}
	if workflow {
		flags = append(flags, &cli.StringFlag{Name: "workflow-run-id"})
	}
	return flags
}
func toolsReviewsCommand() *cli.Command {
	var commands []*cli.Command
	for _, entry := range []struct {
		name  string
		count int
		args  string
	}{
		{"create", 0, ""}, {"start-round", 1, "<ARTIFACT_ID>"}, {"contribute", 2, "<ARTIFACT_ID> <WORKFLOW_RUN_ID>"}, {"synthesize", 2, "<ARTIFACT_ID> <WORKFLOW_RUN_ID>"}, {"state", 1, "<ARTIFACT_ID>"}, {"contributions", 1, "<ARTIFACT_ID>"},
	} {
		entry := entry
		workflow := entry.name == "create" || entry.name == "start-round" || entry.name == "state"
		flags := reviewMutationFlags(workflow)
		if entry.name == "contributions" {
			flags = specIdentityFlags()
		}
		switch entry.name {
		case "create":
			flags = append(flags, reviewBodyFlags()...)
			flags = append(flags, &cli.StringFlag{Name: "title", Required: true}, &cli.StringSliceFlag{Name: "label"}, &cli.StringFlag{Name: "source-artifact-id"}, &cli.StringFlag{Name: "source-artifact-version-id"})
		case "start-round":
			flags = append(flags, reviewSetFlags()...)
			flags = append(flags, &cli.StringFlag{Name: "source-artifact-version-id", Required: true}, &cli.StringFlag{Name: "round-id"}, &cli.StringSliceFlag{Name: "participant-actor-id"})
		case "contribute", "synthesize":
			flags = append(flags, reviewBodyFlags()...)
			flags = append(flags, reviewSetFlags()...)
			flags = append(flags, &cli.StringFlag{Name: "reviewed-version-id"})
			if entry.name == "contribute" {
				flags = append(flags, &cli.StringFlag{Name: "phase", Required: true}, &cli.StringFlag{Name: "role"})
			} else {
				flags = append(flags, &cli.BoolFlag{Name: "no-create-version"}, &cli.StringFlag{Name: "version-label"})
			}
		case "state":
			flags = append(flags, &cli.StringFlag{Name: "lifecycle-state"}, &cli.StringFlag{Name: "review-state"}, &cli.StringFlag{Name: "note"})
		case "contributions":
			flags = append(flags, &cli.StringFlag{Name: "round-id"}, &cli.StringFlag{Name: "phase"}, &cli.StringFlag{Name: "role"}, &cli.StringFlag{Name: "reviewed-version-id"}, &cli.StringFlag{Name: "read-set-contains"})
		}
		commands = append(commands, &cli.Command{Name: entry.name, ArgsUsage: entry.args, Flags: flags, Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := exactArguments(cmd, entry.count); err != nil {
				return err
			}
			project, origin, err := tools.NativeSessionContext(ctx, cmd.String("project"), cmd.String("agent-id"), true)
			if err != nil {
				return err
			}
			if entry.name == "create" && strings.TrimSpace(cmd.String("title")) == "" {
				return fmt.Errorf("title must not be empty")
			}
			if (entry.name == "create" || entry.name == "contribute" || entry.name == "synthesize") && strings.TrimSpace(cmd.String("body-format")) == "" {
				return fmt.Errorf("body-format must not be empty")
			}
			if entry.name == "start-round" && strings.TrimSpace(cmd.String("source-artifact-version-id")) == "" {
				return fmt.Errorf("source-artifact-version-id must not be empty")
			}
			if entry.name == "contribute" && strings.TrimSpace(cmd.String("phase")) == "" {
				return fmt.Errorf("phase must not be empty")
			}
			if entry.name == "state" && !cmd.IsSet("lifecycle-state") && !cmd.IsSet("review-state") {
				return fmt.Errorf("provide --lifecycle-state or --review-state")
			}
			var body *string
			if entry.name == "create" || entry.name == "contribute" || entry.name == "synthesize" {
				body, err = tools.ReviewPayload(ctx, cmd.String("directory"), specOptional(cmd, "body"), specOptional(cmd, "body-file"), entry.name != "create")
				if err != nil {
					return err
				}
			}
			var set []byte
			if entry.name == "start-round" || entry.name == "contribute" || entry.name == "synthesize" {
				set, err = tools.ReviewReadSet(ctx, cmd.String("directory"), specOptional(cmd, "read-set"), specOptional(cmd, "read-set-file"), entry.name == "synthesize")
				if err != nil {
					return err
				}
			}
			c, err := configuredGateway()
			if err != nil {
				return err
			}
			opts := gatewayclient.ArtifactMutationOptions{IdempotencyKey: cmd.String("idempotency-key"), WorkflowRunID: cmd.String("workflow-run-id")}
			actor := specOptional(cmd, "actor-display-name")
			format := cmd.String("body-format")
			id := cmd.Args().Get(0)
			run := cmd.Args().Get(1)
			var raw []byte
			var label string
			switch entry.name {
			case "create":
				var out *gatewayclient.ArtifactMutation[gatewayclient.ReviewCreated]
				out, err = c.CreateDesignReview(ctx, project, *origin, gatewayclient.ReviewCreateInput{Title: cmd.String("title"), Labels: cmd.StringSlice("label"), Body: body, BodyFormat: &format, SourceArtifactID: specOptional(cmd, "source-artifact-id"), SourceArtifactVersionID: specOptional(cmd, "source-artifact-version-id"), ActorDisplayName: actor}, opts)
				if err == nil {
					raw = out.Raw
				}
				label = "created design review"
			case "start-round":
				var out *gatewayclient.ArtifactMutation[gatewayclient.ReviewRound]
				out, err = c.StartDesignReviewRound(ctx, project, id, *origin, gatewayclient.ReviewRoundInput{SourceArtifactVersionID: cmd.String("source-artifact-version-id"), RoundID: specOptional(cmd, "round-id"), ParticipantActorIDs: cmd.StringSlice("participant-actor-id"), ReadSet: set, ActorDisplayName: actor}, opts)
				if err == nil {
					raw = out.Raw
				}
				label = "started design review round"
			case "contribute":
				var out *gatewayclient.ArtifactMutation[storage.ArtifactContribution]
				out, err = c.ContributeDesignReview(ctx, project, id, run, *origin, gatewayclient.ReviewContributionInput{Phase: cmd.String("phase"), Role: specOptional(cmd, "role"), ReviewedVersionID: specOptional(cmd, "reviewed-version-id"), ReadSet: set, BodyFormat: &format, Body: *body, ActorDisplayName: actor}, opts)
				if err == nil {
					raw = out.Raw
				}
				label = "added design review contribution"
			case "synthesize":
				create := !cmd.Bool("no-create-version")
				var out *gatewayclient.ArtifactMutation[gatewayclient.ReviewSynthesis]
				out, err = c.SynthesizeDesignReview(ctx, project, id, run, *origin, gatewayclient.ReviewSynthesisInput{ReviewedVersionID: specOptional(cmd, "reviewed-version-id"), ReadSet: set, BodyFormat: &format, Body: *body, CreateVersion: &create, VersionLabel: specOptional(cmd, "version-label"), ActorDisplayName: actor}, opts)
				if err == nil {
					raw = out.Raw
				}
				label = "synthesized design review"
			case "state":
				var out *gatewayclient.ArtifactMutation[gatewayclient.ReviewState]
				out, err = c.SetDesignReviewState(ctx, project, id, *origin, gatewayclient.ReviewStateInput{LifecycleState: specOptional(cmd, "lifecycle-state"), ReviewState: specOptional(cmd, "review-state"), Note: specOptional(cmd, "note"), ActorDisplayName: actor}, opts)
				if err == nil {
					raw = out.Raw
				}
				label = "updated design review state"
			case "contributions":
				var out *gatewayclient.ArtifactRead[[]storage.ArtifactContribution]
				out, err = c.DesignReviewContributions(ctx, project, id, *origin, storage.DesignReviewContributionFilter{RoundID: cmd.String("round-id"), Phase: cmd.String("phase"), Role: cmd.String("role"), ReviewedVersionID: cmd.String("reviewed-version-id"), ReadSetContains: cmd.String("read-set-contains")})
				if err == nil {
					raw = out.Raw
				}
			}
			if err != nil {
				return err
			}
			var output string
			if entry.name == "contributions" {
				output, err = tools.RenderReviewContributions(id, raw)
			} else {
				output, err = tools.RenderSpecMutation(label, raw)
			}
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.Writer, output)
			return err
		}})
	}
	return &cli.Command{Name: "reviews", Usage: "Manage bound-project design reviews", Commands: commands}
}

func toolsSessionCommand() *cli.Command {
	return &cli.Command{Name: "session", Usage: "Inspect live enrolled sessions for a gateway project", Flags: []cli.Flag{
		&cli.BoolFlag{Name: "peers", Usage: "List current enrolled sessions across machines"},
		&cli.BoolFlag{Name: "json", Usage: "Output JSON"},
		&cli.StringFlag{Name: "project", Usage: "Gateway project (defaults to the bound worker or Amux-owned checkout)"},
	}, Action: func(ctx context.Context, cmd *cli.Command) error {
		if err := noArguments(cmd); err != nil {
			return err
		}
		if !cmd.Bool("peers") {
			return fmt.Errorf("use --peers to list live enrolled sessions")
		}
		project, _, err := tools.NativeSessionContext(ctx, cmd.String("project"), "", false)
		if err != nil {
			return err
		}
		gateway, err := configuredGateway()
		if err != nil {
			return err
		}
		peers, err := tools.SessionPeers(ctx, gateway, project)
		if err != nil {
			return err
		}
		if cmd.Bool("json") {
			return writeMemoryJSON(cmd, peers)
		}
		_, err = fmt.Fprint(cmd.Writer, tools.RenderSessionPeers(project, peers))
		return err
	}}
}

// splitToolsShortValues rewrites a value attached to a short flag under
// `amux tools`, such as `grep -C1` or `grep -iC1`, into the separate form the
// command parser accepts. Every other argument is returned unchanged.
func splitToolsShortValues(root *cli.Command, args []string) []string {
	if len(args) == 0 {
		return args
	}
	lineage := []*cli.Command{root}
	lookup := func(name string) cli.Flag {
		// The selected command's aliases shadow inherited flags (for
		// example tree's depth -d shadows the root debug -d).
		for i := len(lineage) - 1; i >= 0; i-- {
			command := lineage[i]
			for _, flag := range command.Flags {
				for _, candidate := range flag.Names() {
					if candidate == name {
						return flag
					}
				}
			}
		}
		return nil
	}
	takesValue := func(flag cli.Flag) bool {
		valued, ok := flag.(interface{ TakesValue() bool })
		return ok && valued.TakesValue()
	}
	inTools := false
	result := append(make([]string, 0, len(args)+2), args[0])
	for i := 1; i < len(args); i++ {
		token := args[i]
		if token == "--" {
			return append(result, args[i:]...)
		}
		if !strings.HasPrefix(token, "-") || token == "-" {
			if sub := lineage[len(lineage)-1].Command(token); sub != nil {
				inTools = inTools || len(lineage) == 1 && sub.Name == "tools"
				lineage = append(lineage, sub)
			}
			result = append(result, token)
			continue
		}
		name, _, hasValue := strings.Cut(strings.TrimLeft(token, "-"), "=")
		// consumeValue keeps a separate flag value from being read as a flag.
		consumeValue := func() {
			if i+1 < len(args) {
				i++
				result = append(result, args[i])
			}
		}
		if flag := lookup(name); flag != nil {
			result = append(result, token)
			if takesValue(flag) && !hasValue {
				consumeValue()
			}
			continue
		}
		split := false
		if inTools && !hasValue && !strings.HasPrefix(token, "--") {
			for index, letter := range name {
				flag := lookup(string(letter))
				if flag == nil {
					break
				}
				if !takesValue(flag) {
					continue
				}
				end := index + len(string(letter))
				if end == len(name) {
					result = append(result, token)
					consumeValue()
				} else {
					result = append(result, "-"+name[:end], name[end:])
				}
				split = true
				break
			}
		}
		if !split {
			result = append(result, token)
		}
	}
	return result
}

func specIdentityFlags() []cli.Flag {
	return []cli.Flag{&cli.StringFlag{Name: "project", Usage: "Gateway project (defaults to the bound worker or Amux-owned checkout)"}, &cli.StringFlag{Name: "agent-id"}}
}
func specMutationFlags() []cli.Flag {
	return append(specIdentityFlags(), &cli.StringFlag{Name: "actor-display-name"}, &cli.StringFlag{Name: "idempotency-key"}, &cli.StringFlag{Name: "workflow-run-id"})
}
func specSourceFlags() []cli.Flag {
	return []cli.Flag{&cli.StringFlag{Name: "body"}, &cli.StringFlag{Name: "body-file"}, &cli.StringFlag{Name: "source-doc"}}
}
func specOptional(cmd *cli.Command, name string) *string {
	if !cmd.IsSet(name) {
		return nil
	}
	value := cmd.String(name)
	return &value
}
func toolsSpecsCommand() *cli.Command {
	commands := []*cli.Command{}
	importFlags := append(specMutationFlags(), specSourceFlags()...)
	importFlags = append(importFlags, &cli.StringFlag{Name: "title"}, &cli.StringSliceFlag{Name: "label"}, &cli.StringFlag{Name: "source-artifact-id"}, &cli.StringFlag{Name: "source-artifact-version-id"})
	versionFlags := append(specMutationFlags(), specSourceFlags()...)
	versionFlags = append(versionFlags, &cli.StringFlag{Name: "version-label"}, &cli.StringFlag{Name: "parent-version-id"})
	for _, entry := range []struct {
		name  string
		count int
		flags []cli.Flag
		args  string
	}{{"import", 1, importFlags, "<SPEC_DIR_OR_MANIFEST>"}, {"version", 2, versionFlags, "<ARTIFACT_ID> <SPEC_DIR_OR_MANIFEST>"}} {
		entry := entry
		commands = append(commands, &cli.Command{Name: entry.name, ArgsUsage: entry.args, Flags: entry.flags, Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := exactArguments(cmd, entry.count); err != nil {
				return err
			}
			project, origin, err := tools.NativeSessionContext(ctx, cmd.String("project"), cmd.String("agent-id"), true)
			if err != nil {
				return err
			}
			options := tools.SpecSourceOptions{Body: specOptional(cmd, "body"), BodyFile: specOptional(cmd, "body-file"), SourceDoc: specOptional(cmd, "source-doc")}
			if entry.name == "import" {
				options.Title = specOptional(cmd, "title")
			}
			source, err := tools.PrepareSpecSource(ctx, cmd.String("directory"), cmd.Args().Get(entry.count-1), options)
			if err != nil {
				return err
			}
			client, err := configuredGateway()
			if err != nil {
				return err
			}
			opts := gatewayclient.ArtifactMutationOptions{IdempotencyKey: cmd.String("idempotency-key"), WorkflowRunID: cmd.String("workflow-run-id")}
			var raw []byte
			var label string
			if entry.name == "import" {
				if err = tools.ValidateSpecTitle(source.Title); err != nil {
					return err
				}
				var result *gatewayclient.ArtifactMutation[gatewayclient.SpecImportData]
				result, err = client.ImportSpec(ctx, project, *origin, gatewayclient.SpecImportInput{Title: source.Title, Labels: cmd.StringSlice("label"), Body: &source.Body, Manifest: source.Manifest, FileBodies: source.FileBodies, SourceDoc: source.SourceDoc, SourceArtifactID: specOptional(cmd, "source-artifact-id"), SourceArtifactVersionID: specOptional(cmd, "source-artifact-version-id"), ActorDisplayName: specOptional(cmd, "actor-display-name")}, opts)
				if err == nil {
					raw = result.Raw
				}
				label = "imported spec"
			} else {
				result, e := client.VersionSpec(ctx, project, cmd.Args().First(), *origin, gatewayclient.SpecVersionInput{VersionLabel: specOptional(cmd, "version-label"), ParentVersionID: specOptional(cmd, "parent-version-id"), Body: &source.Body, Manifest: source.Manifest, FileBodies: source.FileBodies, SourceDoc: source.SourceDoc, ActorDisplayName: specOptional(cmd, "actor-display-name")}, opts)
				err = e
				if err == nil {
					raw = result.Raw
				}
				label = "versioned spec"
			}
			if err != nil {
				return err
			}
			output, err := tools.RenderSpecMutation(label, raw)
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.Writer, output)
			return err
		}})
	}
	commands = append(commands, &cli.Command{Name: "accept", ArgsUsage: "<ARTIFACT_ID> <VERSION_ID>", Flags: specMutationFlags(), Action: func(ctx context.Context, cmd *cli.Command) error {
		if err := exactArguments(cmd, 2); err != nil {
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
		result, err := client.AcceptSpec(ctx, project, cmd.Args().Get(0), *origin, gatewayclient.SpecAcceptInput{VersionID: cmd.Args().Get(1), ActorDisplayName: specOptional(cmd, "actor-display-name")}, gatewayclient.ArtifactMutationOptions{IdempotencyKey: cmd.String("idempotency-key"), WorkflowRunID: cmd.String("workflow-run-id")})
		if err != nil {
			return err
		}
		output, err := tools.RenderSpecMutation("accepted spec version", result.Raw)
		if err != nil {
			return err
		}
		_, err = io.WriteString(cmd.Writer, output)
		return err
	}})
	for _, entry := range []struct {
		name  string
		count int
		args  string
	}{{"manifest", 1, "<ARTIFACT_ID>"}, {"manifest-item", 2, "<ARTIFACT_ID> <MANIFEST_ITEM_ID>"}} {
		entry := entry
		flags := append(specIdentityFlags(), &cli.StringFlag{Name: "version-id"})
		commands = append(commands, &cli.Command{Name: entry.name, ArgsUsage: entry.args, Flags: flags, Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := exactArguments(cmd, entry.count); err != nil {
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
			var raw []byte
			label := "spec manifest"
			if entry.count == 1 {
				result, e := client.GetSpecManifest(ctx, project, cmd.Args().Get(0), cmd.String("version-id"), *origin)
				err = e
				if err == nil {
					raw = result.Raw
				}
			} else {
				result, e := client.GetSpecManifestItem(ctx, project, cmd.Args().Get(0), cmd.Args().Get(1), cmd.String("version-id"), *origin)
				err = e
				if err == nil {
					raw = result.Raw
				}
				label = "spec manifest item"
			}
			if err != nil {
				return err
			}
			output, err := tools.RenderSpecRead(label, raw)
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.Writer, output)
			return err
		}})
	}
	return &cli.Command{Name: "specs", Usage: "Import and inspect bound-project specifications", Commands: commands}
}

func toolsSyncCommand() *cli.Command {
	return &cli.Command{Name: "sync", Usage: "Synchronize skills, commands and agents with the gateway", Commands: []*cli.Command{
		{Name: "push", Usage: "Upload a skill, command or agent", ArgsUsage: "PATH", Flags: []cli.Flag{&cli.StringFlag{Name: "kind", Required: true}}, Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := exactArguments(cmd, 1); err != nil {
				return err
			}
			g, err := configuredGateway()
			if err != nil {
				return err
			}
			out, err := tools.SyncPush(ctx, g, cmd.String("directory"), cmd.Args().First(), cmd.String("kind"))
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.Writer, out)
			return err
		}},
		{Name: "pull", Usage: "Download a named resource into a directory", ArgsUsage: "NAME", Flags: []cli.Flag{&cli.StringFlag{Name: "destination"}}, Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := exactArguments(cmd, 1); err != nil {
				return err
			}
			g, err := configuredGateway()
			if err != nil {
				return err
			}
			out, err := tools.SyncPull(ctx, g, cmd.String("directory"), cmd.Args().First(), cmd.String("destination"))
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.Writer, out)
			return err
		}},
		{Name: "list", Usage: "List resources in the global gateway catalog", Flags: []cli.Flag{&cli.StringFlag{Name: "kind", Value: "all"}}, Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := noArguments(cmd); err != nil {
				return err
			}
			g, err := configuredGateway()
			if err != nil {
				return err
			}
			items, err := tools.SyncList(ctx, g, cmd.String("kind"))
			if err != nil {
				return err
			}
			return writeMemoryJSON(cmd, items)
		}},
		{Name: "delete", Usage: "Delete a named gateway resource", ArgsUsage: "NAME", Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := exactArguments(cmd, 1); err != nil {
				return err
			}
			g, err := configuredGateway()
			if err != nil {
				return err
			}
			if err = tools.SyncDelete(ctx, g, cmd.Args().First()); err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.Writer, "Deleted", cmd.Args().First())
			return err
		}},
		{Name: "all", Usage: "Sync immediate skill directories and Markdown commands plus ~/.agentic/agents or ~/.claude/agents", ArgsUsage: "[PATH]", Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() > 1 {
				return fmt.Errorf("unexpected argument %q", cmd.Args().Get(1))
			}
			g, err := configuredGateway()
			if err != nil {
				return err
			}
			out, opErr := tools.SyncAll(ctx, g, cmd.String("directory"), cmd.Args().First())
			if out != "" {
				if _, err = io.WriteString(cmd.Writer, out+"\n"); err != nil {
					return err
				}
			}
			return opErr
		}},
	}}
}

func textToolCommands() []*cli.Command {
	const regexLimits = "Nested classes and set-operation classes are unsupported; some negated Unicode classes inside a class and Unicode word boundaries on non-ASCII text are unsupported."
	return []*cli.Command{
		{
			Name: "grep", Usage: "Search checkout text",
			Description:               regexLimits,
			DisableSliceFlagSeparator: true,
			ArgsUsage:                 "PATTERN [PATH...]",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "project", Usage: "Gateway project for best-effort knowledge access counts"},
				&cli.BoolFlag{Name: "fixed", Usage: "Treat PATTERN as literal text"},
				&cli.BoolFlag{Name: "regex", Usage: "Use regular-expression matching (the default)"},
				&cli.StringFlag{Name: "pattern-file", Usage: "Read the pattern from a UTF-8 file"},
				&cli.BoolFlag{Name: "pattern-stdin", Usage: "Reserved stdin payload mode"},
				&cli.BoolFlag{Name: "ignore-case", Aliases: []string{"i"}, Usage: "Match without case sensitivity"},
				&cli.BoolFlag{Name: "recursive", Aliases: []string{"R", "r", "dereference-recursive"}, Hidden: true},
				&cli.BoolFlag{Name: "line-number", Aliases: []string{"n"}, Hidden: true},
				&cli.StringSliceFlag{Name: "include", Usage: "Include paths matching GLOB; repeatable"},
				&cli.StringSliceFlag{Name: "exclude", Usage: "Exclude paths matching GLOB; repeatable"},
				&cli.StringSliceFlag{Name: "glob", Usage: "Include paths matching GLOB; repeatable"},
				&cli.IntFlag{Name: "context", Aliases: []string{"C"}, Value: 0, Usage: "Show this many leading and trailing context lines"},
				&cli.IntFlag{Name: "before-context", Aliases: []string{"B"}, Usage: "Show this many leading context lines"},
				&cli.IntFlag{Name: "after-context", Aliases: []string{"A"}, Usage: "Show this many trailing context lines"},
				&cli.BoolFlag{Name: "count", Aliases: []string{"c"}, Usage: "Print per-file match counts"},
				&cli.BoolFlag{Name: "files-with-matches", Aliases: []string{"l"}, Usage: "Print only paths with matches"},
				&cli.BoolFlag{Name: "files-without-match", Aliases: []string{"L"}, Usage: "Print only paths without matches"},
				&cli.BoolFlag{Name: "paths-only", Usage: "Print matching paths"},
				&cli.BoolFlag{Name: "null", Aliases: []string{"0"}, Usage: "NUL-delimit paths in path-only modes"},
				&cli.IntFlag{Name: "limit", Value: 1000, Usage: "Maximum output records"},
				&cli.IntFlag{Name: "skip", Value: 0, Usage: "Skip this many output records"},
			},
			Action: runToolsGrep,
		},
		{
			Name: "sed", Usage: "Preview or rewrite checkout text",
			Description:               regexLimits,
			DisableSliceFlagSeparator: true,
			ArgsUsage:                 "[EXPRESSION] [PATH...]",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "regex", Usage: "Use this regex pattern (requires --replace)"},
				&cli.StringFlag{Name: "replace", Usage: "Replacement text for --regex"},
				&cli.StringFlag{Name: "pattern-file", Usage: "Read the pattern from a UTF-8 file"},
				&cli.StringFlag{Name: "replacement-file", Usage: "Read the replacement from a UTF-8 file"},
				&cli.BoolFlag{Name: "pattern-stdin", Usage: "Reserved stdin payload mode"},
				&cli.BoolFlag{Name: "replacement-stdin", Usage: "Reserved stdin payload mode"},
				&cli.BoolFlag{Name: "fixed", Usage: "Use the first two operands as literal OLD and NEW, followed by paths"},
				&cli.BoolFlag{Name: "ignore-case", Aliases: []string{"i"}, Usage: "Match without case sensitivity"},
				&cli.BoolFlag{Name: "global", Aliases: []string{"g"}, Usage: "Replace every match per line"},
				&cli.StringSliceFlag{Name: "include", Usage: "Include paths matching GLOB; repeatable"},
				&cli.StringSliceFlag{Name: "exclude", Usage: "Exclude paths matching GLOB; repeatable"},
				&cli.StringSliceFlag{Name: "glob", Usage: "Include paths matching GLOB; repeatable"},
				&cli.StringFlag{Name: "line", Usage: "Inclusive 1-based line range: START:END, START:, or :END"},
				&cli.BoolFlag{Name: "preview", Usage: "Preview only (the default)"},
				&cli.BoolFlag{Name: "write", Usage: "Apply replacements to files"},
				&cli.IntFlag{Name: "limit", Value: 1000, Usage: "Maximum output records"},
				&cli.IntFlag{Name: "skip", Value: 0, Usage: "Skip this many output records"},
				&cli.BoolFlag{Name: "quiet", Aliases: []string{"n", "silent"}, Usage: "Read-only Np or N,Mp line selection"},
			},
			Action: runToolsSed,
		},
	}
}

func runToolsGrep(ctx context.Context, cmd *cli.Command) error {
	args := cmd.Args().Slice()
	if cmd.Bool("fixed") && cmd.Bool("regex") {
		return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --fixed and --regex conflict"))
	}
	if cmd.IsSet("pattern-file") && len(args) > 0 {
		return writeTextOperationError(cmd, fmt.Errorf("error: the argument '--pattern-file <FILE>' cannot be used with '[PATTERN]'\n\nUsage: %s --pattern-file <FILE> [PATTERN] [PATHS]...\n\nFor more information, try '--help'.", cmd.FullName()))
	}
	if cmd.Bool("pattern-stdin") {
		return writeTextOperationError(cmd, fmt.Errorf("error: unsupported: stdin payload modes are deferred"))
	}
	var pattern string
	var paths []string
	if cmd.IsSet("pattern-file") {
		var err error
		pattern, err = readTextPayload(ctx, cmd, "pattern-file", false)
		if err != nil {
			return writeTextOperationError(cmd, err)
		}
	} else {
		if len(args) == 0 {
			return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: missing pattern"))
		}
		pattern, paths = args[0], args[1:]
	}
	include := append([]string(nil), cmd.StringSlice("include")...)
	include = append(include, cmd.StringSlice("glob")...)
	before, after := cmd.Int("context"), cmd.Int("context")
	if cmd.IsSet("before-context") {
		before = cmd.Int("before-context")
	}
	if cmd.IsSet("after-context") {
		after = cmd.Int("after-context")
	}
	result, err := tools.Grep(ctx, cmd.String("directory"), pattern, tools.GrepOptions{
		TextTargets: tools.TextTargets{
			Paths: paths, Include: include, Exclude: cmd.StringSlice("exclude"),
			Limit: cmd.Int("limit"), Skip: cmd.Int("skip"),
		},
		Input: cmd.Reader, Fixed: cmd.Bool("fixed"), IgnoreCase: cmd.Bool("ignore-case"),
		Count: cmd.Bool("count"), FilesWithMatches: cmd.Bool("files-with-matches"),
		FilesWithoutMatch: cmd.Bool("files-without-match"), PathsOnly: cmd.Bool("paths-only"),
		Null: cmd.Bool("null"), Before: before, After: after,
	})
	if err != nil {
		return writeTextOperationError(cmd, err)
	}
	if len(result.AccessPaths) > 0 && cmd.IsSet("project") && strings.TrimSpace(cmd.String("project")) != "" {
		if gateway, gatewayErr := optionalToolsGateway(cmd); gatewayErr == nil && gateway != nil {
			tools.ObserveKnowledgePaths(ctx, gateway, cmd.String("project"), cmd.String("directory"), result.AccessPaths)
		}
	}
	return writeTextResult(cmd, result)
}

func runToolsSed(ctx context.Context, cmd *cli.Command) error {
	args := cmd.Args().Slice()
	if cmd.IsSet("replace") && cmd.IsSet("replacement-file") {
		usage := "Usage: " + cmd.FullName()
		if cmd.IsSet("regex") {
			usage += " --regex <PATTERN>"
		}
		if cmd.IsSet("pattern-file") {
			usage += " --pattern-file <FILE>"
		}
		usage += " --replace <REPLACEMENT>"
		if len(args) > 0 {
			usage += " <EXPRESSION>"
		} else {
			usage += " [EXPRESSION]"
		}
		if len(args) > 1 {
			usage += " <PATHS>..."
		} else {
			usage += " [PATHS]..."
		}
		return writeTextOperationError(cmd, fmt.Errorf("error: the argument '--replace <REPLACEMENT>' cannot be used with '--replacement-file <FILE>'\n\n%s\n\nFor more information, try '--help'.", usage))
	}
	if cmd.Bool("preview") && cmd.Bool("write") {
		return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --preview conflicts with --write"))
	}
	if cmd.Bool("quiet") {
		if len(args) == 0 {
			return writeTextOperationError(cmd, fmt.Errorf("error: unsupported: missing read-only line script"))
		}
		result, err := tools.SedPrint(ctx, cmd.String("directory"), args[1:], args[0])
		if err != nil {
			return writeTextOperationError(cmd, err)
		}
		return writeTextResult(cmd, result)
	}
	line := cmd.String("line")
	if line != "" && !cmd.Bool("write") && !cmd.Bool("fixed") && !cmd.IsSet("regex") && !cmd.IsSet("pattern-file") && !cmd.Bool("pattern-stdin") && (len(args) == 0 || !tools.LooksLikeSedExpression(args[0])) {
		result, err := tools.SedRead(ctx, cmd.String("directory"), args, line)
		if err != nil {
			return writeTextOperationError(cmd, err)
		}
		return writeTextResult(cmd, result)
	}
	if cmd.Bool("write") {
		paths := args
		if cmd.Bool("fixed") {
			if len(paths) >= 2 {
				paths = paths[2:]
			} else {
				paths = nil
			}
		} else if !cmd.IsSet("regex") && !cmd.IsSet("pattern-file") && !cmd.Bool("pattern-stdin") && len(paths) > 0 {
			paths = paths[1:]
		}
		for _, path := range paths {
			if path == "-" {
				return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --write cannot target stdin"))
			}
		}
	}
	if cmd.Bool("pattern-stdin") || cmd.Bool("replacement-stdin") {
		return writeTextOperationError(cmd, fmt.Errorf("error: unsupported: stdin payload modes are deferred"))
	}

	targets := tools.TextTargets{
		Include: append(append([]string(nil), cmd.StringSlice("include")...), cmd.StringSlice("glob")...),
		Exclude: cmd.StringSlice("exclude"), Limit: cmd.Int("limit"), Skip: cmd.Int("skip"),
	}
	if cmd.Bool("fixed") {
		if cmd.IsSet("pattern-file") {
			return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --pattern-file conflicts with other payload channels"))
		}
		if cmd.IsSet("regex") || cmd.IsSet("replace") {
			return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --fixed conflicts with --regex/--replace"))
		}
		if len(args) < 2 {
			return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --fixed requires OLD and NEW"))
		}
		targets.Paths = args[2:]
		return runSedReplacement(ctx, cmd, targets, args[0], args[1], true, false, false)
	}
	if cmd.IsSet("regex") || cmd.IsSet("pattern-file") {
		var pattern, replacement string
		if cmd.IsSet("regex") {
			if !cmd.IsSet("replace") && !cmd.IsSet("replacement-file") {
				return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --regex requires --replace or --replacement-file"))
			}
			pattern = cmd.String("regex")
		} else {
			var err error
			pattern, err = readTextPayload(ctx, cmd, "pattern-file", true)
			if err != nil {
				return writeTextOperationError(cmd, err)
			}
			if !cmd.IsSet("replace") && !cmd.IsSet("replacement-file") {
				return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --pattern-file requires --replace or --replacement-file"))
			}
		}
		if cmd.IsSet("replace") && cmd.IsSet("replacement-file") {
			return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --replace and --replacement-file conflict"))
		}
		if cmd.IsSet("replacement-file") {
			var err error
			replacement, err = readTextPayload(ctx, cmd, "replacement-file", true)
			if err != nil {
				return writeTextOperationError(cmd, err)
			}
		} else {
			replacement = cmd.String("replace")
		}
		if cmd.IsSet("regex") && cmd.IsSet("pattern-file") {
			return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --pattern-file conflicts with other payload channels"))
		}
		targets.Paths = args
		return runSedReplacement(ctx, cmd, targets, pattern, replacement, false, false, false)
	}

	if len(args) == 0 {
		return writeTextOperationError(cmd, fmt.Errorf("error: invalid-expression: missing expression"))
	}
	pattern, replacement, expressionGlobal, expressionIgnoreCase, err := tools.ParseSedExpression(args[0])
	if err != nil {
		return writeTextOperationError(cmd, err)
	}
	targets.Paths = args[1:]
	return runSedReplacement(ctx, cmd, targets, pattern, replacement, false, expressionGlobal, expressionIgnoreCase)
}

func readTextPayload(ctx context.Context, cmd *cli.Command, field string, detailed bool) (string, error) {
	path := cmd.String(field)
	value, err := tools.TextPayload(ctx, cmd.String("directory"), path)
	if err == nil {
		return value, nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "", err
	}
	message := fmt.Sprintf("error: invalid-input: %s is not valid UTF-8: %s", field, path)
	if detailed {
		reason := err.Error()
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			reason = pathErr.Err.Error()
			var number syscall.Errno
			if errors.As(pathErr.Err, &number) {
				reason = fmt.Sprintf("%s (os error %d)", strings.ToUpper(reason[:1])+reason[1:], number)
			}
		}
		message += " (" + reason + ")"
	}
	return "", errors.New(message)
}

func runSedReplacement(ctx context.Context, cmd *cli.Command, targets tools.TextTargets, pattern, replacement string, fixed, expressionGlobal, expressionIgnoreCase bool) error {
	result, err := tools.Sed(ctx, cmd.String("directory"), pattern, replacement, tools.SedOptions{
		TextTargets: targets, Fixed: fixed,
		IgnoreCase: expressionIgnoreCase || cmd.Bool("ignore-case"),
		Global:     expressionGlobal || cmd.Bool("global"), Write: cmd.Bool("write"), Line: cmd.String("line"),
	})
	if err != nil {
		return writeTextOperationError(cmd, err)
	}
	return writeTextResult(cmd, result)
}

func writeTextResult(cmd *cli.Command, result tools.TextResult) error {
	if _, err := io.WriteString(cmd.Writer, result.Output); err != nil {
		return err
	}
	if result.ExitCode != 0 {
		return cli.Exit("", result.ExitCode)
	}
	return nil
}

func writeTextOperationError(cmd *cli.Command, err error) error {
	if _, writeErr := fmt.Fprintln(cmd.ErrWriter, err); writeErr != nil {
		return writeErr
	}
	return cli.Exit("", 2)
}
