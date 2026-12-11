package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

func reviewBodyFlags() []cli.Flag {
	return []cli.Flag{&cli.StringFlag{Name: "body"}, &cli.StringFlag{Name: "body-file"}, &cli.StringFlag{Name: "body-format", Value: "markdown"}}
}
func reviewSetFlags() []cli.Flag {
	return []cli.Flag{&cli.StringFlag{Name: "read-set", Usage: "Read-set JSON; pass_2 and synthesis require at least one contribution ID in a contributions array"}, &cli.StringFlag{Name: "read-set-file", Usage: "File containing read-set JSON (alternative to --read-set)"}}
}
func reviewMutationFlags(workflow bool) []cli.Flag {
	flags := []cli.Flag{&cli.StringFlag{Name: "project"}, &cli.StringFlag{Name: "agent-id"}, &cli.StringFlag{Name: "actor-display-name"}, &cli.StringFlag{Name: "idempotency-key"}}
	if workflow {
		flags = append(flags, &cli.StringFlag{Name: "workflow-run-id"})
	}
	return flags
}
func toolsReviewsCommand() *cli.Command {
	var commands []*cli.Command
	for _, entry := range []struct {
		name  string
		count int
		args  string
	}{
		{"create", 0, ""}, {"start-round", 1, "<ARTIFACT_ID>"}, {"contribute", 2, "<ARTIFACT_ID> <WORKFLOW_RUN_ID>"}, {"synthesize", 2, "<ARTIFACT_ID> <WORKFLOW_RUN_ID>"}, {"state", 1, "<ARTIFACT_ID>"}, {"contributions", 1, "<ARTIFACT_ID>"},
	} {
		entry := entry
		workflow := entry.name == "create" || entry.name == "start-round" || entry.name == "state"
		flags := reviewMutationFlags(workflow)
		if entry.name == "contributions" {
			flags = specIdentityFlags()
		}
		switch entry.name {
		case "create":
			flags = append(flags, reviewBodyFlags()...)
			flags = append(flags, &cli.StringFlag{Name: "title", Required: true}, &cli.StringSliceFlag{Name: "label"}, &cli.StringFlag{Name: "source-artifact-id"}, &cli.StringFlag{Name: "source-artifact-version-id"})
		case "start-round":
			flags = append(flags, reviewSetFlags()...)
			flags = append(flags, &cli.StringFlag{Name: "source-artifact-version-id", Required: true}, &cli.StringFlag{Name: "round-id"}, &cli.StringSliceFlag{Name: "participant-actor-id"})
		case "contribute", "synthesize":
			flags = append(flags, reviewBodyFlags()...)
			flags = append(flags, reviewSetFlags()...)
			flags = append(flags, &cli.StringFlag{Name: "reviewed-version-id"})
			if entry.name == "contribute" {
				flags = append(flags, &cli.StringFlag{Name: "phase", Required: true, Usage: "Review phase: pass_1 or pass_2"}, &cli.StringFlag{Name: "role"})
			} else {
				flags = append(flags, &cli.BoolFlag{Name: "no-create-version"}, &cli.StringFlag{Name: "version-label"})
			}
		case "state":
			flags = append(flags, &cli.StringFlag{Name: "lifecycle-state", Usage: "Lifecycle state: draft, active, superseded, or archived"}, &cli.StringFlag{Name: "review-state", Usage: "Review state: none, collecting_reviews, synthesizing, needs_user_decision, accepted, or rejected"}, &cli.StringFlag{Name: "note"})
		case "contributions":
			flags = append(flags, &cli.StringFlag{Name: "round-id"}, &cli.StringFlag{Name: "phase", Usage: "Filter by contribution phase (e.g. pass_1 or pass_2)"}, &cli.StringFlag{Name: "role"}, &cli.StringFlag{Name: "reviewed-version-id"}, &cli.StringFlag{Name: "read-set-contains"})
		}
		commands = append(commands, &cli.Command{Name: entry.name, ArgsUsage: entry.args, Flags: flags, Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := exactArguments(cmd, entry.count); err != nil {
				return err
			}
			project, origin, err := tools.NativeSessionContext(cmd.String("project"), cmd.String("agent-id"), true)
			if err != nil {
				return err
			}
			if entry.name == "create" && strings.TrimSpace(cmd.String("title")) == "" {
				return fmt.Errorf("title must not be empty")
			}
			if (entry.name == "create" || entry.name == "contribute" || entry.name == "synthesize") && strings.TrimSpace(cmd.String("body-format")) == "" {
				return fmt.Errorf("body-format must not be empty")
			}
			if entry.name == "start-round" && strings.TrimSpace(cmd.String("source-artifact-version-id")) == "" {
				return fmt.Errorf("source-artifact-version-id must not be empty")
			}
			if entry.name == "contribute" && strings.TrimSpace(cmd.String("phase")) == "" {
				return fmt.Errorf("phase must not be empty")
			}
			if entry.name == "state" && !cmd.IsSet("lifecycle-state") && !cmd.IsSet("review-state") {
				return fmt.Errorf("provide --lifecycle-state or --review-state")
			}
			var body *string
			if entry.name == "create" || entry.name == "contribute" || entry.name == "synthesize" {
				body, err = tools.ReviewPayload(ctx, cmd.String("directory"), specOptional(cmd, "body"), specOptional(cmd, "body-file"), entry.name != "create")
				if err != nil {
					return err
				}
			}
			var set []byte
			if entry.name == "start-round" || entry.name == "contribute" || entry.name == "synthesize" {
				set, err = tools.ReviewReadSet(ctx, cmd.String("directory"), specOptional(cmd, "read-set"), specOptional(cmd, "read-set-file"), entry.name == "synthesize")
				if err != nil {
					return err
				}
			}
			c, err := configuredGateway()
			if err != nil {
				return err
			}
			opts := gatewayclient.ArtifactMutationOptions{IdempotencyKey: cmd.String("idempotency-key"), WorkflowRunID: cmd.String("workflow-run-id")}
			actor := specOptional(cmd, "actor-display-name")
			format := cmd.String("body-format")
			id := cmd.Args().Get(0)
			run := cmd.Args().Get(1)
			var raw []byte
			var label string
			switch entry.name {
			case "create":
				var out *gatewayclient.ArtifactMutation[gatewayclient.ReviewCreated]
				out, err = c.CreateDesignReview(ctx, project, *origin, gatewayclient.ReviewCreateInput{Title: cmd.String("title"), Labels: cmd.StringSlice("label"), Body: body, BodyFormat: &format, SourceArtifactID: specOptional(cmd, "source-artifact-id"), SourceArtifactVersionID: specOptional(cmd, "source-artifact-version-id"), ActorDisplayName: actor}, opts)
				if err == nil {
					raw = out.Raw
				}
				label = "created design review"
			case "start-round":
				var out *gatewayclient.ArtifactMutation[gatewayclient.ReviewRound]
				out, err = c.StartDesignReviewRound(ctx, project, id, *origin, gatewayclient.ReviewRoundInput{SourceArtifactVersionID: cmd.String("source-artifact-version-id"), RoundID: specOptional(cmd, "round-id"), ParticipantActorIDs: cmd.StringSlice("participant-actor-id"), ReadSet: set, ActorDisplayName: actor}, opts)
				if err == nil {
					raw = out.Raw
				}
				label = "started design review round"
			case "contribute":
				var out *gatewayclient.ArtifactMutation[storage.ArtifactContribution]
				out, err = c.ContributeDesignReview(ctx, project, id, run, *origin, gatewayclient.ReviewContributionInput{Phase: cmd.String("phase"), Role: specOptional(cmd, "role"), ReviewedVersionID: specOptional(cmd, "reviewed-version-id"), ReadSet: set, BodyFormat: &format, Body: *body, ActorDisplayName: actor}, opts)
				if err == nil {
					raw = out.Raw
				}
				label = "added design review contribution"
			case "synthesize":
				create := !cmd.Bool("no-create-version")
				var out *gatewayclient.ArtifactMutation[gatewayclient.ReviewSynthesis]
				out, err = c.SynthesizeDesignReview(ctx, project, id, run, *origin, gatewayclient.ReviewSynthesisInput{ReviewedVersionID: specOptional(cmd, "reviewed-version-id"), ReadSet: set, BodyFormat: &format, Body: *body, CreateVersion: &create, VersionLabel: specOptional(cmd, "version-label"), ActorDisplayName: actor}, opts)
				if err == nil {
					raw = out.Raw
				}
				label = "synthesized design review"
			case "state":
				var out *gatewayclient.ArtifactMutation[gatewayclient.ReviewState]
				out, err = c.SetDesignReviewState(ctx, project, id, *origin, gatewayclient.ReviewStateInput{LifecycleState: specOptional(cmd, "lifecycle-state"), ReviewState: specOptional(cmd, "review-state"), Note: specOptional(cmd, "note"), ActorDisplayName: actor}, opts)
				if err == nil {
					raw = out.Raw
				}
				label = "updated design review state"
			case "contributions":
				var out *gatewayclient.ArtifactRead[[]storage.ArtifactContribution]
				out, err = c.DesignReviewContributions(ctx, project, id, *origin, storage.DesignReviewContributionFilter{RoundID: cmd.String("round-id"), Phase: cmd.String("phase"), Role: cmd.String("role"), ReviewedVersionID: cmd.String("reviewed-version-id"), ReadSetContains: cmd.String("read-set-contains")})
				if err == nil {
					raw = out.Raw
				}
			}
			if err != nil {
				return err
			}
			var output string
			if entry.name == "contributions" {
				output, err = tools.RenderReviewContributions(id, raw)
			} else {
				output, err = tools.RenderSpecMutation(label, raw)
			}
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.Writer, output)
			return err
		}})
	}
	return &cli.Command{Name: "reviews", Usage: "Manage bound-project design reviews", Commands: commands}
}
