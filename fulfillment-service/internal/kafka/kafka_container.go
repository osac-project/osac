/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package kafka

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/IBM/sarama"
	"github.com/cenkalti/backoff/v4"

	"github.com/osac-project/osac/fulfillment-service/internal/logging"
)

// ContainerBuilder contains the data and logic needed to create a Kafka broker container. Don't create instances of
// this type directly, use the NewContainer function instead.
type ContainerBuilder struct {
	logger *slog.Logger
	tool   string
}

// Container knows how to start a Kafka broker inside a container. It is intended for use in unit tests where an
// ephemeral Kafka instance is needed. Log and metadata directories stay inside the container filesystem and are
// discarded when the container is removed. It should not be used to create brokers for production environments.
type Container struct {
	logger    *slog.Logger
	tool      string
	id        string
	host      string
	port      string
	outWriter *logging.Writer
	errWriter *logging.Writer
	runCmd    *exec.Cmd
	runDone   chan struct{}
	runErr    error
}

// NewContainer creates a builder that can then be used to configure and create a Kafka broker container. The resulting
// container starts a Kafka broker using podman or docker and is intended exclusively for unit tests. Do not use it to
// create brokers for production environments.
func NewContainer() *ContainerBuilder {
	return &ContainerBuilder{}
}

// SetLogger sets the logger that the container will use to write messages to the log. This is mandatory.
func (b *ContainerBuilder) SetLogger(value *slog.Logger) *ContainerBuilder {
	b.logger = value
	return b
}

// SetTool sets the tool used to start the Kafka broker container. This is optional, by default it will try to use
// 'podman', and if that is not available it will try to use 'docker'.
func (b *ContainerBuilder) SetTool(value string) *ContainerBuilder {
	b.tool = value
	return b
}

// Build uses the information stored in the builder to create the Kafka broker container object. The container is not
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

	// Prepare writers to write the output of the commands to the log:
	outLogger := b.logger.With(
		slog.String("stream", "stdout"),
	)
	outWriter, err := logging.NewWriter().
		SetLogger(outLogger).
		SetLevel(slog.LevelDebug).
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
		Build()
	if err != nil {
		err = fmt.Errorf("failed to create writer for command errors: %w", err)
		return
	}

	// Create the container object:
	result = &Container{
		logger:    b.logger,
		tool:      tool,
		outWriter: outWriter,
		errWriter: errWriter,
	}
	return
}

// selectTool selects the tool to use to start the Kafka broker container.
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

// Start starts the Kafka broker inside a container and waits until it is ready to accept connections. If startup fails
// the container is removed before returning, and it is safe to call Stop afterwards: whatever a failed startup left
// behind is removed, and there is nothing to do when the container was never created.
func (c *Container) Start(ctx context.Context) (err error) {
	// Kafka brokers advertise the address that clients reconnect to, so the advertised listener must be the host
	// address of the published port, and it must be known before the broker starts. Reserve that port upfront and
	// publish it explicitly, instead of letting the container runtime pick one and injecting it into a container that
	// waits for it: that two-phase startup hangs forever when the runtime is slow to create the container, for
	// example while it pulls the image. If another process takes the reserved port in the meantime the runtime fails
	// the run immediately, which the caller can see and retry.
	err = c.reserveHostPort()
	if err != nil {
		return err
	}

	// Start the container in the foreground so that its stdout and stderr are piped directly to the log writers,
	// without going through the container runtime's log file. This avoids the latency introduced by conmon writing
	// to a file and `podman logs` tailing it. The image's own entrypoint starts the broker right away, configured
	// with the reserved host port as its advertised listener.
	c.id = fmt.Sprintf("osac-kafka-%08x", rand.Uint32())
	c.runCmd = exec.Command(c.tool, c.runArgs()...) // #nosec G204
	c.runCmd.Stdout = c.outWriter
	c.runCmd.Stderr = c.errWriter
	c.runCmd.WaitDelay = time.Second
	err = c.runCmd.Start()
	if err != nil {
		return fmt.Errorf("failed to start Kafka container: %w", err)
	}
	c.runDone = make(chan struct{})
	go func() {
		c.runErr = c.runCmd.Wait()
		close(c.runDone)
	}()

	// Wait till the Kafka broker is responding, using exponential backoff. The backoff has no elapsed-time limit of
	// its own: the caller's context bounds the wait, and a fixed budget can be exhausted by a slow image pull on a
	// fresh runner before the container even exists. A launcher that exits, for example because the reserved port was
	// taken or the image can't be pulled, fails the wait immediately instead of retrying until the context expires.
	connectBo := backoff.NewExponentialBackOff()
	connectBo.InitialInterval = 200 * time.Millisecond
	connectBo.MaxInterval = 2 * time.Second
	connectBo.MaxElapsedTime = 0
	err = backoff.Retry(func() error {
		if err := c.checkRunExit(); err != nil {
			return backoff.Permanent(err)
		}
		return c.ping(ctx)
	}, backoff.WithContext(connectBo, ctx))
	if err != nil {
		return errors.Join(err, c.stopRun(ctx))
	}

	return nil
}

func (c *Container) runArgs() []string {
	listeners := fmt.Sprintf(
		"PLAINTEXT://0.0.0.0:%s,CONTROLLER://0.0.0.0:%s",
		containerClientPort, containerControllerPort,
	)
	advertised := fmt.Sprintf("PLAINTEXT://%s", c.Brokers())
	quorumVoters := fmt.Sprintf("1@127.0.0.1:%s", containerControllerPort)
	return []string{
		"run",
		"--name", c.id,
		"--rm",
		"--publish", fmt.Sprintf("127.0.0.1:%s:%s", c.port, containerClientPort),
		"--env", "KAFKA_NODE_ID=1",
		"--env", "KAFKA_PROCESS_ROLES=broker,controller",
		"--env", "KAFKA_LISTENERS=" + listeners,
		"--env", "KAFKA_ADVERTISED_LISTENERS=" + advertised,
		"--env", "KAFKA_LISTENER_SECURITY_PROTOCOL_MAP=CONTROLLER:PLAINTEXT,PLAINTEXT:PLAINTEXT",
		"--env", "KAFKA_CONTROLLER_LISTENER_NAMES=CONTROLLER",
		"--env", "KAFKA_CONTROLLER_QUORUM_VOTERS=" + quorumVoters,
		"--env", "KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR=1",
		"--env", "KAFKA_TRANSACTION_STATE_LOG_REPLICATION_FACTOR=1",
		"--env", "KAFKA_TRANSACTION_STATE_LOG_MIN_ISR=1",
		"--env", "KAFKA_GROUP_INITIAL_REBALANCE_DELAY_MS=0",
		"--env", "KAFKA_NUM_PARTITIONS=1",
		"--env", "KAFKA_AUTO_CREATE_TOPICS_ENABLE=true",
		"--env", "KAFKA_HEAP_OPTS=-Xmx256m -Xms256m",
		containerImage,
	}
}

// reserveHostPort reserves a free TCP port on the loopback interface for the Kafka client listener and stores it in
// the container's host and port fields. The port is released before the container starts, so the container runtime
// has to bind it itself; if another process takes it in the meantime, the run fails immediately and visibly instead
// of the startup waiting for a port mapping that never appears.
func (c *Container) reserveHostPort() error {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("failed to reserve host port for the Kafka client listener: %w", err)
	}
	port := fmt.Sprintf("%d", listener.Addr().(*net.TCPAddr).Port)
	err = listener.Close()
	if err != nil {
		return fmt.Errorf("failed to release reserved host port: %w", err)
	}

	// Store the host and port:
	c.host = "127.0.0.1"
	c.port = port
	return nil
}

// checkRunExit returns an error if the container launcher has already exited. It allows callers that wait for the
// container to become ready to fail fast instead of waiting for their own timeout when the container can never start,
// for example because the image can't be pulled or the published port is already in use.
func (c *Container) checkRunExit() error {
	select {
	case <-c.runDone:
		if c.runErr != nil {
			return fmt.Errorf("kafka container exited during startup: %w", c.runErr)
		}
		return errors.New("kafka container exited during startup")
	default:
		return nil
	}
}

func (c *Container) ping(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	config := sarama.NewConfig()
	config.Version = sarama.V4_3_1_0
	config.Net.DialTimeout = time.Second
	config.Net.ReadTimeout = time.Second
	config.Net.WriteTimeout = time.Second
	config.Metadata.Retry.Max = 0
	config.Metadata.Timeout = time.Second
	client, err := sarama.NewClient([]string{c.Brokers()}, config)
	if err != nil {
		return err
	}
	defer func() {
		_ = client.Close()
	}()
	if len(client.Brokers()) == 0 {
		return errors.New("kafka broker list is empty")
	}
	return nil
}

// Stop stops the Kafka broker and removes the container. Cleanup gets its own bounded budget, so it makes progress
// even when the context passed by the caller has already expired, and it never waits for the container longer than
// that budget.
func (c *Container) Stop(ctx context.Context) error {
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
	killCmd := exec.CommandContext(killCtx, c.tool, "kill", c.id) // #nosec G204
	killCmd.Stdout = c.outWriter
	killCmd.Stderr = c.errWriter
	killCmd.WaitDelay = time.Second
	killErr := killCmd.Run()
	if killErr != nil {
		c.logger.DebugContext(ctx, "Failed to kill Kafka container by name", slog.Any("error", killErr))
	}

	var reapErr error
	select {
	case <-c.runDone:
		// ErrWaitDelay means the kill command succeeded but a descendant held an output pipe open.
		if killErr == nil || errors.Is(killErr, exec.ErrWaitDelay) {
			return nil
		}
	case <-killCtx.Done():
		// A named kill can miss while run is still creating the container, for example while it pulls the image.
		// Terminate the launcher itself before removing by name again. Wait for its existing Wait goroutine to reap
		// it and drain its output.
		if err := c.runCmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			reapErr = fmt.Errorf("failed to kill Kafka container launcher: %w", err)
		}
		reapCtx, cancelReap := context.WithTimeout(ctx, 2*time.Second)
		select {
		case <-c.runDone:
		case <-reapCtx.Done():
			reapErr = errors.Join(reapErr, fmt.Errorf("waiting for Kafka container launcher: %w", reapCtx.Err()))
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
		cmd := exec.CommandContext(ctx, c.tool, "rm", "-f", "-v", c.id) // #nosec G204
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
			return fmt.Errorf("failed to remove Kafka container: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Brokers returns the bootstrap server address advertised to Kafka clients, in host:port form.
func (c *Container) Brokers() string {
	return net.JoinHostPort(c.host, c.port)
}

// Config creates a Sarama configuration for connecting to the broker.
func (c *Container) Config() (*sarama.Config, error) {
	if c.host == "" || c.port == "" {
		return nil, errors.New("container is not started")
	}
	tool, err := NewTool().
		SetLogger(c.logger).
		SetProperties(fmt.Sprintf("%s=%s", brokersProperty, c.Brokers())).
		SetInsecure(true).
		Build()
	if err != nil {
		return nil, err
	}
	return tool.Config(), nil
}

// containerTools is the list of container tools that we will try to use to start the Kafka broker container, in order
// of preference.
var containerTools = []string{
	"podman",
	"docker",
}

// containerImage is the Apache Kafka 4.3.1 KRaft combined-mode image used by unit tests.
const containerImage = "docker.io/apache/kafka@sha256:77e3df9054047a88b520d0cc46e16696d3b22022e1d580aeccd2632df6532837"

// containerClientPort is the client listener port inside the container that is published to the host.
const containerClientPort = "9092"

// containerControllerPort is the KRaft controller port inside the container. It is not published to the host.
const containerControllerPort = "9093"
