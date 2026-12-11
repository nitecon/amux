package main

import (
	"context"
	"fmt"
	"io"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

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
			version, state := &cli.StringFlag{Name: "version", Usage: "Pattern version: draft, latest, or superseded"}, &cli.StringFlag{Name: "state", Usage: "Pattern state: active or archived"}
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
			version, state := &cli.StringFlag{Name: "version", Usage: "Pattern version: draft, latest, or superseded"}, &cli.StringFlag{Name: "state", Usage: "Pattern state: active or archived"}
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
			_, origin, err := tools.NativeSessionContext("", cmd.String("agent-id"), true)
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
