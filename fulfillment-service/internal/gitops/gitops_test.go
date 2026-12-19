package gitops

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func TestChangeValidate(t *testing.T) {
	tests := []struct {
		name    string
		change  Change
		wantErr string
	}{
		{name: "empty", change: Change{}, wantErr: "empty change"},
		{name: "missing message", change: Change{Put: map[string][]byte{"a": nil}}, wantErr: "message is required"},
		{name: "unsafe put path", change: Change{Put: map[string][]byte{"../a": nil}, Message: "write"}, wantErr: "invalid path"},
		{name: "duplicate delete", change: Change{Delete: []string{"a", "a"}, Message: "delete"}, wantErr: "appears twice"},
		{name: "put and delete same path", change: Change{Put: map[string][]byte{"a": nil}, Delete: []string{"a"}, Message: "replace"}, wantErr: "appears twice"},
		{name: "unsafe read path", change: Change{Put: map[string][]byte{"a": nil}, Read: []string{"/secret"}, Message: "write"}, wantErr: "invalid path"},
		{name: "valid dependencies", change: Change{Put: map[string][]byte{"catalog/a.yaml": []byte("a")}, Read: []string{"catalog/index.yaml", "catalog/models"}, Message: "write a"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.change.validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("validate() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("validate() error = %v, want substring %q", err, tt.wantErr)
			}
		})
	}
}

func TestMemoryWriterSnapshotIsolationAndConflictChecks(t *testing.T) {
	ctx := context.Background()
	writer := NewMemoryWriter(map[string][]byte{"catalog/model.yaml": []byte("v1"), "catalog/nested/child.yaml": []byte("child")})
	first, err := writer.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	data, err := first.Read("catalog/model.yaml")
	if err != nil {
		t.Fatal(err)
	}
	data[0] = 'x'
	unchanged, err := first.Read("catalog/model.yaml")
	if err != nil || string(unchanged) != "v1" {
		t.Fatalf("snapshot Read was mutable: got %q, err %v", unchanged, err)
	}

	if _, err := writer.Commit(ctx, first.Revision(), Change{Put: map[string][]byte{"other.yaml": []byte("other")}, Message: "unrelated"}); err != nil {
		t.Fatal(err)
	}
	// A stale snapshot can still commit when all files it depended on are unchanged.
	if _, err := writer.Commit(ctx, first.Revision(), Change{Put: map[string][]byte{"catalog/another.yaml": []byte("another")}, Read: []string{"catalog/model.yaml"}, Message: "independent"}); err != nil {
		t.Fatalf("unrelated stale commit: %v", err)
	}
	latestBeforeModelUpdate, err := writer.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Commit(ctx, latestBeforeModelUpdate.Revision(), Change{Put: map[string][]byte{"catalog/model.yaml": []byte("v2")}, Message: "update model"}); err != nil {
		t.Fatalf("update model: %v", err)
	}
	if _, err := writer.Commit(ctx, first.Revision(), Change{Put: map[string][]byte{"catalog/model.yaml": []byte("v2")}, Message: "stale model"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale same-file commit error = %v, want ErrConflict", err)
	}
	if _, err := writer.Commit(ctx, first.Revision(), Change{Put: map[string][]byte{"new.yaml": []byte("new")}, Read: []string{"catalog"}, Message: "stale directory read"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale directory dependency error = %v, want ErrConflict", err)
	}
	if _, err := writer.Commit(ctx, first.Revision(), Change{Delete: []string{"missing.yaml"}, Message: "delete missing"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing delete error = %v, want ErrNotFound", err)
	}
	latest, err := writer.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := latest.Revision(), "3"; got != want {
		t.Fatalf("revision = %q, want %q", got, want)
	}
	listed, err := latest.List("catalog")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(listed, []string{"another.yaml", "model.yaml"}) {
		t.Fatalf("List(catalog) = %v", listed)
	}
	if got := writer.Messages(); !slices.Equal(got, []string{"unrelated", "independent", "update model"}) {
		t.Fatalf("messages = %v", got)
	}
}

func TestRetryOnConflict(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(bytes.NewBuffer(nil), nil))
	t.Run("retries conflicts and stops after success", func(t *testing.T) {
		calls := 0
		err := retryOnConflict(context.Background(), logger, func() error {
			calls++
			if calls < 3 {
				return ErrConflict
			}
			return nil
		})
		if err != nil || calls != 3 {
			t.Fatalf("retryOnConflict() = %v after %d calls, want nil after 3", err, calls)
		}
	})
	t.Run("returns non-conflict errors immediately", func(t *testing.T) {
		want := errors.New("invalid change")
		calls := 0
		err := retryOnConflict(context.Background(), logger, func() error { calls++; return want })
		if !errors.Is(err, want) || calls != 1 {
			t.Fatalf("retryOnConflict() = %v after %d calls, want original error after 1", err, calls)
		}
	})
	t.Run("bounds repeated conflicts", func(t *testing.T) {
		calls := 0
		err := retryOnConflict(context.Background(), logger, func() error { calls++; return ErrConflict })
		if !errors.Is(err, ErrConflict) || calls != ConflictAttempts {
			t.Fatalf("retryOnConflict() = %v after %d calls, want ErrConflict after %d", err, calls, ConflictAttempts)
		}
	})
	t.Run("does not retry after cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		err := retryOnConflict(ctx, logger, func() error { calls++; cancel(); return ErrConflict })
		if !errors.Is(err, ErrConflict) || calls != 1 {
			t.Fatalf("retryOnConflict() = %v after %d calls, want one cancelled attempt", err, calls)
		}
	})
}

func TestUnconfiguredWriter(t *testing.T) {
	writer := Unconfigured{}
	ctx := context.Background()
	if _, err := writer.Head(ctx); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("Head error = %v, want ErrNotConfigured", err)
	}
	if _, err := writer.FreshHead(ctx); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("FreshHead error = %v, want ErrNotConfigured", err)
	}
	if _, err := writer.Commit(ctx, "0", Change{Put: map[string][]byte{"a": []byte("a")}, Message: "write"}); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("Commit error = %v, want ErrNotConfigured", err)
	}
}

func TestBackgroundWriterWaitsForOpenAndPublishesWriter(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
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
	if _, err := writer.Head(context.Background()); !errors.Is(err, ErrNotReady) {
		t.Fatalf("Head before clone error = %v, want ErrNotReady", err)
	}
	close(startOpen)
	select {
	case <-opened:
	case <-time.After(time.Second):
		t.Fatal("open did not start")
	}
	deadline := time.Now().Add(time.Second)
	for {
		head, err := writer.Head(context.Background())
		if err == nil {
			data, readErr := head.Read("ready.yaml")
			if readErr != nil || string(data) != "yes" {
				t.Fatalf("published writer Read = %q, %v", data, readErr)
			}
			break
		}
		if !errors.Is(err, ErrNotReady) || time.Now().After(deadline) {
			t.Fatalf("Head after open = %v, wanted ready writer", err)
		}
		time.Sleep(time.Millisecond)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("open calls = %d, want 1", got)
	}
}

func TestRepoConfigValidation(t *testing.T) {
	valid := RepoConfig{URL: "https://example.com/repo.git", Branch: "main", AuthorName: "OSAC", AuthorEmail: "osac@example.com"}
	testTokenOverHTTP := "fixture-token"
	tests := []struct {
		name    string
		config  RepoConfig
		wantErr string
	}{
		{name: "valid", config: valid},
		{name: "missing URL", config: RepoConfig{Branch: "main", AuthorName: "OSAC", AuthorEmail: "osac@example.com"}, wantErr: "URL and branch are required"},
		{name: "missing author", config: RepoConfig{URL: valid.URL, Branch: valid.Branch}, wantErr: "author name and email are required"},
		{name: "negative read age", config: RepoConfig{URL: valid.URL, Branch: valid.Branch, AuthorName: valid.AuthorName, AuthorEmail: valid.AuthorEmail, ReadMaxAge: -time.Second}, wantErr: "must not be negative"},
		{name: "token over HTTP", config: RepoConfig{URL: "http://example.com/repo.git", Branch: "main", AuthorName: "OSAC", AuthorEmail: "osac@example.com", Token: testTokenOverHTTP}, wantErr: "token is sent only over https"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() error = %v, want substring %q", err, tt.wantErr)
			}
		})
	}
}

func TestRepoWriterLocalRepositoryRoundTrip(t *testing.T) {
	remote, branch := initLocalRemote(t)
	repoConfig := RepoConfig{URL: "file://" + filepath.ToSlash(remote), Branch: branch, AuthorName: "OSAC Test", AuthorEmail: "osac-test@example.invalid", ReadMaxAge: time.Hour}
	writer, err := NewRepoWriter(context.Background(), repoConfig)
	if err != nil {
		t.Fatalf("NewRepoWriter: %v", err)
	}
	head, err := writer.Head(context.Background())
	if err != nil {
		t.Fatalf("Head after clone: %v", err)
	}
	if data, err := head.Read("README.md"); err != nil || string(data) != "initial\n" {
		t.Fatalf("initial file = %q, %v", data, err)
	}
	if files, err := head.List("."); err != nil || len(files) != 1 || files[0] != "README.md" {
		t.Fatalf("root files = %v, %v; want README.md", files, err)
	}
	committedRevision, err := writer.Commit(context.Background(), head.Revision(), Change{Put: map[string][]byte{"catalog/model.yaml": []byte("model\n")}, Message: "add model"})
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	newHead, err := writer.Head(context.Background())
	if err != nil {
		t.Fatalf("Head after commit: %v", err)
	}
	if newHead.Fresh() {
		t.Fatal("a cached Head should not be reported as freshly fetched")
	}
	if got := newHead.Revision(); got != committedRevision {
		t.Fatalf("Head after commit revision = %q, want %q", got, committedRevision)
	}
	if data, err := newHead.Read("catalog/model.yaml"); err != nil || string(data) != "model\n" {
		t.Fatalf("committed file = %q, %v", data, err)
	}
}

func initLocalRemote(t *testing.T) (string, string) {
	t.Helper()
	remotePath := filepath.Join(t.TempDir(), "remote.git")
	if _, err := git.PlainInit(remotePath, true); err != nil {
		t.Fatalf("initialize bare repository: %v", err)
	}
	localPath := filepath.Join(t.TempDir(), "work")
	repo, err := git.PlainInit(localPath, false)
	if err != nil {
		t.Fatalf("initialize working repository: %v", err)
	}
	worktree, err := repo.Worktree()
	if err != nil {
		t.Fatalf("get working tree: %v", err)
	}
	if err := os.WriteFile(filepath.Join(localPath, "README.md"), []byte("initial\n"), 0o600); err != nil {
		t.Fatalf("write initial file: %v", err)
	}
	if _, err := worktree.Add("README.md"); err != nil {
		t.Fatalf("stage initial file: %v", err)
	}
	if _, err := worktree.Commit("initial", &git.CommitOptions{Author: &object.Signature{
		Name: "OSAC Test", Email: "osac-test@example.invalid", When: time.Now(),
	}}); err != nil {
		t.Fatalf("commit initial file: %v", err)
	}
	head, err := repo.Head()
	if err != nil {
		t.Fatalf("read initial branch: %v", err)
	}
	branch := head.Name().Short()
	if _, err := repo.CreateRemote(&config.RemoteConfig{Name: git.DefaultRemoteName, URLs: []string{remotePath}}); err != nil {
		t.Fatalf("add bare remote: %v", err)
	}
	if err := repo.Push(&git.PushOptions{
		RemoteName: git.DefaultRemoteName,
		RefSpecs:   []config.RefSpec{config.RefSpec("refs/heads/" + branch + ":refs/heads/" + branch)},
	}); err != nil {
		t.Fatalf("push initial branch: %v", err)
	}
	return remotePath, branch
}
