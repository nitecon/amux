package main

import (
	"context"
	"io"

	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

// toolsDocument dispatches an existing path before resolving virtual knowledge.
func toolsDocument(ctx context.Context, cmd *cli.Command, operation, target, option string) error {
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
		snapshot, err = tools.LoadKnowledgeSnapshot(ctx, gateway, project, directory, nil)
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
			tools.ObserveKnowledgePaths(ctx, gateway, project, directory, []string{target})
		}
	}
	_, err = io.WriteString(cmd.Writer, output)
	return err
}
