package main

import (
	"fmt"
	"strings"

	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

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
