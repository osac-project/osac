/*
Copyright (c) 2025 Red Hat, Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package database

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/cenkalti/backoff/v4"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/osac-project/osac/fulfillment-service/internal/logging"
)

// ContainerBuilder contains the data and logic needed to create a database server container. Don't create instances of
// this type directly, use the NewServer function instead.
type ContainerBuilder struct {
	logger *slog.Logger
	tool   string
}

// Container knows how to start a PostgreSQL database server inside a container, and how to create databases. It is
// intended for use in unit tests where an ephemeral PostgreSQL instance is needed. It lives in the database package
// because it is closely related to the database infrastructure, and to avoid dependency cycles between test utilities
// and the database package. It should not be used to create databases for production environments.
//
// When started, the container creates a shared user and a template database with all migrations applied. New database
// instances created without a specific version are cloned from this template, which is significantly faster than
// running all migrations from scratch each time.
type Container struct {
	logger         *slog.Logger
	tool           string
	id             string
	host           string
	port           string
	adminPassword  string
	sharedPassword string
	configFile     string
	adminConn      *pgx.Conn
	outWriter      *logging.Writer
	errWriter      *logging.Writer
	runCmd         *exec.Cmd
	runDone        chan struct{}
	runErr         error
	count          int
	instances      []*Instance
}

// NewContainer creates a builder that can then be used to configure and create a database server. The resulting server
// starts a PostgreSQL instance inside a container using podman or docker and is intended exclusively for unit tests. Do
// not use it to create databases for production environments.
func NewContainer() *ContainerBuilder {
	return &ContainerBuilder{}
}

// SetLogger sets the logger that the server will use to write messages to the log. This is mandatory.
func (b *ContainerBuilder) SetLogger(value *slog.Logger) *ContainerBuilder {
	b.logger = value
	return b
}

// SetTool sets the tool used to start the database server container. This is optional, by default it will try to use
// 'podman', and if that is not available it will try to use 'docker'.
func (b *ContainerBuilder) SetTool(value string) *ContainerBuilder {
	b.tool = value
	return b
}

// Build uses the information stored in the builder to create the database server container object. The container is not
// started at this point; call the Start method to start it.
func (b *ContainerBuilder) Build() (result *Container, err error) {
	// Check parameters:
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}

	// Select the container tool to use:
	tool := b.tool
	if tool == "" {
		tool, err = b.selectTool()
		if err != nil {
			err = fmt.Errorf("failed to select container tool: %w", err)
			return
		}
	}
	b.logger.Info(
		"Selected container tool",
		slog.String("tool", tool),
	)

	// Generate random passwords for the database administrator and the shared user:
	adminPassword := uuid.NewString()
	sharedPassword := uuid.NewString()

	// Prepare writers to write the output of the commands to the log, redacting the passwords:
	outLogger := b.logger.With(
		slog.String("stream", "stdout"),
	)
	outWriter, err := logging.NewWriter().
		SetLogger(outLogger).
		SetLevel(slog.LevelDebug).
		AddSecrets(adminPassword, sharedPassword).
		Build()
	if err != nil {
		err = fmt.Errorf("failed to create writer for command output: %w", err)
		return
	}
	errLogger := b.logger.With(
		slog.String("stream", "stderr"),
	)
	errWriter, err := logging.NewWriter().
		SetLogger(errLogger).
		SetLevel(slog.LevelDebug).
		AddSecrets(adminPassword, sharedPassword).
		Build()
	if err != nil {
		err = fmt.Errorf("failed to create writer for command errors: %w", err)
		return
	}

	// Create the server object:
	result = &Container{
		logger:         b.logger,
		tool:           tool,
		adminPassword:  adminPassword,
		sharedPassword: sharedPassword,
		outWriter:      outWriter,
		errWriter:      errWriter,
	}
	return
}

// selectTool selects the tool to use to start the database server container.
func (b *ContainerBuilder) selectTool() (result string, err error) {
	for _, tool := range containerTools {
		var toolPath string
		toolPath, err = exec.LookPath(tool)
		if err != nil {
			b.logger.Info(
				"Container tool not available",
				slog.String("tool", tool),
				slog.Any("error", err),
			)
			continue
		}
		result = toolPath
		return
	}
	err = errors.New("can't find any available container tool")
	return
}

// Start starts the database server inside a container and waits until it is ready to accept connections. Cleaning when
// something fails, or when the container is no longer needed, is the responsibility of the caller.
func (c *Container) Start(ctx context.Context) error {
	// Make sure that the image is available locally, so that the time needed to pull it doesn't count against the
	// startup limits below:
	err := c.ensureImage(ctx, time.Minute, 3*time.Second)
	if err != nil {
		return err
	}

	// Create the configuration file:
	err = c.createConfigFile(ctx)
	if err != nil {
		return err
	}

	// Start the database server in the foreground so that its stdout and stderr are piped directly to the log
	// writers, without going through the container runtime's log file. This avoids the latency introduced by conmon
	// writing to a file and `podman logs` tailing it.
	c.id = fmt.Sprintf("osac-db-%08x", rand.Uint32())
	c.runCmd = exec.Command(
		c.tool,
		"run",
		"--name", c.id,
		"--env", fmt.Sprintf("POSTGRESQL_ADMIN_PASSWORD=%s", c.adminPassword),
		"--publish", "5432",
		"--rm",
		"--volume", fmt.Sprintf("%s:%s:Z", c.configFile, containerConfigPath),
		containerImage,
	)
	c.runCmd.Stdout = c.outWriter
	c.runCmd.Stderr = c.errWriter
	c.runCmd.WaitDelay = time.Second
	err = c.runCmd.Start()
	if err != nil {
		return fmt.Errorf("failed to start database container: %w", err)
	}
	c.runDone = make(chan struct{})
	go func() {
		c.runErr = c.runCmd.Wait()
		close(c.runDone)
	}()

	// Find out the port number assigned to the database server. Because the container runs in the foreground, the
	// port mapping may not be available immediately, so we retry with exponential backoff.
	err = c.waitForPort(ctx, 30*time.Second, 3*time.Second)
	if err != nil {
		return err
	}

	// Wait till the database server is responding, using exponential backoff:
	connectAdminBo := backoff.NewExponentialBackOff()
	connectAdminBo.InitialInterval = 100 * time.Millisecond
	connectAdminBo.MaxInterval = 2 * time.Second
	connectAdminBo.MaxElapsedTime = 0
	connectCtx, connectCancel := context.WithTimeout(ctx, 30*time.Second)
	defer connectCancel()
	connectAdminOp := func() error {
		if err := c.checkRunExit(); err != nil {
			return backoff.Permanent(err)
		}
		attemptCtx, attemptCancel := context.WithTimeout(connectCtx, 3*time.Second)
		defer attemptCancel()
		return c.connectAdmin(attemptCtx)
	}
	err = retryStage(connectCtx, "failed to connect to database container", connectAdminBo, connectAdminOp)
	if err != nil {
		return err
	}

	// Create the shared user that will own all databases:
	_, err = c.adminConn.Exec(
		ctx,
		fmt.Sprintf(
			"create user %s with password '%s'",
			containerTemplateUser, c.sharedPassword,
		),
	)
	if err != nil {
		return fmt.Errorf("failed to create shared user: %w", err)
	}
	_, err = c.adminConn.Exec(ctx, "create role osac_audit_consumer login")
	if err != nil {
		return fmt.Errorf("failed to create audit consumer role: %w", err)
	}
	_, err = c.adminConn.Exec(ctx, "grant osac_audit_consumer to "+containerTemplateUser)
	if err != nil {
		return fmt.Errorf("failed to grant audit consumer role to template user: %w", err)
	}
	_, err = c.adminConn.Exec(ctx, "create role osac_audit_api_reader nologin")
	if err != nil {
		return fmt.Errorf("failed to create audit API reader role: %w", err)
	}
	_, err = c.adminConn.Exec(ctx, "grant osac_audit_api_reader to "+containerTemplateUser)
	if err != nil {
		return fmt.Errorf("failed to grant audit API reader role to template user: %w", err)
	}

	// Create the template database with all migrations applied. New instances that don't request a specific
	// migration version will be cloned from this template instead of running migrations from scratch.
	_, err = c.adminConn.Exec(
		ctx,
		fmt.Sprintf(
			"create database %s owner %s",
			containerTemplateDatabase, containerTemplateUser,
		),
	)
	if err != nil {
		return fmt.Errorf("failed to create template database: %w", err)
	}
	templateUrl := fmt.Sprintf(
		"postgres://%s:%s@%s:%s/%s?sslmode=disable",
		containerTemplateUser, c.sharedPassword, c.host, c.port, containerTemplateDatabase,
	)
	templateTool, err := NewTool().
		SetLogger(c.logger).
		SetURL(templateUrl).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create database tool for template: %w", err)
	}
	err = templateTool.Migrate(ctx, math.MaxInt64)
	if err != nil {
		return fmt.Errorf("failed to run migrations on template database: %w", err)
	}
	_, err = c.adminConn.Exec(
		ctx,
		fmt.Sprintf(
			"alter database %s is_template true",
			containerTemplateDatabase,
		),
	)
	if err != nil {
		return fmt.Errorf("failed to mark template database: %w", err)
	}

	return nil
}

// ensureImage pulls the database server image if it isn't already available locally. Each attempt to pull it is limited
// to the given timeout, because a stalled download usually succeeds when it is started again.
func (c *Container) ensureImage(ctx context.Context, attemptTimeout, retryInterval time.Duration) error {
	inspectCtx, inspectCancel := context.WithTimeout(ctx, attemptTimeout)
	defer inspectCancel()
	inspectCmd := exec.CommandContext(inspectCtx, c.tool, "image", "inspect", containerImage)
	inspectCmd.WaitDelay = time.Second
	if inspectCmd.Run() == nil {
		return nil
	}

	pullOp := func() error {
		attemptCtx, attemptCancel := context.WithTimeout(ctx, attemptTimeout)
		defer attemptCancel()
		var stderr bytes.Buffer
		pullCmd := exec.CommandContext(attemptCtx, c.tool, "pull", "--quiet", containerImage)
		pullCmd.Stdout = c.outWriter
		pullCmd.Stderr = io.MultiWriter(c.errWriter, &stderr)
		pullCmd.WaitDelay = time.Second
		err := pullCmd.Run()
		if err != nil {
			// A command killed by its context only reports the signal, so add the reason:
			return fmt.Errorf("%w: %s", errors.Join(attemptCtx.Err(), err), strings.TrimSpace(stderr.String()))
		}
		return nil
	}
	pullBo := backoff.WithMaxRetries(backoff.NewConstantBackOff(retryInterval), 2)
	return retryStage(ctx, fmt.Sprintf("failed to pull database container image '%s'", containerImage), pullBo, pullOp)
}

func (c *Container) waitForPort(ctx context.Context, timeout, attemptTimeout time.Duration) error {
	portCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	findPortBo := backoff.NewExponentialBackOff()
	findPortBo.InitialInterval = 100 * time.Millisecond
	findPortBo.MaxInterval = 1 * time.Second
	findPortBo.MaxElapsedTime = 0
	findPortOp := func() error {
		if err := c.checkRunExit(); err != nil {
			return backoff.Permanent(err)
		}
		attemptCtx, attemptCancel := context.WithTimeout(portCtx, attemptTimeout)
		defer attemptCancel()
		err := c.findPort(attemptCtx)
		if runErr := c.checkRunExit(); runErr != nil {
			return backoff.Permanent(runErr)
		}
		return err
	}
	return retryStage(portCtx, "failed to find database container port", findPortBo, findPortOp)
}

// retryStage retries the operation until it succeeds or the context ends. The error says which stage failed, for how
// long it was tried, and the last failure, because the retry function only returns the context error on a timeout.
func retryStage(ctx context.Context, failure string, bo backoff.BackOff, op backoff.Operation) error {
	start := time.Now()
	var lastErr error
	err := backoff.Retry(func() error {
		opErr := op()
		// An attempt interrupted by the end of the context says less than the one before it:
		if opErr != nil && (lastErr == nil || ctx.Err() == nil) {
			lastErr = opErr
		}
		return opErr
	}, backoff.WithContext(bo, ctx))
	if err == nil {
		return nil
	}
	elapsed := time.Since(start).Round(time.Millisecond)
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return fmt.Errorf("%s after %s: %w, last attempt: %w", failure, elapsed, err, lastErr)
	}
	return fmt.Errorf("%s after %s: %w", failure, elapsed, err)
}

func (c *Container) checkRunExit() error {
	select {
	case <-c.runDone:
		if c.runErr != nil {
			return fmt.Errorf("database container exited during startup: %w", c.runErr)
		}
		return errors.New("database container exited during startup")
	default:
		return nil
	}
}

// createConfigFile creates a temporary configuration file with performance and logging settings. The file name is
// stored in the object so it can be removed when the container is stopped.
func (c *Container) createConfigFile(ctx context.Context) (err error) {
	// Remember to remove the temporary file if somethng fails:
	var tmpFile *os.File
	defer func() {
		if err == nil || tmpFile == nil {
			return
		}
		removeErr := os.Remove(tmpFile.Name())
		if removeErr == nil {
			return
		}
		c.logger.ErrorContext(
			ctx,
			"Failed to remove configuration file",
			slog.String("file", tmpFile.Name()),
			slog.Any("error", removeErr),
		)
	}()

	// Write a temporary configuration file with performance and logging settings. The image picks up '*.conf'
	// files from '/opt/app-root/src/postgresql-cfg' and appends them to the generated 'postgresql.conf', so these
	// settings override the defaults.
	tmpFile, err = os.CreateTemp("", "*.conf")
	if err != nil {
		err = fmt.Errorf("failed to create configuration file: %w", err)
		return
	}
	_, err = tmpFile.WriteString(containerConfigText)
	if err != nil {
		err = fmt.Errorf("failed to write configuration file: %w", err)
		return
	}
	err = tmpFile.Close()
	if err != nil {
		err = fmt.Errorf("failed to close configuration file: %w", err)
		return
	}

	// The sclorg image runs PostgreSQL as UID 26, which in rootless podman maps to a different host UID. Since
	// os.CreateTemp creates files with mode 0600, the container process can't read them. Widen to 0644 so the
	// mapped UID can read the configuration.
	err = os.Chmod(tmpFile.Name(), 0644)
	if err != nil {
		err = fmt.Errorf("failed to set permissions on configuration file: %w", err)
		return
	}

	// Store the file name so that it can be removed when the container is stopped.
	c.configFile = tmpFile.Name()

	return nil
}

// findPort queries the container tool for the host port mapped to the database server's port 5432 and stores it in
// the container's host and port fields. It returns an error if the port mapping is not yet available.
func (c *Container) findPort(ctx context.Context) error {
	// Run the 'podman port' command to find out the host port mapped to the database server's port 5432:
	portOut := &bytes.Buffer{}
	portCmd := exec.CommandContext(ctx, c.tool, "port", c.id, "5432/tcp")
	portCmd.WaitDelay = time.Second
	portCmd.Stdout = portOut
	portCmd.Stderr = c.errWriter
	err := portCmd.Run()
	if err != nil {
		return fmt.Errorf("failed to query container port: %w", err)
	}
	portLines := strings.Split(portOut.String(), "\n")
	if len(portLines) < 1 || strings.TrimSpace(portLines[0]) == "" {
		return fmt.Errorf("container port output is empty")
	}
	hostPort := strings.TrimSpace(portLines[0])
	host, port, err := net.SplitHostPort(hostPort)
	if err != nil {
		return fmt.Errorf("failed to parse host:port '%s': %w", hostPort, err)
	}

	// If the database server is listening on all network interfaces we need to choose a specific one to use, and
	// the loopback interface is a reasonable choice:
	if host == "0.0.0.0" {
		host = "127.0.0.1"
	}

	// Store the host and port:
	c.host = host
	c.port = port

	return nil
}

// connectAdmin attempts to establish an admin connection to the database server. It stores the connection in the
// container on success. It returns an error if the server is not yet accepting connections.
func (c *Container) connectAdmin(ctx context.Context) error {
	adminUrl := fmt.Sprintf(
		"postgres://postgres:%s@%s:%s/postgres?sslmode=disable&connect_timeout=1",
		c.adminPassword, c.host, c.port,
	)
	adminConn, err := pgx.Connect(ctx, adminUrl)
	if err != nil {
		return fmt.Errorf("failed to connect to database server: %w", err)
	}
	c.adminConn = adminConn
	return nil
}

// Stop stops the database server and removes all databases that were created.
func (c *Container) Stop(ctx context.Context) error {
	// Remember to remove the configuration file:
	defer func() {
		if c.configFile == "" {
			return
		}
		removeErr := os.Remove(c.configFile)
		if removeErr != nil {
			c.logger.ErrorContext(
				ctx,
				"Failed to remove configuration file",
				slog.String("file", c.configFile),
				slog.Any("error", removeErr),
			)
			return
		}
	}()

	// Delete all instance databases:
	for _, instance := range c.instances {
		err := instance.Close(ctx)
		if err != nil {
			c.logger.ErrorContext(
				ctx,
				"Failed to close database instance",
				slog.Any("error", err),
			)
		}
	}

	// Drop the template database and the shared user:
	if c.adminConn != nil {
		_, err := c.adminConn.Exec(
			ctx,
			fmt.Sprintf(
				"alter database %s is_template false",
				containerTemplateDatabase,
			),
		)
		if err != nil {
			c.logger.ErrorContext(
				ctx,
				"Failed to unmark template database",
				slog.Any("error", err),
			)
		}
		_, err = c.adminConn.Exec(
			ctx,
			fmt.Sprintf(
				"drop database if exists %s with (force)",
				containerTemplateDatabase,
			),
		)
		if err != nil {
			c.logger.ErrorContext(
				ctx,
				"Failed to drop template database",
				slog.Any("error", err),
			)
		}
		_, err = c.adminConn.Exec(
			ctx,
			fmt.Sprintf(
				"drop user if exists %s",
				containerTemplateUser,
			),
		)
		if err != nil {
			c.logger.ErrorContext(
				ctx,
				"Failed to drop shared user",
				slog.Any("error", err),
			)
		}
		err = c.adminConn.Close(ctx)
		if err != nil {
			c.logger.ErrorContext(
				ctx,
				"Failed to close database handle",
				slog.Any("error", err),
			)
		}
	}

	return c.stopRun(ctx)
}

func (c *Container) stopRun(ctx context.Context) error {
	if c.runDone == nil {
		return nil
	}
	select {
	case <-c.runDone:
		if c.runErr == nil {
			return nil
		}
	default:
	}

	// Startup may already have timed out. Give cleanup its own budget, including Podman's default stop grace for rm.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 16*time.Second)
	defer cancel()
	killCtx, cancelKill := context.WithTimeout(ctx, 2*time.Second)
	defer cancelKill()
	killCmd := exec.CommandContext(killCtx, c.tool, "kill", c.id)
	killCmd.Stdout = c.outWriter
	killCmd.Stderr = c.errWriter
	killCmd.WaitDelay = time.Second
	killErr := killCmd.Run()
	if killErr != nil {
		c.logger.DebugContext(ctx, "Failed to kill database container by name", slog.Any("error", killErr))
	}

	var reapErr error
	select {
	case <-c.runDone:
		// ErrWaitDelay means the kill command succeeded but a descendant held an output pipe open.
		if killErr == nil || errors.Is(killErr, exec.ErrWaitDelay) {
			return nil
		}
	case <-killCtx.Done():
		// A named kill can miss while run is still creating the container. Terminate the launcher itself before
		// removing by name again. Wait for its existing Wait goroutine to reap it and drain its output.
		if err := c.runCmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			reapErr = fmt.Errorf("failed to kill database container launcher: %w", err)
		}
		reapCtx, cancelReap := context.WithTimeout(ctx, 2*time.Second)
		select {
		case <-c.runDone:
		case <-reapCtx.Done():
			reapErr = errors.Join(reapErr, fmt.Errorf("waiting for database container launcher: %w", reapCtx.Err()))
		}
		cancelReap()
	}

	return errors.Join(reapErr, c.removeRunContainer(ctx))
}

func (c *Container) removeRunContainer(ctx context.Context) error {
	// A daemon can finish an in-flight create after the local launcher has exited. Recheck a missing name briefly.
	retryUntil := time.Now().Add(2 * time.Second)
	for {
		// Force removal also handles containers that never started. Remove their anonymous volumes as run --rm would.
		var stdout, stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, c.tool, "rm", "-f", "-v", c.id)
		cmd.Stdout = io.MultiWriter(c.outWriter, &stdout)
		cmd.Stderr = io.MultiWriter(c.errWriter, &stderr)
		cmd.WaitDelay = time.Second
		err := cmd.Run()
		if err == nil && stdout.Len() != 0 {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}

		// Podman and recent Docker print a removed ID or name, and accept a missing name with no output.
		// Older Docker reports it on stderr. Auto-removal can also be in progress concurrently.
		diagnostic := stderr.String()
		missing := err == nil || strings.Contains(diagnostic, "No such container: "+c.id)
		removing := strings.Contains(diagnostic, "removal of container "+c.id+" is already in progress")
		if (!missing && !removing) || !time.Now().Before(retryUntil) {
			if missing {
				return nil
			}
			return fmt.Errorf("failed to remove database container: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// InstanceBuilder contains the data and logic needed to create a database instance. Don't create instances of this
// type directly, use the NewInstance method of the Server type instead.
type InstanceBuilder struct {
	container *Container
	version   *int64
	source    *Instance
}

// Instance is a PostgreSQL database created inside a Container. It delegates user credentials to the container's
// shared user.
type Instance struct {
	container *Container
	name      string
	version   *int64
	source    *Instance
	url       string
	lock      *sync.Mutex
}

// NewInstance creates a builder that can then be used to configure and create a new database instance inside this
// server.
func (c *Container) NewInstance() *InstanceBuilder {
	return &InstanceBuilder{
		container: c,
	}
}

// SetVersion sets the migration version to apply after creating the database. By default all available migrations
// are applied. Pass a specific version to migrate only up to that version.
func (b *InstanceBuilder) SetVersion(value int64) *InstanceBuilder {
	b.version = &value
	return b
}

// SetSource sets a source database instance to clone from instead of running migrations from scratch. The source
// instance must already be initialized (e.g. by calling Url or Connection on it). The new database is created as a
// copy of the source using PostgreSQL's CREATE DATABASE ... TEMPLATE statement. This is significantly faster than
// running all migrations from scratch when many specs need a database at the same migration version. The source
// instance must have no active connections at the time the new instance is initialized.
func (b *InstanceBuilder) SetSource(value *Instance) *InstanceBuilder {
	b.source = value
	return b
}

// Build uses the information stored in the builder to create the database instance. When no version has been set
// the database is cloned from the pre-migrated template, which is significantly faster than running all migrations.
// When a source instance has been set the database is cloned from that source. When a specific version has been set
// the database is created from scratch and only the requested migrations are applied.
func (b *InstanceBuilder) Build() (result *Instance, err error) {
	result = &Instance{
		container: b.container,
		version:   b.version,
		source:    b.source,
		lock:      &sync.Mutex{},
	}
	b.container.instances = append(b.container.instances, result)
	return
}

func (i *Instance) initIfNeeded(ctx context.Context) error {
	i.lock.Lock()
	defer i.lock.Unlock()
	if i.name != "" {
		return nil
	}
	return i.init(ctx)
}

func (i *Instance) init(ctx context.Context) error {
	// Validate the source before assigning the target name, so that a failed clone leaves the
	// instance uninitialized and Url/Pool/Connection cannot return a URL for a database that was
	// never created.
	if i.source != nil {
		if i.source.name == "" {
			return fmt.Errorf("source database hasn't been initialized yet")
		}
		if i.source.container != i.container {
			return fmt.Errorf(
				"source database belongs to a different container",
			)
		}
	}

	// Calculate the name:
	i.container.count++
	i.name = fmt.Sprintf("%s%d", containerTemplateDatabase, i.container.count)

	// Calculate the URL:
	i.url = fmt.Sprintf(
		"postgres://%s:%s@%s:%s/%s?sslmode=disable",
		containerTemplateUser, i.container.sharedPassword, i.container.host, i.container.port, i.name,
	)

	// If a source instance has been set, clone from it. If a version has been set, create a blank database and run
	// migrations up to the requested version. Otherwise clone the template database, which already has all migrations
	// applied.
	if i.source != nil {
		return i.initFromSource(ctx)
	}
	if i.version != nil {
		return i.initFromScratch(ctx)
	}
	return i.initFromTemplate(ctx)
}

func (i *Instance) initFromTemplate(ctx context.Context) error {
	_, err := i.container.adminConn.Exec(
		ctx,
		fmt.Sprintf(
			"create database %s template %s owner %s",
			i.name, containerTemplateDatabase, containerTemplateUser,
		),
	)
	if err != nil {
		return fmt.Errorf("failed to create database '%s' from template: %w", i.name, err)
	}
	return nil
}

func (i *Instance) initFromSource(ctx context.Context) error {
	_, err := i.container.adminConn.Exec(
		ctx,
		fmt.Sprintf(
			"create database %s template %s owner %s",
			i.name, i.source.name, containerTemplateUser,
		),
	)
	if err != nil {
		return fmt.Errorf("failed to create database '%s' from source '%s': %w", i.name, i.source.name, err)
	}
	return nil
}

func (i *Instance) initFromScratch(ctx context.Context) error {
	_, err := i.container.adminConn.Exec(
		ctx,
		fmt.Sprintf(
			"create database %s owner %s",
			i.name, containerTemplateUser,
		),
	)
	if err != nil {
		return fmt.Errorf("failed to create database '%s' from scratch: %w", i.name, err)
	}
	tool, err := NewTool().
		SetLogger(i.container.logger).
		SetURL(i.url).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create database tool: %w", err)
	}
	err = tool.Migrate(ctx, *i.version)
	if err != nil {
		return fmt.Errorf("failed to run migrations: %w", err)
	}
	return nil
}

// Url returns the connection URL for this database instance.
func (i *Instance) Url(ctx context.Context) (result string, err error) {
	err = i.initIfNeeded(ctx)
	if err != nil {
		return
	}
	result = i.url
	return
}

// Pool creates and returns a new connection pool for this instance. The caller is responsible for closing the pool
// when it is no longer needed.
func (i *Instance) Pool(ctx context.Context) (result *pgxpool.Pool, err error) {
	err = i.initIfNeeded(ctx)
	if err != nil {
		return
	}
	result, err = pgxpool.New(ctx, i.url)
	if err != nil {
		err = fmt.Errorf("failed to create connection pool: %w", err)
	}
	return
}

// Connnection returns a new database connection for this instance. The caller is responsible for closing the connection
// when it is no longer needed.
func (i *Instance) Connection(ctx context.Context) (result *pgx.Conn, err error) {
	err = i.initIfNeeded(ctx)
	if err != nil {
		return
	}
	conn, err := pgx.Connect(ctx, i.url)
	if err != nil {
		err = fmt.Errorf("failed to create database connection: %w", err)
		return
	}
	result = conn
	return
}

// Close deletes the database that was created for this instance.
func (i *Instance) Close(ctx context.Context) error {
	i.lock.Lock()
	defer i.lock.Unlock()
	if i.name == "" {
		return nil
	}
	_, err := i.container.adminConn.Exec(
		ctx,
		fmt.Sprintf(
			`drop database if exists %s with (force)`,
			i.name,
		))
	if err != nil {
		return fmt.Errorf("failed to drop database '%s': %w", i.name, err)
	}
	return nil
}

// containerTools is the list of container tools that we will try to use to start the database server container, in
// order of preference.
var containerTools = []string{
	"podman",
	"docker",
}

// containerImage is the PostgreSQL container image. This is the same sclorg image used by the integration test Helm
// chart.
const containerImage = "quay.io/sclorg/postgresql-18-c10s" +
	"@sha256:6be2c9d855f06fb665257a6b0911676a38d740be7022cc61acee1c99a832b1b2"

// containerConfigPath is the path inside the container where the custom configuration file is mounted. The sclorg image
// includes all *.conf files from this directory at the end of the generated postgresql.conf.
const containerConfigPath = "/opt/app-root/src/postgresql-cfg/custom.conf"

// containerConfigText is the PostgreSQL configuration written to a temporary file on the host and bind-mounted into the
// container. It disables durability features to speed up tests and configures logging so that all statements are
// visible in the container output.
const containerConfigText = `
fsync = off
log_destination = 'stderr'
log_statement = 'all'
logging_collector = off
`

// containerTemplateDatabase is the name of the template database that is created when the container is started.
const containerTemplateDatabase = "d"

// containerTemplateUser is the name of the user that is created when the container is started.
const containerTemplateUser = "u"
