/*
Copyright (c) 2026 Red Hat, Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except
in compliance with the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package database

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	imageInspectTimeout = 30 * time.Second
	imagePullTimeout    = 5 * time.Minute
	portReadyTimeout    = 60 * time.Second
	connectReadyTimeout = 60 * time.Second
	probeTimeout        = 3 * time.Second
	stopTimeout         = 10 * time.Second
	waitDelay           = time.Second
)

// Container manages a PostgreSQL instance in podman/docker for integration
// tests. Lives in internal/database (not a _test.go file) because test files
// in other packages (projection/) import it.
type Container struct {
	logger        logr.Logger
	tool          string
	id            string
	host          string
	port          string
	adminPassword string
	userPassword  string
	configFile    string
	adminConn     *pgx.Conn
	runCmd        *exec.Cmd
	runDone       chan struct{}
	runErr        error
	logFile       string
	lock          sync.Mutex
	count         int
	instances     []*Instance
}

func NewContainer(logger logr.Logger) (*Container, error) {
	tool, err := selectTool()
	if err != nil {
		return nil, fmt.Errorf("selecting container tool: %w", err)
	}
	logger.Info("selected container tool", "tool", tool)

	return newContainer(logger, tool), nil
}

func newContainer(logger logr.Logger, tool string) *Container {
	return &Container{
		logger:        logger,
		tool:          tool,
		adminPassword: randomHex(),
		userPassword:  randomHex(),
	}
}

func (c *Container) Start(ctx context.Context) (err error) {
	defer func() {
		if err != nil {
			if stopErr := c.Stop(context.WithoutCancel(ctx)); stopErr != nil {
				c.logger.Error(stopErr, "cleaning up failed database container")
			}
		}
	}()

	configFile, err := createConfigFile()
	if err != nil {
		return err
	}
	c.configFile = configFile

	logFile, err := os.CreateTemp("", "osac-metering-db-*.log")
	if err != nil {
		return fmt.Errorf("creating container log file: %w", err)
	}
	c.logFile = logFile.Name()
	defer func() {
		if closeErr := logFile.Close(); closeErr != nil {
			c.logger.Error(closeErr, "closing database container log file")
		}
	}()

	if err = c.prepareImage(ctx, logFile); err != nil {
		return err
	}

	c.id = fmt.Sprintf("osac-metering-db-%08x", rand.Uint32())
	// The run command must outlive the startup context: callers cancel the
	// context they start the container with as soon as Start returns, and the
	// container runs until Stop kills it.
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
	c.runCmd.Stdout = logFile
	c.runCmd.Stderr = logFile
	c.runCmd.WaitDelay = waitDelay
	if err = c.runCmd.Start(); err != nil {
		return fmt.Errorf("starting database container: %w", err)
	}
	c.runDone = make(chan struct{})
	go func() {
		c.runErr = c.runCmd.Wait()
		close(c.runDone)
	}()

	if err = c.waitForPort(ctx); err != nil {
		return err
	}
	if err = c.waitForConnection(ctx); err != nil {
		return err
	}

	if _, err = c.adminConn.Exec(ctx,
		fmt.Sprintf("CREATE USER %s WITH PASSWORD '%s'", containerUser, c.userPassword)); err != nil {
		return fmt.Errorf("creating shared user: %w", err)
	}

	templateDB := "metering_template"
	if _, err = c.adminConn.Exec(ctx,
		fmt.Sprintf("CREATE DATABASE %s OWNER %s", templateDB, containerUser)); err != nil {
		return fmt.Errorf("creating template database: %w", err)
	}

	templateURL := fmt.Sprintf(
		"postgres://%s:%s@%s:%s/%s?sslmode=disable",
		containerUser, c.userPassword, c.host, c.port, templateDB,
	)
	templatePool, err := pgxpool.New(ctx, templateURL)
	if err != nil {
		return fmt.Errorf("creating template database pool: %w", err)
	}
	if err := InitializeSchema(ctx, templatePool); err != nil {
		templatePool.Close()
		return fmt.Errorf("initializing template database schema: %w", err)
	}
	templatePool.Close()

	if _, err = c.adminConn.Exec(ctx,
		fmt.Sprintf("ALTER DATABASE %s IS_TEMPLATE true", templateDB)); err != nil {
		return fmt.Errorf("marking template database: %w", err)
	}

	return nil
}

func (c *Container) prepareImage(ctx context.Context, output io.Writer) error {
	inspectCtx, cancel := context.WithTimeout(ctx, imageInspectTimeout)
	inspect := exec.CommandContext(inspectCtx, c.tool, "image", "inspect", containerImage)
	inspect.WaitDelay = waitDelay
	inspectErr := inspect.Run()
	cancel()
	if inspectErr == nil {
		return nil
	}

	pullCtx, cancelPull := context.WithTimeout(ctx, imagePullTimeout)
	defer cancelPull()
	pull := exec.CommandContext(pullCtx, c.tool, "pull", "--quiet", containerImage)
	pull.Stdout = output
	pull.Stderr = output
	pull.WaitDelay = waitDelay
	if err := pull.Run(); err != nil {
		return fmt.Errorf("preparing database image: %w", err)
	}
	return nil
}

func (c *Container) runExited() error {
	if c.runDone == nil {
		return nil
	}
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

func (c *Container) Stop(ctx context.Context) error {
	stopCtx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	defer func() {
		if c.configFile != "" {
			c.removeTempFile(c.configFile)
		}
		if c.logFile != "" {
			c.removeTempFile(c.logFile)
		}
	}()

	if c.runCmd != nil && c.runDone != nil {
		shouldKill := true
		select {
		case <-c.runDone:
			shouldKill = c.runErr != nil
		default:
		}
		if shouldKill && c.id != "" {
			killCmd := exec.CommandContext(stopCtx, c.tool, "kill", c.id)
			killCmd.WaitDelay = waitDelay
			if err := killCmd.Run(); err != nil {
				c.logger.Error(err, "killing database container")
			}
		}
		select {
		case <-c.runDone:
		case <-stopCtx.Done():
			if killErr := c.runCmd.Process.Kill(); killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
				c.logger.Error(killErr, "terminating database container runtime process")
			}
			return stopCtx.Err()
		}
	}

	if c.adminConn != nil {
		if closeErr := c.adminConn.Close(stopCtx); closeErr != nil {
			c.logger.Error(closeErr, "closing database admin connection")
		}
		c.adminConn = nil
	}

	c.lock.Lock()
	c.instances = nil
	c.lock.Unlock()

	return nil
}

func (c *Container) removeTempFile(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		c.logger.Error(err, "removing database container temp file", "path", path)
	}
}

type Instance struct {
	container *Container
	name      string
	url       string
	lock      sync.Mutex
}

func (c *Container) NewInstance() *Instance {
	inst := &Instance{container: c}
	c.lock.Lock()
	c.instances = append(c.instances, inst)
	c.lock.Unlock()
	return inst
}

func (i *Instance) init(ctx context.Context) error {
	i.lock.Lock()
	defer i.lock.Unlock()
	if i.name != "" {
		return nil
	}

	i.container.lock.Lock()
	i.container.count++
	i.name = fmt.Sprintf("metering_test%d", i.container.count)
	i.container.lock.Unlock()

	i.url = fmt.Sprintf(
		"postgres://%s:%s@%s:%s/%s?sslmode=disable",
		containerUser, i.container.userPassword, i.container.host, i.container.port, i.name,
	)

	_, err := i.container.adminConn.Exec(ctx,
		fmt.Sprintf("CREATE DATABASE %s TEMPLATE metering_template OWNER %s",
			i.name, containerUser))
	if err != nil {
		return fmt.Errorf("creating database %s from template: %w", i.name, err)
	}
	return nil
}

func (i *Instance) Pool(ctx context.Context) (*pgxpool.Pool, error) {
	if err := i.init(ctx); err != nil {
		return nil, err
	}
	pool, err := pgxpool.New(ctx, i.url)
	if err != nil {
		return nil, fmt.Errorf("creating connection pool: %w", err)
	}
	return pool, nil
}

func (i *Instance) Close(ctx context.Context) error {
	i.lock.Lock()
	defer i.lock.Unlock()
	if i.name == "" || i.container.adminConn == nil {
		return nil
	}
	_, err := i.container.adminConn.Exec(ctx,
		fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", i.name))
	if err != nil {
		return fmt.Errorf("dropping database %s: %w", i.name, err)
	}
	return nil
}

func (c *Container) waitForPort(ctx context.Context) error {
	deadline := time.After(portReadyTimeout)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	for {
		if err := c.runExited(); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for database container port: %w", ctx.Err())
		case <-deadline:
			return errors.New("waiting for database container port: timed out waiting for container port")
		case <-ticker.C:
			probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
			portOut := &bytes.Buffer{}
			portCmd := exec.CommandContext(probeCtx, c.tool, "port", c.id, "5432/tcp")
			portCmd.Stdout = portOut
			portCmd.WaitDelay = waitDelay
			probeErr := portCmd.Run()
			cancel()
			if err := c.runExited(); err != nil {
				return err
			}
			if probeErr != nil {
				continue
			}
			lines := strings.Split(portOut.String(), "\n")
			if len(lines) < 1 || strings.TrimSpace(lines[0]) == "" {
				continue
			}
			host, port, err := net.SplitHostPort(strings.TrimSpace(lines[0]))
			if err != nil {
				continue
			}
			if host == "0.0.0.0" {
				host = "127.0.0.1"
			}
			c.host = host
			c.port = port
			return nil
		}
	}
}

func (c *Container) waitForConnection(ctx context.Context) error {
	deadline := time.After(connectReadyTimeout)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	adminURL := fmt.Sprintf(
		"postgres://postgres:%s@%s:%s/postgres?sslmode=disable&connect_timeout=1",
		c.adminPassword, c.host, c.port,
	)

	for {
		if err := c.runExited(); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for database connection: %w", ctx.Err())
		case <-deadline:
			return errors.New("waiting for database connection: timed out waiting for database connection")
		case <-ticker.C:
			conn, err := pgx.Connect(ctx, adminURL)
			if err != nil {
				continue
			}
			c.adminConn = conn
			return nil
		}
	}
}

func selectTool() (string, error) {
	for _, tool := range []string{"podman", "docker"} {
		path, err := exec.LookPath(tool)
		if err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("neither podman nor docker found in PATH")
}

func createConfigFile() (string, error) {
	f, err := os.CreateTemp("", "osac-metering-db-*.conf")
	if err != nil {
		return "", fmt.Errorf("creating config file: %w", err)
	}
	if _, err := f.WriteString(containerConfigText); err != nil {
		_ = os.Remove(f.Name())
		return "", fmt.Errorf("writing config file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(f.Name())
		return "", fmt.Errorf("closing config file: %w", err)
	}
	if err := os.Chmod(f.Name(), 0644); err != nil {
		_ = os.Remove(f.Name())
		return "", fmt.Errorf("setting config file permissions: %w", err)
	}
	return f.Name(), nil
}

func randomHex() string {
	return fmt.Sprintf("%016x%016x", rand.Uint64(), rand.Uint64())
}

const containerUser = "metering"

const containerImage = "quay.io/sclorg/postgresql-18-c10s" +
	"@sha256:6be2c9d855f06fb665257a6b0911676a38d740be7022cc61acee1c99a832b1b2"

const containerConfigPath = "/opt/app-root/src/postgresql-cfg/custom.conf"

const containerConfigText = `
fsync = off
log_destination = 'stderr'
log_statement = 'all'
logging_collector = off
`
