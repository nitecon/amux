package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"

	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

func textToolCommands() []*cli.Command {
	const regexLimits = "Nested classes and set-operation classes are unsupported; some negated Unicode classes inside a class and Unicode word boundaries on non-ASCII text are unsupported."
	return []*cli.Command{
		{
			Name: "grep", Usage: "Search checkout text",
			Description:               regexLimits,
			DisableSliceFlagSeparator: true,
			ArgsUsage:                 "PATTERN [PATH...]",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "project", Usage: "Gateway project for best-effort knowledge access counts"},
				&cli.BoolFlag{Name: "fixed", Usage: "Treat PATTERN as literal text"},
				&cli.BoolFlag{Name: "regex", Usage: "Use regular-expression matching (the default)"},
				&cli.StringFlag{Name: "pattern-file", Usage: "Read the pattern from a UTF-8 file"},
				&cli.BoolFlag{Name: "pattern-stdin", Usage: "Reserved stdin payload mode"},
				&cli.BoolFlag{Name: "ignore-case", Aliases: []string{"i"}, Usage: "Match without case sensitivity"},
				&cli.BoolFlag{Name: "recursive", Aliases: []string{"R", "r", "dereference-recursive"}, Hidden: true},
				&cli.BoolFlag{Name: "line-number", Aliases: []string{"n"}, Hidden: true},
				&cli.StringSliceFlag{Name: "include", Usage: "Include paths matching GLOB; repeatable"},
				&cli.StringSliceFlag{Name: "exclude", Usage: "Exclude paths matching GLOB; repeatable"},
				&cli.StringSliceFlag{Name: "glob", Usage: "Include paths matching GLOB; repeatable"},
				&cli.IntFlag{Name: "context", Aliases: []string{"C"}, Value: 0, Usage: "Show this many leading and trailing context lines"},
				&cli.IntFlag{Name: "before-context", Aliases: []string{"B"}, Usage: "Show this many leading context lines"},
				&cli.IntFlag{Name: "after-context", Aliases: []string{"A"}, Usage: "Show this many trailing context lines"},
				&cli.BoolFlag{Name: "count", Aliases: []string{"c"}, Usage: "Print per-file match counts"},
				&cli.BoolFlag{Name: "files-with-matches", Aliases: []string{"l"}, Usage: "Print only paths with matches"},
				&cli.BoolFlag{Name: "files-without-match", Aliases: []string{"L"}, Usage: "Print only paths without matches"},
				&cli.BoolFlag{Name: "paths-only", Usage: "Print matching paths"},
				&cli.BoolFlag{Name: "null", Aliases: []string{"0"}, Usage: "NUL-delimit paths in path-only modes"},
				&cli.IntFlag{Name: "limit", Value: 1000, Usage: "Maximum output records"},
				&cli.IntFlag{Name: "skip", Value: 0, Usage: "Skip this many output records"},
			},
			Action: runToolsGrep,
		},
		{
			Name: "sed", Usage: "Preview or rewrite checkout text",
			Description:               regexLimits,
			DisableSliceFlagSeparator: true,
			ArgsUsage:                 "[EXPRESSION] [PATH...]",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "regex", Usage: "Use this regex pattern (requires --replace)"},
				&cli.StringFlag{Name: "replace", Usage: "Replacement text for --regex"},
				&cli.StringFlag{Name: "pattern-file", Usage: "Read the pattern from a UTF-8 file"},
				&cli.StringFlag{Name: "replacement-file", Usage: "Read the replacement from a UTF-8 file"},
				&cli.BoolFlag{Name: "pattern-stdin", Usage: "Reserved stdin payload mode"},
				&cli.BoolFlag{Name: "replacement-stdin", Usage: "Reserved stdin payload mode"},
				&cli.BoolFlag{Name: "fixed", Usage: "Use the first two operands as literal OLD and NEW, followed by paths"},
				&cli.BoolFlag{Name: "ignore-case", Aliases: []string{"i"}, Usage: "Match without case sensitivity"},
				&cli.BoolFlag{Name: "global", Aliases: []string{"g"}, Usage: "Replace every match per line"},
				&cli.StringSliceFlag{Name: "include", Usage: "Include paths matching GLOB; repeatable"},
				&cli.StringSliceFlag{Name: "exclude", Usage: "Exclude paths matching GLOB; repeatable"},
				&cli.StringSliceFlag{Name: "glob", Usage: "Include paths matching GLOB; repeatable"},
				&cli.StringFlag{Name: "line", Usage: "Inclusive 1-based line range: START:END, START:, or :END"},
				&cli.BoolFlag{Name: "preview", Usage: "Preview only (the default)"},
				&cli.BoolFlag{Name: "write", Usage: "Apply replacements to files"},
				&cli.IntFlag{Name: "limit", Value: 1000, Usage: "Maximum output records"},
				&cli.IntFlag{Name: "skip", Value: 0, Usage: "Skip this many output records"},
				&cli.BoolFlag{Name: "quiet", Aliases: []string{"n", "silent"}, Usage: "Read-only Np or N,Mp line selection"},
			},
			Action: runToolsSed,
		},
	}
}

func runToolsGrep(ctx context.Context, cmd *cli.Command) error {
	args := cmd.Args().Slice()
	if cmd.Bool("fixed") && cmd.Bool("regex") {
		return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --fixed and --regex conflict"))
	}
	if cmd.IsSet("pattern-file") && len(args) > 0 {
		return writeTextOperationError(cmd, fmt.Errorf("error: the argument '--pattern-file <FILE>' cannot be used with '[PATTERN]'\n\nUsage: %s --pattern-file <FILE> [PATTERN] [PATHS]...\n\nFor more information, try '--help'.", cmd.FullName()))
	}
	if cmd.Bool("pattern-stdin") {
		return writeTextOperationError(cmd, fmt.Errorf("error: unsupported: stdin payload modes are deferred"))
	}
	var pattern string
	var paths []string
	if cmd.IsSet("pattern-file") {
		var err error
		pattern, err = readTextPayload(ctx, cmd, "pattern-file", false)
		if err != nil {
			return writeTextOperationError(cmd, err)
		}
	} else {
		if len(args) == 0 {
			return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: missing pattern"))
		}
		pattern, paths = args[0], args[1:]
	}
	include := append([]string(nil), cmd.StringSlice("include")...)
	include = append(include, cmd.StringSlice("glob")...)
	before, after := cmd.Int("context"), cmd.Int("context")
	if cmd.IsSet("before-context") {
		before = cmd.Int("before-context")
	}
	if cmd.IsSet("after-context") {
		after = cmd.Int("after-context")
	}
	result, err := tools.Grep(ctx, cmd.String("directory"), pattern, tools.GrepOptions{
		TextTargets: tools.TextTargets{
			Paths: paths, Include: include, Exclude: cmd.StringSlice("exclude"),
			Limit: cmd.Int("limit"), Skip: cmd.Int("skip"),
		},
		Input: cmd.Reader, Fixed: cmd.Bool("fixed"), IgnoreCase: cmd.Bool("ignore-case"),
		Count: cmd.Bool("count"), FilesWithMatches: cmd.Bool("files-with-matches"),
		FilesWithoutMatch: cmd.Bool("files-without-match"), PathsOnly: cmd.Bool("paths-only"),
		Null: cmd.Bool("null"), Before: before, After: after,
	})
	if err != nil {
		return writeTextOperationError(cmd, err)
	}
	if len(result.AccessPaths) > 0 && cmd.IsSet("project") && strings.TrimSpace(cmd.String("project")) != "" {
		if gateway, gatewayErr := optionalToolsGateway(cmd); gatewayErr == nil && gateway != nil {
			tools.ObserveKnowledgePaths(ctx, gateway, cmd.String("project"), cmd.String("directory"), result.AccessPaths)
		}
	}
	return writeTextResult(cmd, result)
}

func runToolsSed(ctx context.Context, cmd *cli.Command) error {
	args := cmd.Args().Slice()
	if cmd.IsSet("replace") && cmd.IsSet("replacement-file") {
		usage := "Usage: " + cmd.FullName()
		if cmd.IsSet("regex") {
			usage += " --regex <PATTERN>"
		}
		if cmd.IsSet("pattern-file") {
			usage += " --pattern-file <FILE>"
		}
		usage += " --replace <REPLACEMENT>"
		if len(args) > 0 {
			usage += " <EXPRESSION>"
		} else {
			usage += " [EXPRESSION]"
		}
		if len(args) > 1 {
			usage += " <PATHS>..."
		} else {
			usage += " [PATHS]..."
		}
		return writeTextOperationError(cmd, fmt.Errorf("error: the argument '--replace <REPLACEMENT>' cannot be used with '--replacement-file <FILE>'\n\n%s\n\nFor more information, try '--help'.", usage))
	}
	if cmd.Bool("preview") && cmd.Bool("write") {
		return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --preview conflicts with --write"))
	}
	if cmd.Bool("quiet") {
		if len(args) == 0 {
			return writeTextOperationError(cmd, fmt.Errorf("error: unsupported: missing read-only line script"))
		}
		result, err := tools.SedPrint(ctx, cmd.String("directory"), args[1:], args[0])
		if err != nil {
			return writeTextOperationError(cmd, err)
		}
		return writeTextResult(cmd, result)
	}
	line := cmd.String("line")
	if line != "" && !cmd.Bool("write") && !cmd.Bool("fixed") && !cmd.IsSet("regex") && !cmd.IsSet("pattern-file") && !cmd.Bool("pattern-stdin") && (len(args) == 0 || !tools.LooksLikeSedExpression(args[0])) {
		result, err := tools.SedRead(ctx, cmd.String("directory"), args, line)
		if err != nil {
			return writeTextOperationError(cmd, err)
		}
		return writeTextResult(cmd, result)
	}
	if cmd.Bool("write") {
		paths := args
		if cmd.Bool("fixed") {
			if len(paths) >= 2 {
				paths = paths[2:]
			} else {
				paths = nil
			}
		} else if !cmd.IsSet("regex") && !cmd.IsSet("pattern-file") && !cmd.Bool("pattern-stdin") && len(paths) > 0 {
			paths = paths[1:]
		}
		for _, path := range paths {
			if path == "-" {
				return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --write cannot target stdin"))
			}
		}
	}
	if cmd.Bool("pattern-stdin") || cmd.Bool("replacement-stdin") {
		return writeTextOperationError(cmd, fmt.Errorf("error: unsupported: stdin payload modes are deferred"))
	}

	targets := tools.TextTargets{
		Include: append(append([]string(nil), cmd.StringSlice("include")...), cmd.StringSlice("glob")...),
		Exclude: cmd.StringSlice("exclude"), Limit: cmd.Int("limit"), Skip: cmd.Int("skip"),
	}
	if cmd.Bool("fixed") {
		if cmd.IsSet("pattern-file") {
			return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --pattern-file conflicts with other payload channels"))
		}
		if cmd.IsSet("regex") || cmd.IsSet("replace") {
			return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --fixed conflicts with --regex/--replace"))
		}
		if len(args) < 2 {
			return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --fixed requires OLD and NEW"))
		}
		targets.Paths = args[2:]
		return runSedReplacement(ctx, cmd, targets, args[0], args[1], true, false, false)
	}
	if cmd.IsSet("regex") || cmd.IsSet("pattern-file") {
		var pattern, replacement string
		if cmd.IsSet("regex") {
			if !cmd.IsSet("replace") && !cmd.IsSet("replacement-file") {
				return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --regex requires --replace or --replacement-file"))
			}
			pattern = cmd.String("regex")
		} else {
			var err error
			pattern, err = readTextPayload(ctx, cmd, "pattern-file", true)
			if err != nil {
				return writeTextOperationError(cmd, err)
			}
			if !cmd.IsSet("replace") && !cmd.IsSet("replacement-file") {
				return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --pattern-file requires --replace or --replacement-file"))
			}
		}
		if cmd.IsSet("replace") && cmd.IsSet("replacement-file") {
			return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --replace and --replacement-file conflict"))
		}
		if cmd.IsSet("replacement-file") {
			var err error
			replacement, err = readTextPayload(ctx, cmd, "replacement-file", true)
			if err != nil {
				return writeTextOperationError(cmd, err)
			}
		} else {
			replacement = cmd.String("replace")
		}
		if cmd.IsSet("regex") && cmd.IsSet("pattern-file") {
			return writeTextOperationError(cmd, fmt.Errorf("error: invalid-input: --pattern-file conflicts with other payload channels"))
		}
		targets.Paths = args
		return runSedReplacement(ctx, cmd, targets, pattern, replacement, false, false, false)
	}

	if len(args) == 0 {
		return writeTextOperationError(cmd, fmt.Errorf("error: invalid-expression: missing expression"))
	}
	pattern, replacement, expressionGlobal, expressionIgnoreCase, err := tools.ParseSedExpression(args[0])
	if err != nil {
		return writeTextOperationError(cmd, err)
	}
	targets.Paths = args[1:]
	return runSedReplacement(ctx, cmd, targets, pattern, replacement, false, expressionGlobal, expressionIgnoreCase)
}

func readTextPayload(ctx context.Context, cmd *cli.Command, field string, detailed bool) (string, error) {
	path := cmd.String(field)
	value, err := tools.TextPayload(ctx, cmd.String("directory"), path)
	if err == nil {
		return value, nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "", err
	}
	message := fmt.Sprintf("error: invalid-input: %s is not valid UTF-8: %s", field, path)
	if detailed {
		reason := err.Error()
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			reason = pathErr.Err.Error()
			var number syscall.Errno
			if errors.As(pathErr.Err, &number) {
				reason = fmt.Sprintf("%s (os error %d)", strings.ToUpper(reason[:1])+reason[1:], number)
			}
		}
		message += " (" + reason + ")"
	}
	return "", errors.New(message)
}

func runSedReplacement(ctx context.Context, cmd *cli.Command, targets tools.TextTargets, pattern, replacement string, fixed, expressionGlobal, expressionIgnoreCase bool) error {
	result, err := tools.Sed(ctx, cmd.String("directory"), pattern, replacement, tools.SedOptions{
		TextTargets: targets, Fixed: fixed,
		IgnoreCase: expressionIgnoreCase || cmd.Bool("ignore-case"),
		Global:     expressionGlobal || cmd.Bool("global"), Write: cmd.Bool("write"), Line: cmd.String("line"),
	})
	if err != nil {
		return writeTextOperationError(cmd, err)
	}
	return writeTextResult(cmd, result)
}

func writeTextResult(cmd *cli.Command, result tools.TextResult) error {
	if _, err := io.WriteString(cmd.Writer, result.Output); err != nil {
		return err
	}
	if result.ExitCode != 0 {
		return cli.Exit("", result.ExitCode)
	}
	return nil
}

func writeTextOperationError(cmd *cli.Command, err error) error {
	if _, writeErr := fmt.Fprintln(cmd.ErrWriter, err); writeErr != nil {
		return writeErr
	}
	return cli.Exit("", 2)
}
