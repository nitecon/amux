package main

import (
	"strings"

	"github.com/urfave/cli/v3"
)

// splitToolsShortValues rewrites a value attached to a short flag under
// `amux tools`, such as `grep -C1` or `grep -iC1`, into the separate form the
// command parser accepts. Every other argument is returned unchanged.
func splitToolsShortValues(root *cli.Command, args []string) []string {
	if len(args) == 0 {
		return args
	}
	lineage := []*cli.Command{root}
	lookup := func(name string) cli.Flag {
		// The selected command's aliases shadow inherited flags (for
		// example tree's depth -d shadows the root debug -d).
		for i := len(lineage) - 1; i >= 0; i-- {
			command := lineage[i]
			for _, flag := range command.Flags {
				for _, candidate := range flag.Names() {
					if candidate == name {
						return flag
					}
				}
			}
		}
		return nil
	}
	takesValue := func(flag cli.Flag) bool {
		valued, ok := flag.(interface{ TakesValue() bool })
		return ok && valued.TakesValue()
	}
	inTools := false
	result := append(make([]string, 0, len(args)+2), args[0])
	for i := 1; i < len(args); i++ {
		token := args[i]
		if token == "--" {
			return append(result, args[i:]...)
		}
		if !strings.HasPrefix(token, "-") || token == "-" {
			if sub := lineage[len(lineage)-1].Command(token); sub != nil {
				inTools = inTools || len(lineage) == 1 && sub.Name == "tools"
				lineage = append(lineage, sub)
			}
			result = append(result, token)
			continue
		}
		name, _, hasValue := strings.Cut(strings.TrimLeft(token, "-"), "=")
		// consumeValue keeps a separate flag value from being read as a flag.
		consumeValue := func() {
			if i+1 < len(args) {
				i++
				result = append(result, args[i])
			}
		}
		if flag := lookup(name); flag != nil {
			result = append(result, token)
			if takesValue(flag) && !hasValue {
				consumeValue()
			}
			continue
		}
		split := false
		if inTools && !hasValue && !strings.HasPrefix(token, "--") {
			for index, letter := range name {
				flag := lookup(string(letter))
				if flag == nil {
					break
				}
				if !takesValue(flag) {
					continue
				}
				end := index + len(string(letter))
				if end == len(name) {
					result = append(result, token)
					consumeValue()
				} else {
					result = append(result, "-"+name[:end], name[end:])
				}
				split = true
				break
			}
		}
		if !split {
			result = append(result, token)
		}
	}
	return result
}
