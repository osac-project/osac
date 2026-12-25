/*
Copyright (c) 2026 Red Hat, Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"k8s.io/client-go/tools/clientcmd"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"

	registrationpause "github.com/osac-project/osac/fulfillment-service/it/fixtures/registration-pause"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, output io.Writer) (err error) {
	flags := flag.NewFlagSet("registration-pause", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	action := flags.String("action", "", "install, ready, bind, release, or cleanup")
	kubeconfig := flags.String("kubeconfig", "", "explicit kubeconfig file (no ambient fallback)")
	kubecontext := flags.String("context", "", "explicit context in that file")
	journal := flags.String("journal", "", "absolute private ownership journal path")
	options := registrationpause.Options{Now: time.Now}
	flags.StringVar(&options.Namespace, "namespace", "", "authorized controller namespace")
	flags.StringVar(&options.Deployment, "deployment", "", "authorized controller Deployment")
	flags.StringVar(&options.Container, "container", "", "controller container")
	flags.StringVar(&options.ServiceAccount, "service-account", "", "controller ServiceAccount")
	flags.StringVar(&options.RunID, "run-id", "", "fresh unique label-safe run ID (install only)")
	flags.StringVar(&options.Tenant, "tenant", "", "exact public tenant ID (install only)")
	flags.StringVar(&options.Project, "project", "", "exact public project ID, possibly empty (install only)")
	flags.StringVar(&options.VMName, "vm-name", "", "fresh unique public VM name (install only)")
	flags.DurationVar(&options.Lifetime, "lifetime", 5*time.Minute, "absolute reservation lifetime, at most 10m")
	vmID := flags.String("vm-id", "", "returned public VM ID (bind only)")
	timeout := flags.Duration("timeout", 30*time.Second, "operation deadline; ready/cleanup may need retry after rollout")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		return errors.New("invalid fixture arguments")
	}
	switch *action {
	case "install", "ready", "bind", "release", "cleanup":
	default:
		return errors.New("explicit fixture action is required")
	}
	if *kubeconfig == "" || *kubecontext == "" || *journal == "" || !filepath.IsAbs(*journal) ||
		options.Namespace == "" || options.Deployment == "" || options.Container == "" || options.ServiceAccount == "" || *timeout <= 0 {
		return errors.New("explicit kubeconfig, context, deployment identities and absolute journal path are required")
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	config, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		&clientcmd.ClientConfigLoadingRules{ExplicitPath: *kubeconfig},
		&clientcmd.ConfigOverrides{CurrentContext: *kubecontext},
	).ClientConfig()
	if err != nil {
		return errors.New("cannot load explicit fixture kubeconfig and context")
	}
	config.Timeout = 5 * time.Second
	options.Client, err = clnt.New(config, clnt.Options{})
	if err != nil {
		return errors.New("cannot construct fixture Kubernetes client")
	}
	unlock, err := lockJournal(*journal, *action == "install")
	if err != nil {
		return err
	}
	unlocked := false
	defer func() {
		if !unlocked {
			err = errors.Join(err, unlock())
		}
	}()
	options.Save = func(state registrationpause.State) error { return saveState(*journal, state) }
	var fixture *registrationpause.Fixture
	if *action == "install" {
		fixture, err = registrationpause.Install(ctx, options)
	} else {
		data, readErr := os.ReadFile(*journal)
		if readErr != nil {
			return errors.New("cannot read fixture journal")
		}
		var state registrationpause.State
		if json.Unmarshal(data, &state) != nil {
			return errors.New("invalid fixture journal; preserve it for inspection")
		}
		fixture, err = registrationpause.Restore(options, state)
	}
	if err != nil {
		return err
	}
	switch *action {
	case "ready":
		ready, readyErr := fixture.Ready(ctx, true)
		if readyErr != nil {
			return readyErr
		}
		if !ready {
			return errors.New("fixture controller is not ready; do not create the VM")
		}
	case "bind":
		err = fixture.Bind(ctx, *vmID)
	case "release":
		err = fixture.Release(ctx)
	case "cleanup":
		err = fixture.Cleanup(ctx)
	}
	if err != nil {
		return err
	}
	unlocked = true
	if unlockErr := unlock(); unlockErr != nil {
		return unlockErr
	}
	return json.NewEncoder(output).Encode(map[string]string{"action": *action, "result": "ok"})
}

// A private directory and process lock keep journal replacement/recovery single-writer.
func lockJournal(path string, create bool) (func() error, error) {
	directory, err := os.Lstat(filepath.Dir(path))
	if err != nil || !directory.IsDir() || directory.Mode().Perm()&0077 != 0 {
		return nil, errors.New("journal directory must already exist with mode 0700")
	}
	lock, err := os.OpenFile(path+".lock", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, errors.New("cannot lock fixture journal; check for an active or interrupted fixture process")
	}
	unlock := func() error {
		closeErr := lock.Close()
		removeErr := os.Remove(path + ".lock")
		return errors.Join(closeErr, removeErr)
	}
	if create {
		file, createErr := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if createErr != nil {
			return nil, errors.Join(errors.New("install requires a new journal; use existing journals only for recovery"), unlock())
		}
		if file.Close() != nil {
			return nil, errors.Join(errors.New("cannot close new fixture journal"), unlock())
		}
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.Join(errors.New("fixture journal must be a private regular file"), unlock())
	}
	return unlock, nil
}

func saveState(path string, state registrationpause.State) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".registration-state-*")
	if err != nil {
		return errors.New("cannot create private fixture checkpoint")
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(state)
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil || closeErr != nil || os.Rename(file.Name(), path) != nil {
		return errors.New("cannot persist fixture ownership checkpoint")
	}
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return errors.New("cannot open fixture journal directory")
	}
	defer directory.Close()
	if directory.Sync() != nil {
		return errors.New("cannot sync fixture journal directory")
	}
	return nil
}
