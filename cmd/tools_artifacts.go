package main

import (
	"context"
	"fmt"
	"io"

	client "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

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
