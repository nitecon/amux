package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/worktrees"
	"github.com/urfave/cli/v3"
)

// tasksCommand exposes the desktop's task operations to the enrolled human
// caller. Every subcommand prints JSON on stdout.
func tasksCommand() *cli.Command {
	// Each subcommand gets its own flag value.
	project := func() cli.Flag {
		return &cli.StringFlag{Name: "project", Usage: "Gateway project (defaults to AMUX_GATEWAY_PROJECT, then the Amux-owned checkout or task worktree containing the working directory)"}
	}
	// action checks the operand count, opens the configured gateway, and
	// resolves the project unless the subcommand spans projects.
	action := func(arguments int, needsProject bool, run func(context.Context, *cli.Command, *gatewayclient.Client, string) (any, error)) cli.ActionFunc {
		return func(ctx context.Context, cmd *cli.Command) error {
			if err := exactArguments(cmd, arguments); err != nil {
				return err
			}
			selected := ""
			if needsProject {
				var err error
				if selected, err = worktrees.ResolveProject(ctx, cmd.String("project")); err != nil {
					return err
				}
			}
			client, err := configuredGateway()
			if err != nil {
				return err
			}
			result, err := run(ctx, cmd, client, selected)
			if err != nil {
				return err
			}
			encoder := json.NewEncoder(cmd.Writer)
			encoder.SetIndent("", "  ")
			return encoder.Encode(result)
		}
	}
	return &cli.Command{
		Name:  "tasks",
		Usage: "Manage gateway tasks as the enrolled human caller",
		Before: func(ctx context.Context, cmd *cli.Command) (context.Context, error) {
			// A bound worker acts through its agent task tools, which carry
			// its identity. These commands would act as the human instead.
			for _, name := range []string{"AMUX_AGENT_SESSION_ID", "AMUX_AGENT_INSTANCE_ID"} {
				if os.Getenv(name) != "" {
					return ctx, fmt.Errorf("amux tasks acts as the human caller and is not available in a bound Amux worker (%s is set); use the agent task tools", name)
				}
			}
			return ctx, nil
		},
		Commands: []*cli.Command{{
			Name: "list", Usage: "List the project's tasks",
			Flags: []cli.Flag{project(), &cli.StringSliceFlag{Name: "status", Usage: "Only tasks in this status; repeat for more"}},
			Action: action(0, true, func(ctx context.Context, cmd *cli.Command, client *gatewayclient.Client, project string) (any, error) {
				return client.Tasks(ctx, project, cmd.StringSlice("status"))
			}),
		}, {
			Name: "get", Usage: "Show a task with its specification and comments", ArgsUsage: "ID",
			Flags: []cli.Flag{project()},
			Action: action(1, true, func(ctx context.Context, cmd *cli.Command, client *gatewayclient.Client, project string) (any, error) {
				return client.TaskDetail(ctx, project, cmd.Args().First())
			}),
		}, {
			Name: "create", Usage: "Create a task", ArgsUsage: "TITLE",
			Flags: []cli.Flag{project(),
				&cli.StringFlag{Name: "specification", Usage: "Task specification"},
				&cli.StringFlag{Name: "specification-file", Usage: "Read the specification from FILE"},
				&cli.StringFlag{Name: "parent", Usage: "Parent task ID"},
				&cli.StringFlag{Name: "goal", Usage: "Goal the task belongs to"},
				&cli.StringSliceFlag{Name: "label", Usage: "Task label, such as os:linux; repeat for more"},
			},
			Action: action(1, true, func(ctx context.Context, cmd *cli.Command, client *gatewayclient.Client, project string) (any, error) {
				input := gatewayclient.TaskCreateInput{Title: cmd.Args().First(), Labels: cmd.StringSlice("label")}
				specification := cmd.String("specification")
				if file := cmd.String("specification-file"); file != "" {
					if specification != "" {
						return nil, fmt.Errorf("--specification and --specification-file cannot be combined")
					}
					content, err := os.ReadFile(file)
					if err != nil {
						return nil, err
					}
					specification = string(content)
				}
				if specification != "" {
					input.Specification = &specification
				}
				if parent := cmd.String("parent"); parent != "" {
					input.ParentID = &parent
				}
				if goal := cmd.String("goal"); goal != "" {
					input.Goal, _ = json.Marshal(goal)
				}
				return client.CreateTask(ctx, project, input)
			}),
		}, {
			Name: "comment", Usage: "Add a comment to a task", ArgsUsage: "ID CONTENT",
			Flags: []cli.Flag{project()},
			Action: action(2, true, func(ctx context.Context, cmd *cli.Command, client *gatewayclient.Client, project string) (any, error) {
				return client.AddTaskComment(ctx, project, cmd.Args().Get(0), cmd.Args().Get(1))
			}),
		}, {
			Name: "questions", Usage: "List unanswered agent questions in every project",
			Action: action(0, false, func(ctx context.Context, _ *cli.Command, client *gatewayclient.Client, _ string) (any, error) {
				return client.OpenTaskQuestions(ctx)
			}),
		}, {
			Name: "answer", Usage: "Answer an open agent question", ArgsUsage: "QUESTION_ID CONTENT",
			Action: action(2, false, func(ctx context.Context, cmd *cli.Command, client *gatewayclient.Client, _ string) (any, error) {
				questions, err := client.OpenTaskQuestions(ctx)
				if err != nil {
					return nil, err
				}
				for _, question := range questions {
					if question.ID == cmd.Args().Get(0) {
						return client.AnswerTaskQuestion(ctx, question.ProjectIdent, question.TaskID, question.ID, question.Question, cmd.Args().Get(1))
					}
				}
				return nil, fmt.Errorf("no open question %q; list them with amux tasks questions", cmd.Args().Get(0))
			}),
		}, {
			Name: "park", Usage: "Move a queued or in-progress task to user review", ArgsUsage: "ID DECISION",
			Flags: []cli.Flag{project()},
			Action: action(2, true, func(ctx context.Context, cmd *cli.Command, client *gatewayclient.Client, project string) (any, error) {
				return client.ParkTask(ctx, project, cmd.Args().Get(0), cmd.Args().Get(1))
			}),
		}, {
			Name: "resume", Usage: "Return a task in user review to the queue", ArgsUsage: "ID",
			Flags: []cli.Flag{project()},
			Action: action(1, true, func(ctx context.Context, cmd *cli.Command, client *gatewayclient.Client, project string) (any, error) {
				return client.ResumeTask(ctx, project, cmd.Args().First())
			}),
		}, {
			Name: "close", Usage: "Close a task", ArgsUsage: "ID",
			Flags: []cli.Flag{project()},
			Action: action(1, true, func(ctx context.Context, cmd *cli.Command, client *gatewayclient.Client, project string) (any, error) {
				return client.CloseTask(ctx, project, cmd.Args().First())
			}),
		}, {
			Name: "agents", Usage: "List agent presence for the project",
			Flags: []cli.Flag{project()},
			Action: action(0, true, func(ctx context.Context, _ *cli.Command, client *gatewayclient.Client, project string) (any, error) {
				return client.Presence(ctx, project)
			}),
		}},
	}
}
