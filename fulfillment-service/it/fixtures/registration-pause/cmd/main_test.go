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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers/computeinstance"
	registrationpause "github.com/osac-project/osac/fulfillment-service/it/fixtures/registration-pause"
)

func TestCommand(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Registration pause command")
}

var _ = Describe("Private fixture journals", func() {
	var path string
	BeforeEach(func() {
		directory := GinkgoT().TempDir()
		Expect(os.Chmod(directory, 0700)).To(Succeed())
		path = filepath.Join(directory, "ownership.json")
	})

	It("checkpoints private state atomically and preserves it for recovery", func() {
		unlock, err := lockJournal(path, true)
		Expect(err).NotTo(HaveOccurred())
		state := registrationpause.State{RunID: "original", VMID: "vm-a"}
		Expect(saveState(path, state)).To(Succeed())
		_, err = lockJournal(path, false)
		Expect(err).To(HaveOccurred())
		Expect(unlock()).To(Succeed())
		unlock, err = lockJournal(path, false)
		Expect(err).NotTo(HaveOccurred())
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		var loaded registrationpause.State
		Expect(json.Unmarshal(data, &loaded)).To(Succeed())
		Expect(loaded).To(Equal(state))
		info, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(os.FileMode(0600)))
		Expect(unlock()).To(Succeed())
	})

	It("reports a lock that cannot be released", func() {
		unlock, err := lockJournal(path, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Remove(path + ".lock")).To(Succeed())
		Expect(os.MkdirAll(filepath.Join(path+".lock", "stale"), 0o700)).To(Succeed())
		Expect(unlock()).NotTo(Succeed())
		_, err = os.Lstat(path + ".lock")
		Expect(err).NotTo(HaveOccurred())
	})

	It("reports an unlock failure alongside an action error", func() {
		lease := `{"version":1,"runID":"run-a","tenant":"tenant-a","project":"","vmName":"vm-a","armedAt":"2026-12-23T12:00:00Z","expiresAt":"2026-12-23T12:05:00Z","vmID":"","released":false}`
		name, err := computeinstance.TestRegistrationHoldName(lease)
		Expect(err).NotTo(HaveOccurred())
		state := registrationpause.State{
			Namespace: "fixture", Deployment: "controller", Container: "controller", ServiceAccount: "controller",
			DeploymentUID: "deployment-uid", RunID: "run-a", LeaseName: name, LeaseUID: "lease-a",
			LeaseJSON: lease, Flag: "--test-volume-registration-hold=fixture/" + name + "@lease-a",
		}
		data, err := json.Marshal(state)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(path, data, 0o600)).To(Succeed())

		// The journal lock exists before the first cluster request, so the server
		// replaces it with a non-empty directory before failing that request; the
		// command timeout is only a watchdog.
		lockPath := path + ".lock"
		listener, listenErr := net.Listen("tcp", "127.0.0.1:0")
		Expect(listenErr).NotTo(HaveOccurred())
		replaced := make(chan error, 1)
		served := make(chan struct{})
		go func() {
			defer close(served)
			var once sync.Once
			for {
				connection, acceptErr := listener.Accept()
				if acceptErr != nil {
					return
				}
				once.Do(func() {
					replaceErr := os.Remove(lockPath)
					if replaceErr == nil {
						replaceErr = os.MkdirAll(filepath.Join(lockPath, "stale"), 0o700)
					}
					replaced <- replaceErr
				})
				_ = connection.Close()
			}
		}()
		DeferCleanup(func() {
			_ = listener.Close()
			<-served
		})
		kubeconfig := filepath.Join(filepath.Dir(path), "kubeconfig")
		Expect(os.WriteFile(kubeconfig, []byte(fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: c
  cluster:
    server: https://127.0.0.1:%d
contexts:
- name: ctx
  context:
    cluster: c
    user: u
current-context: ctx
users:
- name: u
  user: {}
`, listener.Addr().(*net.TCPAddr).Port)), 0o600)).To(Succeed())

		var output bytes.Buffer
		args := []string{
			"--action=release", "--kubeconfig=" + kubeconfig, "--context=ctx", "--journal=" + path,
			"--namespace=fixture", "--deployment=controller", "--container=controller",
			"--service-account=controller", "--timeout=1s",
		}
		err = run(context.Background(), args, &output)
		Expect(err).To(HaveOccurred())
		Expect(replaced).To(Receive(BeNil()))
		Expect(err.Error()).To(ContainSubstring("cannot read fixture controller Deployment"))
		Expect(err.Error()).To(ContainSubstring("directory not empty"))
		Expect(output.Len()).To(BeZero())
	})

	It("never overwrites an existing run's journal during install", func() {
		Expect(os.WriteFile(path, []byte("retained"), 0600)).To(Succeed())
		_, err := lockJournal(path, true)
		Expect(err).To(HaveOccurred())
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("retained"))
	})

	It("rejects symlinks rather than reading a different journal", func() {
		target := filepath.Join(filepath.Dir(path), "other.json")
		Expect(os.WriteFile(target, []byte("retained"), 0600)).To(Succeed())
		Expect(os.Symlink(target, path)).To(Succeed())
		_, err := lockJournal(path, false)
		Expect(err).To(HaveOccurred())
	})

	It("rejects a shared directory before creating state", func() {
		Expect(os.Chmod(filepath.Dir(path), 0755)).To(Succeed())
		_, err := lockJournal(path, true)
		Expect(err).To(HaveOccurred())
		_, err = os.Lstat(path)
		Expect(os.IsNotExist(err)).To(BeTrue())
	})

	DescribeTable("rejects incomplete command input without ambient cluster access", func(args []string) {
		var output bytes.Buffer
		Expect(run(context.Background(), args, &output)).NotTo(Succeed())
		Expect(output.Len()).To(BeZero())
	},
		Entry("no action", []string{}),
		Entry("unknown action", []string{"--action=remove-all"}),
		Entry("no explicit target", []string{"--action=install"}),
		Entry("positional arguments", []string{"--action=release", "other"}),
		Entry("unknown flag", []string{"--action=release", "--credentials=sensitive"}),
	)
})
