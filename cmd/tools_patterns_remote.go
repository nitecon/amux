package main

import (
	"context"
	"errors"
	"net/http"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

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
