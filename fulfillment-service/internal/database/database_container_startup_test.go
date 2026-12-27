/*
Copyright (c) 2026 Red Hat, Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package database

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testContainerTool(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "container-tool")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func testContainer(t *testing.T, tool string) *Container {
	t.Helper()
	container, err := NewContainer().
		SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil))).
		SetTool(tool).
		Build()
	if err != nil {
		t.Fatal(err)
	}
	return container
}

func TestContainerEnsureImage(t *testing.T) {
	for _, test := range []struct {
		name          string
		inspect       string
		pull          string
		callerTimeout time.Duration
		retryInterval time.Duration
		pulls         int
		errText       string
		errIs         error
	}{
		{name: "local image is not pulled", inspect: "exit 0", pull: "exit 1", pulls: 0},
		{name: "missing image is pulled", inspect: "exit 1", pull: "exit 0", pulls: 1},
		{
			name:    "failed pull is retried",
			inspect: "exit 1",
			pull:    `[ "$(wc -l < "$FAKE_CONTAINER_STATE/pulls")" -ge 2 ]`,
			pulls:   2,
		},
		{
			name:    "stalled pull is retried",
			inspect: "exit 1",
			pull:    `[ "$(wc -l < "$FAKE_CONTAINER_STATE/pulls")" -ge 2 ] || exec sleep 30`,
			pulls:   2,
		},
		{
			name:    "persistent failure is reported",
			inspect: "exit 1",
			pull:    "echo registry unavailable >&2; exit 1",
			pulls:   3,
			errText: "registry unavailable",
		},
		{
			name:          "caller deadline stops the pull",
			inspect:       "exit 1",
			pull:          "exec sleep 30",
			callerTimeout: 500 * time.Millisecond,
			pulls:         1,
			errIs:         context.DeadlineExceeded,
		},
		{
			name:          "caller deadline stops the wait between pulls",
			inspect:       "exit 1",
			pull:          "echo registry unavailable >&2; exit 1",
			callerTimeout: 500 * time.Millisecond,
			retryInterval: 20 * time.Second,
			pulls:         1,
			errText:       "registry unavailable",
			errIs:         context.DeadlineExceeded,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			stateDir := t.TempDir()
			t.Setenv("FAKE_CONTAINER_STATE", stateDir)
			container := testContainer(t, testContainerTool(t, `case "$1" in
image)
  `+test.inspect+`
  ;;
pull)
  echo "$3" >> "$FAKE_CONTAINER_STATE/pulls"
  `+test.pull+`
  ;;
esac
`))
			ctx := context.Background()
			attemptTimeout := time.Second
			if test.callerTimeout != 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, test.callerTimeout)
				defer cancel()
				attemptTimeout = 20 * time.Second
			}
			start := time.Now()
			err := container.ensureImage(ctx, attemptTimeout, max(test.retryInterval, 10*time.Millisecond))
			if elapsed := time.Since(start); elapsed > 10*time.Second {
				t.Errorf("image preparation was not bounded: %s", elapsed)
			}
			if test.errText == "" && test.errIs == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), containerImage) || !strings.Contains(err.Error(), test.errText) {
					t.Fatalf("expected an error with the image and %q, got %v", test.errText, err)
				}
				if test.errIs != nil && !errors.Is(err, test.errIs) {
					t.Fatalf("expected %v, got %v", test.errIs, err)
				}
			}
			pulls, err := os.ReadFile(filepath.Join(stateDir, "pulls"))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if want := strings.Repeat(containerImage+"\n", test.pulls); string(pulls) != want {
				t.Fatalf("expected %d pulls of the image, got %q", test.pulls, pulls)
			}
		})
	}
}

func TestContainerPortDiscoveryDeadline(t *testing.T) {
	tool := testContainerTool(t, "printf x >> \"$2\"\nexec sleep 5\n")
	container := testContainer(t, tool)
	marker := filepath.Join(t.TempDir(), "attempts")
	container.id = marker
	start := time.Now()
	err := container.waitForPort(context.Background(), 350*time.Millisecond, 50*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected port discovery deadline, got %v", err)
	}
	for _, text := range []string{"failed to find database container port after ", "last attempt: failed to query container port"} {
		if !strings.Contains(err.Error(), text) {
			t.Fatalf("expected error to contain %q, got %v", text, err)
		}
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("port discovery exceeded its deadline by too much: %s", elapsed)
	}
	attempts, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if len(attempts) < 2 {
		t.Fatalf("expected retry after a blocked port command, got %d attempts", len(attempts))
	}
}

func TestContainerConnectDeadline(t *testing.T) {
	t.Setenv("FAKE_CONTAINER_STATE", t.TempDir())
	// Reserve a port and close it, so that connections to it are refused:
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	container := testContainer(t, testContainerTool(t, `case "$1" in
run)
  echo "$$" > "$FAKE_CONTAINER_STATE/pid"
  exec sleep 30
  ;;
kill) kill "$(cat "$FAKE_CONTAINER_STATE/pid")" ;;
port) echo `+address+` ;;
esac
`))
	t.Cleanup(func() {
		if err := container.Stop(context.Background()); err != nil {
			t.Errorf("failed to clean up container: %v", err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = container.Start(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected connection deadline, got %v", err)
	}
	for _, text := range []string{"failed to connect to database container after ", "last attempt: ", "connection refused"} {
		if !strings.Contains(err.Error(), text) {
			t.Errorf("expected error to contain %q, got %v", text, err)
		}
	}
	for _, secret := range []string{container.adminPassword, "postgres://"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error discloses the connection URL or password")
		}
	}
}

func TestContainerLaunchFailureCleanup(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("FAKE_CONTAINER_STATE", stateDir)
	tool := testContainerTool(t, `case "$1" in
run)
  touch "$FAKE_CONTAINER_STATE/container"
  exit 23
  ;;
port) exit 1 ;;
kill)
  touch "$FAKE_CONTAINER_STATE/killed"
  rm "$FAKE_CONTAINER_STATE/container"
  ;;
esac
`)
	container := testContainer(t, tool)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var configFile string
	t.Run("startup", func(t *testing.T) {
		// Cleanup must already be registered when startup reports an error.
		t.Cleanup(func() {
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), time.Second)
			defer cleanupCancel()
			if err := container.Stop(cleanupCtx); err != nil {
				t.Errorf("failed to clean up container: %v", err)
			}
		})
		err := container.Start(ctx)
		if err == nil || !strings.Contains(err.Error(), "database container exited during startup: exit status 23") {
			t.Fatalf("expected asynchronous launch failure, got %v", err)
		}
		configFile = container.configFile
	})
	if _, err := os.Stat(configFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("configuration file should be removed after failed startup: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "killed")); err != nil {
		t.Fatalf("cleanup did not kill the container after the run command failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "container")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("container remains after failed startup cleanup: %v", err)
	}
}

func TestContainerPortFailureCleanup(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("FAKE_CONTAINER_STATE", stateDir)
	tool := testContainerTool(t, `case "$1" in
run)
  printf '%s' "$$" > "$FAKE_CONTAINER_STATE/pid"
  exec sleep 5
  ;;
port)
  while [ ! -s "$FAKE_CONTAINER_STATE/pid" ]; do sleep 0.01; done
  exec sleep 5
  ;;
kill)
  printf killed > "$FAKE_CONTAINER_STATE/killed"
  kill "$(cat "$FAKE_CONTAINER_STATE/pid")"
  sleep 3 &
  ;;
esac
`)
	container := testContainer(t, tool)
	var configFile string
	t.Run("startup", func(t *testing.T) {
		t.Cleanup(func() {
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cleanupCancel()
			start := time.Now()
			if err := container.Stop(cleanupCtx); err != nil {
				t.Errorf("failed to stop container after port failure: %v", err)
			}
			if elapsed := time.Since(start); elapsed > 2500*time.Millisecond {
				t.Errorf("cleanup exceeded the bounded kill wait: %s", elapsed)
			}
		})
		startCtx, startCancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		defer startCancel()
		if err := container.Start(startCtx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected port discovery deadline, got %v", err)
		}
		configFile = container.configFile
	})
	if _, err := os.Stat(filepath.Join(stateDir, "killed")); err != nil {
		t.Fatalf("cleanup did not kill the running container: %v", err)
	}
	select {
	case <-container.runDone:
	default:
		t.Fatal("foreground run command was not reaped")
	}
	if _, err := os.Stat(configFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("configuration file should be removed after failed startup: %v", err)
	}
}

func TestContainerLateCreationCleanup(t *testing.T) {
	for _, test := range []struct {
		name           string
		expiredContext bool
		creation       string
	}{
		{name: "background cleanup context", creation: "on-kill"},
		{name: "expired startup context", expiredContext: true, creation: "on-kill"},
		{name: "daemon creates after launcher is reaped", creation: "after-reap"},
		{name: "container never created"},
	} {
		t.Run(test.name, func(t *testing.T) {
			stateDir := t.TempDir()
			t.Setenv("FAKE_CONTAINER_STATE", stateDir)
			t.Setenv("FAKE_CONTAINER_CREATION", test.creation)
			tool := testContainerTool(t, `state=$FAKE_CONTAINER_STATE
case "$1" in
run)
  printf '%s\n' "$$" > "$state/pid"
  printf '%s\n' "$3" > "$state/name"
  exec sleep 30
  ;;
port) exit 1 ;;
kill)
  [ "$2" = "$(cat "$state/name")" ] || exit 2
  # The runtime reports a miss, then the container appears before cleanup can retry.
  touch "$state/missed"
  if [ "$FAKE_CONTAINER_CREATION" = on-kill ]; then touch "$state/container"; fi
  printf 'Error: no such container\n' >&2
  exit 1
  ;;
rm)
  [ "$2" = -f ] && [ "$3" = -v ] && [ "$4" = "$(cat "$state/name")" ] || exit 2
  if kill -0 "$(cat "$state/pid")" 2>/dev/null; then exit 2; fi
  if [ "$FAKE_CONTAINER_CREATION" = after-reap ] && [ ! -f "$state/remove-attempted" ]; then
    # Model a daemon completing a create request after the first post-reap lookup.
    touch "$state/remove-attempted" "$state/container"
    exit 0
  fi
  touch "$state/remove-attempted"
  if [ ! -f "$state/container" ]; then
    printf 'Error response from daemon: No such container: %s\n' "$4" >&2
    exit 1
  fi
  rm "$state/container" && printf '%s\n' "$4"
  ;;
esac
`)
			container := testContainer(t, tool)
			t.Cleanup(func() {
				if container.runDone != nil {
					_ = container.runCmd.Process.Kill()
					select {
					case <-container.runDone:
					case <-time.After(2 * time.Second):
						t.Error("test could not reap the fake launcher")
					}
				}
				_ = os.Remove(container.configFile)
			})
			startCtx, cancelStart := context.WithTimeout(context.Background(), 250*time.Millisecond)
			defer cancelStart()
			if err := container.Start(startCtx); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expected port discovery deadline, got %v", err)
			}
			configFile := container.configFile
			ready, cancelReady := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancelReady()
			for {
				if name, err := os.ReadFile(filepath.Join(stateDir, "name")); err == nil && strings.TrimSpace(string(name)) == container.id {
					break
				}
				select {
				case <-ready.Done():
					t.Fatal("fake launcher did not record the fixture name")
				case <-time.After(10 * time.Millisecond):
				}
			}

			// Prevent a regression from blocking the test on the foreground process.
			watchdog := time.AfterFunc(8*time.Second, func() { _ = container.runCmd.Process.Kill() })
			stopCtx := context.Background()
			if test.expiredContext {
				stopCtx = startCtx
			}
			err := container.Stop(stopCtx)
			if !watchdog.Stop() {
				t.Error("cleanup blocked until the watchdog killed the launcher")
			}
			if err != nil {
				t.Errorf("cleanup failed: %v", err)
			}
			if _, err := os.Stat(filepath.Join(stateDir, "missed")); err != nil {
				t.Errorf("cleanup did not encounter the initial miss: %v", err)
			}
			if _, err := os.Stat(filepath.Join(stateDir, "remove-attempted")); err != nil {
				t.Errorf("cleanup did not attempt removal after reaping the launcher: %v", err)
			}
			select {
			case <-container.runDone:
			default:
				t.Error("foreground launcher was not reaped")
			}
			for _, path := range []string{filepath.Join(stateDir, "container"), configFile} {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("fixture resource remains at %s: %v", path, err)
				}
			}
		})
	}
}
