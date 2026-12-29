/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/annotate"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/cani"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/color"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/console"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/delete"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/describe"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/edit"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/get"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/help"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/label"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/login"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/logout"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/model"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/project"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/regenerate"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/scale"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/tenant"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/upgrade"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/version"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/whoami"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/delegation"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
)

func Root() (result *cobra.Command, err error) {
	// create the runner and the command:
	runner := &runnerContext{}
	result = &cobra.Command{
		Use:                   "osac COMMAND [FLAG...]",
		Short:                 shortHelp,
		Long:                  longHelp,
		DisableFlagsInUseLine: true,
		SilenceUsage:          true,
		SilenceErrors:         true,
		PersistentPreRunE:     runner.persistentPreRun,
	}

	// Determine the name of the binary, as we will use it to determine the cache and config directories:
	runner.binaryName = filepath.Base(os.Args[0])

	// Determine the default configuration directory:
	userConfigDir, err := os.UserConfigDir()
	if err != nil {
		err = fmt.Errorf("failed to determine user configuration directory: %w", err)
		return
	}
	defaultConfigDir := filepath.Join(userConfigDir, runner.binaryName)

	// Determine the default cache directory:
	userCacheDir, err := os.UserCacheDir()
	if err != nil {
		err = fmt.Errorf("failed to determine user cache directory: %w", err)
		return
	}
	defaultCacheDir := filepath.Join(userCacheDir, runner.binaryName)

	// Add flags:
	flags := result.PersistentFlags()
	logging.AddFlags(flags)
	color.AddFlag(result)
	flags.StringVar(
		&runner.args.configDir,
		configFlag,
		defaultConfigDir,
		configFlagHelp,
	)
	flags.StringVar(
		&runner.args.cacheDir,
		cacheFlag,
		defaultCacheDir,
		cacheFlagHelp,
	)
	flags.StringVar(
		&runner.args.tenant,
		tenantFlag,
		"",
		tenantFlagHelp,
	)
	flags.StringVar(
		&runner.args.project,
		projectFlag,
		"",
		projectFlagHelp,
	)

	// Add commands:
	result.AddCommand(annotate.Cmd())
	// Keep the selector local: unrelated verbs and typed subcommands must reject it.
	canCmd := cani.Cmd()
	canCmd.Flags().StringArray(asTenantFlag, nil, asTenantFlagHelp)
	result.AddCommand(canCmd)
	result.AddCommand(console.Cmd())
	createCmd := create.Cmd()
	createCmd.Flags().StringArray(asTenantFlag, nil, asTenantFlagHelp)
	createCmd.AddCommand(model.CreateCmd())
	result.AddCommand(createCmd)
	deleteCmd := delete.Cmd()
	deleteCmd.Flags().StringArray(asTenantFlag, nil, asTenantFlagHelp)
	deleteCmd.AddCommand(model.DeleteCmd())
	result.AddCommand(deleteCmd)
	result.AddCommand(describe.Cmd())
	editCmd := edit.Cmd()
	editCmd.Flags().StringArray(asTenantFlag, nil, asTenantFlagHelp)
	editCmd.AddCommand(model.EditCmd())
	result.AddCommand(editCmd)
	getCmd := get.Cmd()
	getCmd.Flags().StringArray(asTenantFlag, nil, asTenantFlagHelp)
	getCmd.AddCommand(
		model.ListCmd(),
		model.GetCmd(),
		model.PlacementClustersCmd(),
	)
	result.AddCommand(getCmd)
	result.AddCommand(label.Cmd())
	result.AddCommand(login.Cmd())
	result.AddCommand(logout.Cmd())
	result.AddCommand(regenerate.Cmd())
	result.AddCommand(scale.Cmd())
	result.AddCommand(upgrade.Cmd())
	result.AddCommand(project.Cmd())
	result.AddCommand(tenant.Cmd())
	result.AddCommand(version.Cmd())
	result.AddCommand(whoami.Cmd())

	// Configure the root command, and therefore all its subcommands, to use Markdown for their help output:
	help.Setup(result)

	return
}

type runnerContext struct {
	binaryName string
	args       struct {
		configDir string
		cacheDir  string
		tenant    string
		project   string
	}
}

func (c *runnerContext) persistentPreRun(cmd *cobra.Command, args []string) error {
	var err error

	// Get the actual flags:
	flags := cmd.Flags()

	// Determine the configuration directory, using the environment variable only if the user hasn't explicitly set the flag:
	configDir := c.args.configDir
	if !flags.Changed(configFlag) {
		value := os.Getenv(configEnvVar)
		if value != "" {
			configDir = value
		}
	}
	configDir, err = filepath.Abs(configDir)
	if err != nil {
		return fmt.Errorf(
			"failed to calculate absolute path of config directory '%s': %w",
			configDir, err,
		)
	}
	err = os.MkdirAll(configDir, 0700) // #nosec G703 -- user-selected config dir, created with the CLI user's permissions
	if errors.Is(err, os.ErrExist) {
		err = nil
	}
	if err != nil {
		return fmt.Errorf("failed to create config directory '%s': %w", configDir, err)
	}

	// Determine the cache directory, using the environment variable only if the user hasn't explicitly set the flag:
	cacheDir := c.args.cacheDir
	if !flags.Changed(cacheFlag) {
		value := os.Getenv(cacheEnvVar)
		if value != "" {
			cacheDir = value
		}
	}
	cacheDir, err = filepath.Abs(cacheDir)
	if err != nil {
		return fmt.Errorf(
			"failed to calculate absolute path of cache directory '%s': %w",
			cacheDir, err,
		)
	}
	err = os.MkdirAll(cacheDir, 0700) // #nosec G703 -- user-selected cache dir, created with the CLI user's permissions
	if errors.Is(err, os.ErrExist) {
		err = nil
	}
	if err != nil {
		return fmt.Errorf("failed to create cache directory '%s': %w", cacheDir, err)
	}

	// By the default the logger is configured to write to the log file, and only errors. This Will be overridden by
	// the command line flags.
	logFile := filepath.Join(cacheDir, c.binaryName+".log")
	logger, err := logging.NewLogger().
		SetFile(logFile).
		SetFlags(cmd.Flags()).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create logger: %w", err)
	}

	// Create and load the settings:
	settings, err := config.NewSettings().
		SetLogger(logger).
		SetDir(configDir).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create settings: %w", err)
	}
	err = settings.Load(cmd.Context())
	if err != nil {
		return fmt.Errorf("failed to load settings: %w", err)
	}

	// Apply the command's color preference to Console's standard output.
	console, err := terminal.NewConsole().
		SetLogger(logger).
		SetStdout(cmd.OutOrStdout()).
		SetStderr(cmd.ErrOrStderr()).
		SetColorEnabled(color.Enabled(cmd, cmd.OutOrStdout())).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create console: %w", err)
	}

	// Resolve the effective tenant: flag takes precedence over saved setting.
	tenant := settings.Tenant()
	if flags.Changed(tenantFlag) {
		tenant = c.args.tenant
	}

	// Resolve the effective project: flag takes precedence over saved setting.
	project := settings.Project()
	if flags.Changed(projectFlag) {
		project = c.args.project
	}

	// Replace the default context with one that contains the logger, the settings, the console,
	// the resolved tenant, and the resolved project:
	ctx := cmd.Context()
	if flags.Changed(asTenantFlag) {
		values, err := flags.GetStringArray(asTenantFlag)
		if err != nil {
			return err
		}
		target, err := delegation.Target(values)
		if err != nil {
			return err
		}
		if flags.Changed(tenantFlag) && tenant != target {
			return errors.New("--tenant conflicts with --as-tenant")
		}
		// A saved project belongs to the ordinary login, not this tenant.
		if !flags.Changed(projectFlag) {
			project = ""
		}
		ctx = config.DelegatedTenantIntoContext(ctx, target)
		if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "Delegated tenant: %s\n", target); err != nil {
			return err
		}
	}
	ctx = logging.LoggerIntoContext(ctx, logger)
	ctx = config.SettingsIntoContext(ctx, settings)
	ctx = terminal.ConsoleIntoContext(ctx, console)
	if tenant != "" {
		ctx = config.TenantIntoContext(ctx, tenant)
	}
	if project != "" {
		ctx = config.ProjectIntoContext(ctx, project)
	}
	cmd.SetContext(ctx)

	return nil
}

// Names of command line flags:
const (
	configFlag   = "config"
	cacheFlag    = "cache"
	tenantFlag   = "tenant"
	asTenantFlag = "as-tenant"
	projectFlag  = "project"
)

// Names of the environment variables:
const (
	configEnvVar = "OSAC_CONFIG"
	cacheEnvVar  = "OSAC_CACHE"
)

const shortHelp = `CLI for the _Open Sovereign AI Cloud_ platform`

const longHelp = `
Command line interface for the _Open Sovereign AI Cloud_ platform.
`

const configFlagHelp = `
_DIRECTORY_ - Directory where configuration files are stored. Can also be set with the {{ bt }}OSAC_CONFIG{{ bt }}
environment variable. If both are provided, the flag takes precedence.

Configuration is stored in a file named {{ bt }}config.json{{ bt }} inside this directory.

Secrets, such as tokens and passwords, are stored in the operating system keyring. If the keyring is not available,
they are stored in a file named {{ bt }}secrets.json{{ bt }} inside this directory.
`

const tenantFlagHelp = `
_NAME_ - Scope operations to the specified tenant. When set, list operations automatically filter by tenant,
and create operations populate {{ bt }}metadata.tenant{{ bt }} on new objects. If a current tenant has been
saved with {{ bt }}{{ binary }} tenant <name>{{ bt }}, the flag takes precedence.
`

const asTenantFlagHelp = `
_NAME_ - Request a workload operation in this tenant through the delegated route.
Applies only to this invocation. Uses the current login with verified TLS; never falls back to an ordinary request.
`

const projectFlagHelp = `
_NAME_ - Scope operations to the specified project. When set, list operations automatically filter by project,
and create operations populate {{ bt }}metadata.project{{ bt }} on new objects. If a current project has been
saved with {{ bt }}{{ binary }} project <name>{{ bt }}, the flag takes precedence.
`

const cacheFlagHelp = `
_DIRECTORY_ - Directory where cache and log files are stored. Can also be set with the {{ bt }}OSAC_CACHE{{ bt }}
environment variable. If both are provided, the flag takes precedence.
`
