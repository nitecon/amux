package main

import (
	"context"
	"io"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

func specIdentityFlags() []cli.Flag {
	return []cli.Flag{&cli.StringFlag{Name: "project", Usage: "Gateway project (defaults to the bound worker or Amux-owned checkout)"}, &cli.StringFlag{Name: "agent-id"}}
}
func specMutationFlags() []cli.Flag {
	return append(specIdentityFlags(), &cli.StringFlag{Name: "actor-display-name"}, &cli.StringFlag{Name: "idempotency-key"}, &cli.StringFlag{Name: "workflow-run-id"})
}
func specSourceFlags() []cli.Flag {
	return []cli.Flag{&cli.StringFlag{Name: "body"}, &cli.StringFlag{Name: "body-file"}, &cli.StringFlag{Name: "source-doc"}}
}
func specOptional(cmd *cli.Command, name string) *string {
	if !cmd.IsSet(name) {
		return nil
	}
	value := cmd.String(name)
	return &value
}
func toolsSpecsCommand() *cli.Command {
	commands := []*cli.Command{}
	importFlags := append(specMutationFlags(), specSourceFlags()...)
	importFlags = append(importFlags, &cli.StringFlag{Name: "title"}, &cli.StringSliceFlag{Name: "label"}, &cli.StringFlag{Name: "source-artifact-id"}, &cli.StringFlag{Name: "source-artifact-version-id"})
	versionFlags := append(specMutationFlags(), specSourceFlags()...)
	versionFlags = append(versionFlags, &cli.StringFlag{Name: "version-label"}, &cli.StringFlag{Name: "parent-version-id"})
	for _, entry := range []struct {
		name  string
		count int
		flags []cli.Flag
		args  string
	}{{"import", 1, importFlags, "<SPEC_DIR_OR_MANIFEST>"}, {"version", 2, versionFlags, "<ARTIFACT_ID> <SPEC_DIR_OR_MANIFEST>"}} {
		entry := entry
		commands = append(commands, &cli.Command{Name: entry.name, ArgsUsage: entry.args, Flags: entry.flags, Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := exactArguments(cmd, entry.count); err != nil {
				return err
			}
			project, origin, err := tools.NativeSessionContext(ctx, cmd.String("project"), cmd.String("agent-id"), true)
			if err != nil {
				return err
			}
			options := tools.SpecSourceOptions{Body: specOptional(cmd, "body"), BodyFile: specOptional(cmd, "body-file"), SourceDoc: specOptional(cmd, "source-doc")}
			if entry.name == "import" {
				options.Title = specOptional(cmd, "title")
			}
			source, err := tools.PrepareSpecSource(ctx, cmd.String("directory"), cmd.Args().Get(entry.count-1), options)
			if err != nil {
				return err
			}
			client, err := configuredGateway()
			if err != nil {
				return err
			}
			opts := gatewayclient.ArtifactMutationOptions{IdempotencyKey: cmd.String("idempotency-key"), WorkflowRunID: cmd.String("workflow-run-id")}
			var raw []byte
			var label string
			if entry.name == "import" {
				if err = tools.ValidateSpecTitle(source.Title); err != nil {
					return err
				}
				var result *gatewayclient.ArtifactMutation[gatewayclient.SpecImportData]
				result, err = client.ImportSpec(ctx, project, *origin, gatewayclient.SpecImportInput{Title: source.Title, Labels: cmd.StringSlice("label"), Body: &source.Body, Manifest: source.Manifest, FileBodies: source.FileBodies, SourceDoc: source.SourceDoc, SourceArtifactID: specOptional(cmd, "source-artifact-id"), SourceArtifactVersionID: specOptional(cmd, "source-artifact-version-id"), ActorDisplayName: specOptional(cmd, "actor-display-name")}, opts)
				if err == nil {
					raw = result.Raw
				}
				label = "imported spec"
			} else {
				result, e := client.VersionSpec(ctx, project, cmd.Args().First(), *origin, gatewayclient.SpecVersionInput{VersionLabel: specOptional(cmd, "version-label"), ParentVersionID: specOptional(cmd, "parent-version-id"), Body: &source.Body, Manifest: source.Manifest, FileBodies: source.FileBodies, SourceDoc: source.SourceDoc, ActorDisplayName: specOptional(cmd, "actor-display-name")}, opts)
				err = e
				if err == nil {
					raw = result.Raw
				}
				label = "versioned spec"
			}
			if err != nil {
				return err
			}
			output, err := tools.RenderSpecMutation(label, raw)
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.Writer, output)
			return err
		}})
	}
	commands = append(commands, &cli.Command{Name: "accept", ArgsUsage: "<ARTIFACT_ID> <VERSION_ID>", Flags: specMutationFlags(), Action: func(ctx context.Context, cmd *cli.Command) error {
		if err := exactArguments(cmd, 2); err != nil {
			return err
		}
		project, origin, err := tools.NativeSessionContext(ctx, cmd.String("project"), cmd.String("agent-id"), true)
		if err != nil {
			return err
		}
		client, err := configuredGateway()
		if err != nil {
			return err
		}
		result, err := client.AcceptSpec(ctx, project, cmd.Args().Get(0), *origin, gatewayclient.SpecAcceptInput{VersionID: cmd.Args().Get(1), ActorDisplayName: specOptional(cmd, "actor-display-name")}, gatewayclient.ArtifactMutationOptions{IdempotencyKey: cmd.String("idempotency-key"), WorkflowRunID: cmd.String("workflow-run-id")})
		if err != nil {
			return err
		}
		output, err := tools.RenderSpecMutation("accepted spec version", result.Raw)
		if err != nil {
			return err
		}
		_, err = io.WriteString(cmd.Writer, output)
		return err
	}})
	for _, entry := range []struct {
		name  string
		count int
		args  string
	}{{"manifest", 1, "<ARTIFACT_ID>"}, {"manifest-item", 2, "<ARTIFACT_ID> <MANIFEST_ITEM_ID>"}} {
		entry := entry
		flags := append(specIdentityFlags(), &cli.StringFlag{Name: "version-id"})
		commands = append(commands, &cli.Command{Name: entry.name, ArgsUsage: entry.args, Flags: flags, Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := exactArguments(cmd, entry.count); err != nil {
				return err
			}
			project, origin, err := tools.NativeSessionContext(ctx, cmd.String("project"), cmd.String("agent-id"), true)
			if err != nil {
				return err
			}
			client, err := configuredGateway()
			if err != nil {
				return err
			}
			var raw []byte
			label := "spec manifest"
			if entry.count == 1 {
				result, e := client.GetSpecManifest(ctx, project, cmd.Args().Get(0), cmd.String("version-id"), *origin)
				err = e
				if err == nil {
					raw = result.Raw
				}
			} else {
				result, e := client.GetSpecManifestItem(ctx, project, cmd.Args().Get(0), cmd.Args().Get(1), cmd.String("version-id"), *origin)
				err = e
				if err == nil {
					raw = result.Raw
				}
				label = "spec manifest item"
			}
			if err != nil {
				return err
			}
			output, err := tools.RenderSpecRead(label, raw)
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.Writer, output)
			return err
		}})
	}
	return &cli.Command{Name: "specs", Usage: "Import and inspect bound-project specifications", Commands: commands}
}
