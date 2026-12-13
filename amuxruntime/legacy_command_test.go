package amuxruntime

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/nitecon/amux/update"
)

func run(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) error {
	if len(args) > 0 && args[0] == "--generate-client-config" {
		return generateClientConfig(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "--reload-config" {
		if len(args) == 3 && args[1] == "--config" {
			return requestClientReloadAt(ctx, args[2], stdout)
		}
		if len(args) != 1 {
			return fmt.Errorf("usage: amux --reload-config [--config PATH]")
		}
		return requestClientReload(ctx, stdout)
	}
	if len(args) > 0 && args[0] == "--update" {
		if len(args) != 1 {
			return fmt.Errorf("usage: amux --update")
		}
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		archive, info, err := update.Stage(ctx, executable)
		if err != nil {
			return err
		}
		if !info.Available {
			_, err = fmt.Fprintf(stdout, "amux %s is up to date.\n", info.Version)
			return err
		}
		if err := update.StartApply(executable, archive, nil, nil); err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "Installing verified amux %s after this command exits.\n", info.Version)
		return err
	}
	if len(args) > 0 && args[0] == "--apply-update" {
		if len(args) < 2 {
			return fmt.Errorf("usage: amux --apply-update ARCHIVE [--restart-desktop --wait-pid PID ... -- ARGS...]")
		}
		restartArgs := []string(nil)
		waitPIDs := []int(nil)
		index := 2
		if index < len(args) && args[index] == "--restart-desktop" {
			restartArgs = []string{}
			index++
		}
		for index < len(args) && args[index] == "--wait-pid" {
			if index+1 >= len(args) {
				return fmt.Errorf("--wait-pid requires a process id")
			}
			pid, err := strconv.Atoi(args[index+1])
			if err != nil || pid <= 0 {
				return fmt.Errorf("invalid --wait-pid")
			}
			waitPIDs = append(waitPIDs, pid)
			index += 2
		}
		if index < len(args) {
			if args[index] != "--" || restartArgs == nil {
				return fmt.Errorf("unexpected --apply-update arguments")
			}
			restartArgs = append(restartArgs, args[index+1:]...)
		}
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		if err := update.StartApply(executable, args[1], waitPIDs, restartArgs); err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, "Update helper started. The previous desktop and CLI will close before the verified package is installed.")
		return err
	}
	if len(args) > 0 && args[0] == "--finish-update" {
		if err := update.FinishHelper(args); err != nil {
			return err
		}
		return nil
	}
	if len(args) >= 2 && args[0] == "client" && args[1] == "enroll" {
		return runClientEnroll(ctx, args[2:], os.Stdin, stdout, stderr)
	}
	if len(args) >= 2 && args[0] == "client" && args[1] == "run" {
		return runHeadlessClient(ctx, args[2:], stdout, stderr)
	}
	if len(args) >= 2 && args[0] == "client" && args[1] == "renew" {
		return runClientRenew(ctx, args[2:], stderr)
	}
	if len(args) >= 1 && args[0] == "tasks" {
		return runTasks(ctx, args[1:], stdout, stderr, getenv)
	}
	if len(args) >= 1 && args[0] == "mcp" {
		return runMCPIO(ctx, args[1:], os.Stdin, stdout, stderr)
	}
	if len(args) > 0 && (args[0] == "-add-project" || args[0] == "--add-project") {
		if len(args) < 2 || strings.HasPrefix(args[1], "-") {
			return fmt.Errorf("usage: amux -add-project PATH --state PATH --enrolled-profile PATH [--provider NAME] [--slots N]")
		}
		poolArgs := append([]string{"--directory", args[1]}, args[2:]...)
		return runPoolMode(ctx, poolArgs, stdout, stderr, getenv, true)
	}
	if len(args) >= 2 && args[0] == "worker" && args[1] == "pool" {
		return runPool(ctx, args[2:], stdout, stderr, getenv)
	}
	if len(args) >= 2 && args[0] == "worker" && args[1] == "run" {
		return runWorker(ctx, args[2:], stdout, stderr, getenv)
	}
	return fmt.Errorf("usage: amux worker run --state PATH --server URL --project IDENT --task UUID --directory PATH | amux worker pool --state PATH --server URL --project IDENT --directory PATH | amux tasks --server URL --project IDENT [actor options] OPERATION")
}
