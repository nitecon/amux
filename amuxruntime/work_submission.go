package amuxruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/worksubmission"
	"github.com/urfave/cli/v3"
)

func submissionPreferencesPath(override, configuredEnv string) (string, error) {
	return worksubmission.OptionalPreferencesPath(override, configuredEnv)
}

func runTaskSubmitWork(ctx context.Context, client *gatewayclient.Client, project string, goal *string, origin *agent.Origin, args []string, preferencesPath string, stdout, stderr io.Writer) error {
	flags := commandFlags("tasks submit-work", stderr)
	directory := new(string)
	flags.Flags = append(flags.Flags, &cli.StringFlag{Name: "directory", Value: "", Usage: "explicit checkout directory to submit from (required)", Destination: directory})
	resume := new(string)
	integrate := new(bool)
	flags.Flags = append(flags.Flags, &cli.BoolFlag{Name: "integrate", Usage: "publish approved integration for the task UUID", Destination: integrate})
	flags.Flags = append(flags.Flags, &cli.StringFlag{Name: "resume-commit", Value: "", Usage: "publish this existing task commit without committing files again", Destination: resume})
	pathsFile := new(string)
	flags.Flags = append(flags.Flags, &cli.StringFlag{Name: "paths-file", Value: "", Usage: "JSON array of exact changed paths, for lists too large for command-line arguments", Destination: pathsFile})
	pos, err := parseOperation(ctx, flags, args)
	if err != nil {
		return err
	}
	if (*integrate && len(pos) != 1) || (!*integrate && len(pos) < 2) || *directory == "" {
		return fmt.Errorf("usage: tasks submit-work --directory CHECKOUT [--resume-commit SHA] [--paths-file JSON] TASK_UUID MESSAGE [PATHS...] (or --integrate TASK_UUID)")
	}
	if origin == nil {
		return fmt.Errorf("tasks submit-work requires a complete native agent origin")
	}
	if err := worksubmission.ValidateRoot(*directory); err != nil {
		return err
	}
	input := worksubmission.Input{
		Project: project, Root: *directory, TaskID: pos[0], PathsFile: *pathsFile,
		ResumeCommit: *resume, Integrate: *integrate, Origin: origin, Goal: goal,
	}
	if !*integrate {
		input.Message, input.Paths = pos[1], pos[2:]
	}
	receipt, err := worksubmission.SubmitTask(ctx, client, input, preferencesPath)
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(receipt)
}
