package main

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/manifest-configuration-language/argocd-plugin/internal/plugin"
	"github.com/manifest-configuration-language/mcl/pkg/mcl"
)

const (
	defaultExecutionTimeout = 10 * time.Minute
	maxTimeoutGraceMargin   = 5 * time.Second
)

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "version" && (len(os.Args) == 2 || len(os.Args) == 3 && os.Args[2] == "--json") {
		if err := writeVersion(os.Stdout, len(os.Args) == 3); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		return
	}
	if len(os.Args) != 2 || os.Args[1] != "generate" && os.Args[1] != "inputs" {
		fmt.Fprintln(os.Stderr, "usage: mcl-argocd generate|inputs|version [--json]")
		os.Exit(2)
	}
	if err := runCommand(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, plugin.FormatError(err))
		os.Exit(1)
	}
}

func writeVersion(output io.Writer, asJSON bool) error {
	if asJSON {
		return json.MarshalWrite(output, struct {
			SDKVersion string `json:"sdkVersion"`
			LockFormat int    `json:"lockFormat"`
		}{mcl.ToolchainVersion, mcl.LockFormatVersion})
	}
	_, err := fmt.Fprintf(output, "mcl-argocd (MCL SDK %s, lock format %d)\n", mcl.ToolchainVersion, mcl.LockFormatVersion)

	return err
}

func runCommand(subcommand string) error {
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ctx, cancel := context.WithTimeout(sigCtx, parseExecutionTimeout(os.Getenv("ARGOCD_EXEC_TIMEOUT")))
	defer cancel()

	return executeCommand(ctx, subcommand, os.Getenv("ARGOCD_APP_PARAMETERS"), os.Getenv("ARGOCD_APP_SOURCE_PATH"), os.Stdout)
}

func executeCommand(ctx context.Context, subcommand, encodedParameters, sourcePath string, output io.Writer) error {
	if subcommand == "generate" {
		return plugin.Generate(ctx, encodedParameters, sourcePath, output)
	}

	return plugin.ListInputFiles(ctx, encodedParameters, sourcePath, output)
}

func parseExecutionTimeout(raw string) time.Duration {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return defaultExecutionTimeout
	}
	parsed, err := time.ParseDuration(trimmed)
	if err != nil || parsed <= 0 {
		return defaultExecutionTimeout
	}
	margin := min(maxTimeoutGraceMargin, parsed/10)

	return parsed - margin
}
