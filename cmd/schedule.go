package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/nitecon/amux/config"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/urfave/cli/v3"
)

// scheduleCommand manages saved tasks that the server starts on a cron
// schedule. Every subcommand prints JSON on stdout.
func scheduleCommand() *cli.Command {
	// Each subcommand gets its own flag values.
	project := func() cli.Flag { return &cli.StringFlag{Name: "project", Required: true, Usage: "Project ident"} }
	name := func() cli.Flag {
		return &cli.StringFlag{Name: "name", Required: true, Usage: "Schedule name, unique in the project"}
	}
	action := func(run func(context.Context, *cli.Command, *gatewayclient.Client) (any, error)) cli.ActionFunc {
		return func(ctx context.Context, cmd *cli.Command) error {
			if err := noArguments(cmd); err != nil {
				return err
			}
			path, err := config.DefaultClientPath()
			if err != nil {
				return err
			}
			if err := config.LoadClient(path); err != nil {
				return err
			}
			client, err := gatewayclient.FromConfig()
			if err != nil {
				return err
			}
			result, err := run(ctx, cmd, client)
			if err != nil {
				return err
			}
			encoder := json.NewEncoder(cmd.Writer)
			encoder.SetIndent("", "  ")
			return encoder.Encode(result)
		}
	}
	setEnabled := func(enabled bool) cli.ActionFunc {
		return action(func(ctx context.Context, cmd *cli.Command, client *gatewayclient.Client) (any, error) {
			return client.SetTaskScheduleEnabled(ctx, cmd.String("project"), cmd.String("name"), enabled)
		})
	}
	return &cli.Command{Name: "schedule", Usage: "Start saved tasks on a cron schedule", Commands: []*cli.Command{{
		Name: "add", Usage: "Save a task and start a new copy at each cron occurrence",
		Flags: []cli.Flag{project(), name(),
			&cli.StringFlag{Name: "cron", Required: true, Usage: "Five-field cron expression or a descriptor such as @hourly"},
			&cli.StringFlag{Name: "timezone", Value: "UTC", Usage: "IANA timezone for the cron expression"},
			&cli.StringFlag{Name: "title", Required: true, Usage: "Title of each started task"},
			&cli.StringFlag{Name: "specification", Usage: "Specification of each started task"},
			&cli.StringFlag{Name: "specification-file", Usage: "Read the specification from FILE"},
			&cli.StringSliceFlag{Name: "label", Usage: "Task label, such as os:linux; repeat for more"},
		},
		Action: action(func(ctx context.Context, cmd *cli.Command, client *gatewayclient.Client) (any, error) {
			specification := cmd.String("specification")
			if file := cmd.String("specification-file"); file != "" {
				if specification != "" {
					return nil, fmt.Errorf("use either --specification or --specification-file")
				}
				raw, err := os.ReadFile(file)
				if err != nil {
					return nil, err
				}
				specification = string(raw)
			}
			return client.CreateTaskSchedule(ctx, cmd.String("project"), storage.TaskScheduleInput{
				Name: cmd.String("name"), Cron: cmd.String("cron"), Timezone: cmd.String("timezone"),
				Title: cmd.String("title"), Specification: specification, Labels: cmd.StringSlice("label"),
			})
		}),
	}, {
		Name: "list", Usage: "List the project's schedules", Flags: []cli.Flag{project()},
		Action: action(func(ctx context.Context, cmd *cli.Command, client *gatewayclient.Client) (any, error) {
			return client.TaskSchedules(ctx, cmd.String("project"))
		}),
	}, {
		Name: "pause", Usage: "Stop starting tasks until resumed", Flags: []cli.Flag{project(), name()}, Action: setEnabled(false),
	}, {
		Name: "resume", Usage: "Continue from the next occurrence", Flags: []cli.Flag{project(), name()}, Action: setEnabled(true),
	}, {
		Name: "remove", Usage: "Delete a schedule and its run records; started tasks are kept", Flags: []cli.Flag{project(), name()},
		Action: action(func(ctx context.Context, cmd *cli.Command, client *gatewayclient.Client) (any, error) {
			return map[string]bool{"deleted": true}, client.DeleteTaskSchedule(ctx, cmd.String("project"), cmd.String("name"))
		}),
	}, {
		Name: "runs", Usage: "Show recent occurrences, newest first, with each started task's status",
		Flags: []cli.Flag{project(), name(), &cli.IntFlag{Name: "limit", Value: 20, Usage: "Occurrences to show, up to 500"}},
		Action: action(func(ctx context.Context, cmd *cli.Command, client *gatewayclient.Client) (any, error) {
			return client.TaskScheduleRuns(ctx, cmd.String("project"), cmd.String("name"), cmd.Int("limit"))
		}),
	}}}
}
