package main

import (
	"errors"
	"fmt"
	"os"
	"runtime"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/httptransport"
)

var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
	// Separate full revision metadata from the existing display commit.
	buildCommit = "unknown"
)

// debugFlag is bound to the persistent --debug flag and, when set, makes
// FormatError emit the full original error chain instead of just the
// user-facing message.
var debugFlag bool

var rootCmd = &cobra.Command{
	Use:           "multica",
	Short:         "Multica CLI — local agent runtime and management tool",
	Long:          "Work seamlessly with Multica from the command line.",
	SilenceUsage:  true,
	SilenceErrors: true,
}

func init() {
	rootCmd.Version = fmt.Sprintf("%s (commit: %s, built: %s)\ngo: %s, os/arch: %s/%s", version, commit, date, runtime.Version(), runtime.GOOS, runtime.GOARCH)
	rootCmd.SetVersionTemplate("multica {{.Version}}\n")

	// Tag every CLI HTTP request with this binary's build version so the
	// server can split logs/metrics by client version.
	cli.ClientVersion = version

	rootCmd.PersistentFlags().String("server-url", "", "Multica server URL (env: MULTICA_SERVER_URL)")
	rootCmd.PersistentFlags().String("workspace-id", "", "Workspace ID (env: MULTICA_WORKSPACE_ID)")
	rootCmd.PersistentFlags().String("profile", "", "Configuration profile name (e.g. dev) — isolates config, daemon state, and workspaces")
	rootCmd.PersistentFlags().BoolVar(&debugFlag, "debug", false, "Print full error details on failure (env: MULTICA_DEBUG)")

	// An initializer rather than a PersistentPreRun: cobra runs only the
	// nearest PersistentPreRun, so a subcommand defining its own would
	// silently skip this.
	cobra.OnInitialize(applyPersistedTLSSettings)

	register := func(group string, commands ...*cobra.Command) {
		for _, command := range commands {
			command.GroupID = group
		}
		rootCmd.AddCommand(commands...)
	}
	register(groupCore, issueCmd, inboxCmd, docCmd, issueStatusCatalogCmd, projectCmd, workflowCmd, labelCmd,
		propertyCmd, quickActionCmd, viewCmd, agentCmd, appCmd, autopilotCmd, workspaceCmd, repoCmd, skillCmd, squadCmd, chatCmd)
	register(groupRuntime, daemonCmd, runtimeCmd, environmentCmd, mcpCmd)
	register(groupAdditional, authCmd, userCmd, loginCmd, setupCmd, newBootstrapCommand(), attachmentCmd,
		configCmd, updateCmd, versionCmd, apiCmd)
	rootCmd.AddCommand(ghCmd)

	initHelp(rootCmd)
}

// applyPersistedTLSSettings turns the profile's disable_tls_mlkem into
// GODEBUG=tlsmlkem=0 before the command dials the server. It runs for every
// command, so a daemon that launchd, systemd, or the Windows Run key starts
// at login honors the setting without an environment variable (GH #11239).
// A config that cannot be read is left for the command itself to report.
func applyPersistedTLSSettings() {
	profile, _ := rootCmd.PersistentFlags().GetString("profile")
	cfg, err := cli.LoadCLIConfigForProfile(profile)
	if err == nil && cfg.DisableTLSMLKEM {
		httptransport.DisableMLKEM()
	}
}

func main() {
	if err := agent.ApplyTaskEnvFileOverlay(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if len(os.Args) == 2 && os.Args[1] == execenv.PreparationHelperArg {
		logger := execenv.NewPreparationHelperLogger(os.Stderr)
		if err := execenv.RunPreparationHelper(os.Stdin, os.Stdout, logger); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == agent.CursorHookHelperArg {
		agent.RunCursorHookRelay(os.Stdin, os.Stdout, os.Getenv)
		return
	}
	if len(os.Args) == 2 && os.Args[1] == agent.AntigravityHookHelperArg {
		agent.RunAntigravityHookRelay(os.Stdin, os.Stdout, os.Getenv)
		return
	}
	if len(os.Args) >= 3 && os.Args[1] == agent.GHRelayHelperArg {
		os.Exit(runGHRelayHelper(os.Args[2:], os.Stderr))
	}
	cli.CleanupStaleUpdateArtifacts()
	if err := rootCmd.Execute(); err != nil {
		var childExit *childExitError
		if errors.As(err, &childExit) {
			os.Exit(childExit.code)
		}
		if err != errSilent {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, debugFlag))
		}
		os.Exit(cli.ExitCodeFor(err))
	}
}
