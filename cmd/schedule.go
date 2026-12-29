package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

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
			client, err := loadCommandGateway()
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
	specification := func(cmd *cli.Command) (string, error) {
		text := cmd.String("specification")
		file := cmd.String("specification-file")
		if file == "" {
			return text, nil
		}
		if text != "" {
			return "", fmt.Errorf("use either --specification or --specification-file")
		}
		raw, err := os.ReadFile(file)
		return string(raw), err
	}
	hostname := func() cli.Flag {
		return &cli.StringFlag{Name: "hostname", Usage: "Only this machine takes the started tasks; empty for any machine"}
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
			hostname(),
		},
		Action: action(func(ctx context.Context, cmd *cli.Command, client *gatewayclient.Client) (any, error) {
			specification, err := specification(cmd)
			if err != nil {
				return nil, err
			}
			return client.CreateTaskSchedule(ctx, cmd.String("project"), storage.TaskScheduleInput{
				Name: cmd.String("name"), Cron: cmd.String("cron"), Timezone: cmd.String("timezone"),
				Title: cmd.String("title"), Specification: specification, Labels: cmd.StringSlice("label"), Hostname: cmd.String("hostname"),
			})
		}),
	}, {
		Name: "update", Usage: "Change a schedule in place; only the given flags change",
		Flags: []cli.Flag{project(), name(),
			&cli.StringFlag{Name: "cron", Usage: "Five-field cron expression or a descriptor such as @hourly"},
			&cli.StringFlag{Name: "timezone", Usage: "IANA timezone for the cron expression"},
			&cli.StringFlag{Name: "title", Usage: "Title of each started task"},
			&cli.StringFlag{Name: "specification", Usage: "Specification of each started task"},
			&cli.StringFlag{Name: "specification-file", Usage: "Read the specification from FILE"},
			&cli.StringSliceFlag{Name: "label", Usage: "Task label, such as os:linux; the given labels replace the saved ones; one empty --label removes them all"},
			hostname(),
		},
		Action: action(func(ctx context.Context, cmd *cli.Command, client *gatewayclient.Client) (any, error) {
			var update storage.TaskScheduleUpdate
			for flag, target := range map[string]**string{"cron": &update.Cron, "timezone": &update.Timezone, "title": &update.Title, "hostname": &update.Hostname} {
				if cmd.IsSet(flag) {
					value := cmd.String(flag)
					*target = &value
				}
			}
			if cmd.IsSet("specification") || cmd.IsSet("specification-file") {
				text, err := specification(cmd)
				if err != nil {
					return nil, err
				}
				update.Specification = &text
			}
			if cmd.IsSet("label") {
				labels := cmd.StringSlice("label")
				// A sole empty label removes every saved label.
				if len(labels) == 1 && labels[0] == "" {
					labels = []string{}
				}
				update.Labels = &labels
			}
			if update == (storage.TaskScheduleUpdate{}) {
				return nil, fmt.Errorf("give at least one of --cron, --timezone, --title, --specification, --specification-file, --label or --hostname")
			}
			return client.UpdateTaskSchedule(ctx, cmd.String("project"), cmd.String("name"), update)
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
