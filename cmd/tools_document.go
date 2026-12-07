package main

import (
	"context"
	"io"

	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

// toolsDocument dispatches a selected existing path before consulting the
// gateway. A virtual document requires an explicit stable project binding.
func toolsDocument(ctx context.Context, cmd *cli.Command, operation, target, option string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	directory, project := cmd.String("directory"), cmd.String("project")
	var output string
	var err error
	if tools.CheckoutTargetExists(directory, target) || project == "" {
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
		gateway, connectErr := configuredGateway()
		if connectErr != nil {
			return connectErr
		}
		snapshot, err = tools.LoadKnowledgeSnapshot(ctx, gateway, project, directory, nil)
		if err != nil {
			return err
		}
		switch operation {
		case "read":
			output, err = snapshot.ReadDocument(target, option)
		case "outline":
			output, err = snapshot.OutlineDocument(target)
		case "section":
			output, err = snapshot.SectionDocument(target, option)
		}
	}
	if err != nil {
		return err
	}
	_, err = io.WriteString(cmd.Writer, output)
	return err
}
