/*
Copyright (c) 2026 Red Hat, Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in
compliance with the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package database

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
)

const (
	fakeToolEnv  = "OSAC_TEST_CONTAINER_TOOL"
	fakeStateEnv = "FAKE_CONTAINER_STATE"
	fakeHangEnv  = "FAKE_KILL_HANGS"
)

// TestMain doubles as the fake container runtime CLI. Tests inject os.Args[0]
// as Container.tool with fakeToolEnv set, so the production exec.Command,
// Wait, and Process.Kill paths run against a real subprocess.
func TestMain(m *testing.M) {
	if os.Getenv(fakeToolEnv) == "1" {
		os.Exit(runFakeContainerTool())
	}
	os.Exit(m.Run())
}

func runFakeContainerTool() int {
	if len(os.Args) < 2 {
		return 2
	}
	state := os.Getenv(fakeStateEnv)
	switch os.Args[1] {
	case "image":
		return 0
	case "run":
		if err := os.WriteFile(filepath.Join(state, "run.pid"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			return 2
		}
		time.Sleep(30 * time.Second)
		return 0
	case "port":
		return 1
	case "kill":
		if os.Getenv(fakeHangEnv) == "1" {
			time.Sleep(30 * time.Second)
			return 0
		}
		if err := os.WriteFile(filepath.Join(state, "killed"), nil, 0o600); err != nil {
			return 2
		}
		data, err := os.ReadFile(filepath.Join(state, "run.pid"))
		if err != nil {
			return 1
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil {
			return 1
		}
		process, err := os.FindProcess(pid)
		if err != nil {
			return 1
		}
		if err := process.Kill(); err != nil {
			return 1
		}
		return 0
	default:
		return 2
	}
}

func fakeContainerState(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(fakeStateEnv, dir)
	t.Setenv(fakeToolEnv, "1")
	return dir
}

func requireStateFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected %s to exist: %v", path, err)
	}
}

func requireMissingFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s to be removed, got %v", path, err)
	}
}

func waitForStateFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}

func TestContainerStartFailureKillsAndReaps(t *testing.T) {
	state := fakeContainerState(t)
	container := newContainer(logr.Discard(), os.Args[0])

	// Cancel only after the run command started, so image preparation time is
	// never charged to the startup context this test is about.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan error, 1)
	go func() { started <- container.Start(ctx) }()
	waitForStateFile(t, filepath.Join(state, "run.pid"))
	cancel()

	var err error
	select {
	case err = <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("container startup did not return after cancellation")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected startup cancellation, got %v", err)
	}

	requireStateFile(t, filepath.Join(state, "killed"))
	select {
	case <-container.runDone:
	case <-time.After(2 * time.Second):
		t.Fatal("container run command was not reaped")
	}

	if container.configFile == "" || container.logFile == "" {
		t.Fatalf("expected temp file paths, got config %q log %q", container.configFile, container.logFile)
	}
	requireMissingFile(t, container.configFile)
	requireMissingFile(t, container.logFile)

	// A child that inherited the runner's descriptors can hold its output pipe
	// open after the test binary exits, which is what hung the CI runner.
	if container.runCmd.Stdout == os.Stdout || container.runCmd.Stderr == os.Stderr {
		t.Fatal("container output inherits the test runner's descriptors")
	}

	if err := container.Stop(context.Background()); err != nil {
		t.Fatalf("second stop: %v", err)
	}
}

func TestContainerStopIsBoundedWhenKillHangs(t *testing.T) {
	fakeContainerState(t)
	t.Setenv(fakeHangEnv, "1")
	container := newContainer(logr.Discard(), os.Args[0])
	container.id = "test"
	container.runCmd = exec.Command("sleep", "30")
	if err := container.runCmd.Start(); err != nil {
		t.Fatal(err)
	}
	container.runDone = make(chan struct{})
	go func() {
		container.runErr = container.runCmd.Wait()
		close(container.runDone)
	}()
	defer func() {
		_ = container.runCmd.Process.Kill()
		<-container.runDone
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := container.Stop(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected stop deadline, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("stop took %s, want less than 2s", elapsed)
	}
	select {
	case <-container.runDone:
	case <-time.After(2 * time.Second):
		t.Fatal("container run command was not reaped after stop timeout")
	}
	if container.runCmd.ProcessState == nil {
		t.Fatal("container run command has no process state after stop timeout")
	}
}
