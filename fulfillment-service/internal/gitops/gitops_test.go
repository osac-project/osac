/*
Copyright (c) 2026 Red Hat Inc.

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

package gitops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/object"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
)

var _ = Describe("Change", func() {
	DescribeTable(
		"validate",
		func(change Change, wantErr string) {
			err := change.validate()
			if wantErr == "" {
				Expect(err).ToNot(HaveOccurred())
				return
			}
			Expect(err).To(MatchError(ContainSubstring(wantErr)))
		},
		Entry("empty", Change{}, "empty change"),
		Entry("missing message", Change{Put: map[string][]byte{"a": nil}}, "message is required"),
		Entry("unsafe put path", Change{Put: map[string][]byte{"../a": nil}, Message: "write"}, "invalid path"),
		Entry("duplicate delete", Change{Delete: []string{"a", "a"}, Message: "delete"}, "appears twice"),
		Entry(
			"put and delete same path",
			Change{Put: map[string][]byte{"a": nil}, Delete: []string{"a"}, Message: "replace"},
			"appears twice",
		),
		Entry(
			"unsafe read path",
			Change{Put: map[string][]byte{"a": nil}, Read: []string{"/secret"}, Message: "write"},
			"invalid path",
		),
		Entry(
			"valid dependencies",
			Change{
				Put:     map[string][]byte{"catalog/a.yaml": []byte("a")},
				Read:    []string{"catalog/index.yaml", "catalog/models"},
				Message: "write a",
			},
			"",
		),
	)
})

var _ = Describe("Memory writer", func() {
	It("isolates snapshots and checks conflicts", func(ctx SpecContext) {
		writer := NewMemoryWriter(map[string][]byte{
			"catalog/model.yaml":        []byte("v1"),
			"catalog/nested/child.yaml": []byte("child"),
		})
		first, err := writer.Head(ctx)
		Expect(err).ToNot(HaveOccurred())
		data, err := first.Read("catalog/model.yaml")
		Expect(err).ToNot(HaveOccurred())
		data[0] = 'x'
		unchanged, err := first.Read("catalog/model.yaml")
		Expect(err).ToNot(HaveOccurred())
		Expect(string(unchanged)).To(Equal("v1"), "snapshot Read was mutable")

		_, err = writer.Commit(ctx, first.Revision(), Change{
			Put:     map[string][]byte{"other.yaml": []byte("other")},
			Message: "unrelated",
		})
		Expect(err).ToNot(HaveOccurred())

		// A stale snapshot can still commit when all files it depended on are unchanged.
		_, err = writer.Commit(ctx, first.Revision(), Change{
			Put:     map[string][]byte{"catalog/another.yaml": []byte("another")},
			Read:    []string{"catalog/model.yaml"},
			Message: "independent",
		})
		Expect(err).ToNot(HaveOccurred(), "unrelated stale commit")

		latestBeforeModelUpdate, err := writer.Head(ctx)
		Expect(err).ToNot(HaveOccurred())
		_, err = writer.Commit(ctx, latestBeforeModelUpdate.Revision(), Change{
			Put:     map[string][]byte{"catalog/model.yaml": []byte("v2")},
			Message: "update model",
		})
		Expect(err).ToNot(HaveOccurred(), "update model")

		_, err = writer.Commit(ctx, first.Revision(), Change{
			Put:     map[string][]byte{"catalog/model.yaml": []byte("v2")},
			Message: "stale model",
		})
		Expect(err).To(MatchError(ErrConflict), "stale same-file commit")

		_, err = writer.Commit(ctx, first.Revision(), Change{
			Put:     map[string][]byte{"new.yaml": []byte("new")},
			Read:    []string{"catalog"},
			Message: "stale directory read",
		})
		Expect(err).To(MatchError(ErrConflict), "stale directory dependency")

		_, err = writer.Commit(ctx, first.Revision(), Change{
			Delete:  []string{"missing.yaml"},
			Message: "delete missing",
		})
		Expect(err).To(MatchError(ErrNotFound), "missing delete")

		latest, err := writer.Head(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(latest.Revision()).To(Equal("3"))
		listed, err := latest.List("catalog")
		Expect(err).ToNot(HaveOccurred())
		Expect(listed).To(Equal([]string{"another.yaml", "model.yaml"}))
		Expect(writer.Messages()).To(Equal([]string{"unrelated", "independent", "update model"}))
	})
})

var _ = Describe("Retry on conflict", func() {
	It("retries conflicts and stops after success", func(ctx SpecContext) {
		calls := 0
		err := retryOnConflict(ctx, logger, func() error {
			calls++
			if calls < 3 {
				return ErrConflict
			}
			return nil
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(calls).To(Equal(3))
	})

	It("returns non-conflict errors immediately", func(ctx SpecContext) {
		want := errors.New("invalid change")
		calls := 0
		err := retryOnConflict(ctx, logger, func() error {
			calls++
			return want
		})
		Expect(err).To(MatchError(want))
		Expect(calls).To(Equal(1))
	})

	It("bounds repeated conflicts", func(ctx SpecContext) {
		calls := 0
		err := retryOnConflict(ctx, logger, func() error {
			calls++
			return ErrConflict
		})
		Expect(err).To(MatchError(ErrConflict))
		Expect(calls).To(Equal(ConflictAttempts))
	})

	It("does not retry after cancellation", func(specCtx SpecContext) {
		ctx, cancel := context.WithCancel(specCtx)
		defer cancel()
		calls := 0
		err := retryOnConflict(ctx, logger, func() error {
			calls++
			cancel()
			return ErrConflict
		})
		Expect(err).To(MatchError(ErrConflict))
		Expect(calls).To(Equal(1), "want one cancelled attempt")
	})
})

var _ = Describe("Unconfigured writer", func() {
	It("reports that it isn't configured", func(ctx SpecContext) {
		writer := Unconfigured{}
		_, err := writer.Head(ctx)
		Expect(err).To(MatchError(ErrNotConfigured), "Head")
		_, err = writer.FreshHead(ctx)
		Expect(err).To(MatchError(ErrNotConfigured), "FreshHead")
		_, err = writer.Commit(ctx, "0", Change{Put: map[string][]byte{"a": []byte("a")}, Message: "write"})
		Expect(err).To(MatchError(ErrNotConfigured), "Commit")
	})
})

var _ = Describe("Background writer", func() {
	It("waits for open and publishes the writer", func(specCtx SpecContext) {
		ctx, cancel := context.WithCancel(specCtx)
		defer cancel()
		startOpen := make(chan struct{})
		opened := make(chan struct{})
		var calls atomic.Int32
		writer := StartBackgroundWriter(ctx, func(context.Context) (Writer, error) {
			calls.Add(1)
			<-startOpen
			close(opened)
			return NewMemoryWriter(map[string][]byte{"ready.yaml": []byte("yes")}), nil
		}, time.Millisecond)
		_, err := writer.Head(specCtx)
		Expect(err).To(MatchError(ErrNotReady), "Head before clone")
		close(startOpen)
		Eventually(opened).WithTimeout(time.Second).Should(BeClosed(), "open did not start")

		var head Snapshot
		Eventually(func(g Gomega) {
			var err error
			head, err = writer.Head(specCtx)
			if err != nil && !errors.Is(err, ErrNotReady) {
				StopTrying("Head after open returned an unexpected error").Wrap(err).Now()
			}
			g.Expect(err).ToNot(HaveOccurred())
		}).WithTimeout(time.Second).WithPolling(time.Millisecond).Should(Succeed(), "wanted ready writer")
		data, err := head.Read("ready.yaml")
		Expect(err).ToNot(HaveOccurred())
		Expect(string(data)).To(Equal("yes"))
		Expect(calls.Load()).To(BeEquivalentTo(1))
	})
})

var _ = Describe("Repository configuration", func() {
	valid := RepoConfig{
		URL:         "https://example.com/repo.git",
		Branch:      "main",
		AuthorName:  "OSAC",
		AuthorEmail: "osac@example.com",
	}
	testTokenOverHTTP := "fixture-token"

	DescribeTable(
		"validation",
		func(repoConfig RepoConfig, wantErr string) {
			err := repoConfig.Validate()
			if wantErr == "" {
				Expect(err).ToNot(HaveOccurred())
				return
			}
			Expect(err).To(MatchError(ContainSubstring(wantErr)))
		},
		Entry("valid", valid, ""),
		Entry(
			"missing URL",
			RepoConfig{Branch: "main", AuthorName: "OSAC", AuthorEmail: "osac@example.com"},
			"URL and branch are required",
		),
		Entry(
			"missing author",
			RepoConfig{URL: valid.URL, Branch: valid.Branch},
			"author name and email are required",
		),
		Entry(
			"negative read age",
			RepoConfig{
				URL:         valid.URL,
				Branch:      valid.Branch,
				AuthorName:  valid.AuthorName,
				AuthorEmail: valid.AuthorEmail,
				ReadMaxAge:  -time.Second,
			},
			"must not be negative",
		),
		Entry(
			"token over HTTP",
			RepoConfig{
				URL:         "http://example.com/repo.git",
				Branch:      "main",
				AuthorName:  "OSAC",
				AuthorEmail: "osac@example.com",
				Token:       testTokenOverHTTP,
			},
			"token is sent only over https",
		),
	)
})

var _ = Describe("Repository writer", func() {
	It("round-trips through a local repository", func(ctx SpecContext) {
		remote, branch := initLocalRemote()
		repoConfig := RepoConfig{
			URL:         "file://" + filepath.ToSlash(remote),
			Branch:      branch,
			AuthorName:  "OSAC Test",
			AuthorEmail: "osac-test@example.invalid",
			ReadMaxAge:  time.Hour,
		}
		writer, err := NewRepoWriter(ctx, repoConfig)
		Expect(err).ToNot(HaveOccurred(), "NewRepoWriter")
		head, err := writer.Head(ctx)
		Expect(err).ToNot(HaveOccurred(), "Head after clone")
		data, err := head.Read("README.md")
		Expect(err).ToNot(HaveOccurred())
		Expect(string(data)).To(Equal("initial\n"), "initial file")
		files, err := head.List(".")
		Expect(err).ToNot(HaveOccurred())
		Expect(files).To(Equal([]string{"README.md"}), "root files")
		committedRevision, err := writer.Commit(ctx, head.Revision(), Change{
			Put:     map[string][]byte{"catalog/model.yaml": []byte("model\n")},
			Message: "add model",
		})
		Expect(err).ToNot(HaveOccurred(), "Commit")
		newHead, err := writer.Head(ctx)
		Expect(err).ToNot(HaveOccurred(), "Head after commit")
		Expect(newHead.Fresh()).To(BeFalse(), "a cached Head should not be reported as freshly fetched")
		Expect(newHead.Revision()).To(Equal(committedRevision), "Head after commit revision")
		data, err = newHead.Read("catalog/model.yaml")
		Expect(err).ToNot(HaveOccurred())
		Expect(string(data)).To(Equal("model\n"), "committed file")
	})
})

// initLocalRemote creates a bare repository containing one commit on its default branch, and returns its path and
// the name of that branch.
func initLocalRemote() (string, string) {
	GinkgoHelper()
	remotePath := filepath.Join(GinkgoT().TempDir(), "remote.git")
	_, err := git.PlainInit(remotePath, true)
	Expect(err).ToNot(HaveOccurred(), "initialize bare repository")
	localPath := filepath.Join(GinkgoT().TempDir(), "work")
	repo, err := git.PlainInit(localPath, false)
	Expect(err).ToNot(HaveOccurred(), "initialize working repository")
	worktree, err := repo.Worktree()
	Expect(err).ToNot(HaveOccurred(), "get working tree")
	err = os.WriteFile(filepath.Join(localPath, "README.md"), []byte("initial\n"), 0o600)
	Expect(err).ToNot(HaveOccurred(), "write initial file")
	_, err = worktree.Add("README.md")
	Expect(err).ToNot(HaveOccurred(), "stage initial file")
	_, err = worktree.Commit("initial", &git.CommitOptions{Author: &object.Signature{
		Name: "OSAC Test", Email: "osac-test@example.invalid", When: time.Now(),
	}})
	Expect(err).ToNot(HaveOccurred(), "commit initial file")
	head, err := repo.Head()
	Expect(err).ToNot(HaveOccurred(), "read initial branch")
	branch := head.Name().Short()
	_, err = repo.CreateRemote(&config.RemoteConfig{Name: git.DefaultRemoteName, URLs: []string{remotePath}})
	Expect(err).ToNot(HaveOccurred(), "add bare remote")
	err = repo.Push(&git.PushOptions{
		RemoteName: git.DefaultRemoteName,
		RefSpecs:   []config.RefSpec{config.RefSpec("refs/heads/" + branch + ":refs/heads/" + branch)},
	})
	Expect(err).ToNot(HaveOccurred(), "push initial branch")
	return remotePath, branch
}
