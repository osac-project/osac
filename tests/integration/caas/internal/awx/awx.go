// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package awx

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/osac-project/osac/osac-operator/pkg/aap"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type jobResourceScope struct {
	Kind     string
	Tenant   string
	Metadata metav1.ObjectMeta
}

// jobResourceScope reads the resource snapshot and tenant input submitted with
// the job. Both remain available in AWX after the Kubernetes resource is deleted.
func parseJobResourceScope(job aap.Job) (*jobResourceScope, error) {
	var inputs struct {
		Vars struct {
			Tenant   string `json:"tenant"`
			Resource struct {
				Kind     string            `json:"kind"`
				Metadata metav1.ObjectMeta `json:"metadata"`
			} `json:"resource"`
		} `json:"osac_job_vars"`
	}

	if err := json.Unmarshal([]byte(job.ExtraVars), &inputs); err != nil {
		return nil, fmt.Errorf("job %d has unreadable resource metadata", job.ID)
	}

	return &jobResourceScope{
		Kind:     inputs.Vars.Resource.Kind,
		Tenant:   inputs.Vars.Tenant,
		Metadata: inputs.Vars.Resource.Metadata,
	}, nil
}

// tenantMatchesJob reports whether the submitted task scope matches the
// Kubernetes resource. ExternalIPPool snapshots intentionally omit tenant
// input; the resource UID and namespace still identify that object uniquely.
func tenantMatchesJob(scope *jobResourceScope, tenant string) bool {
	submitted := scope.Tenant
	if submitted == "" {
		submitted = scope.Metadata.Annotations["osac.openshift.io/tenant"]
	}

	if submitted == "" && scope.Kind == "ExternalIPPool" {
		return true
	}

	return submitted == tenant
}

// JobsForResource finds every retained job for the requested resource and playbook.
// The resource creation time bounds history; matching uses the UID, namespace
// and the tenant input where the task contract carries it.
// A resource recreated with the same name has a different UID and is excluded.
//
// Failed and pending attempts are included. The caller checks their outcomes,
// allowing a test to catch an earlier failed attempt even if a later retry succeeds.
func (e *Installation) JobsForResource(
	ctx context.Context,
	resource metav1.Object,
	playbook string,
) ([]aap.Job, error) {
	uid := resource.GetUID()
	namespace := resource.GetNamespace()
	tenant := resource.GetAnnotations()["osac.openshift.io/tenant"]

	created := resource.GetCreationTimestamp()
	if uid == "" || namespace == "" || tenant == "" || playbook == "" || created.IsZero() {
		return nil, fmt.Errorf("AWX correlation requires resource UID, namespace, tenant, playbook and creation time")
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	attempts, err := e.Client.ListJobsByPlaybook(ctx, playbook, created.Time)
	if err != nil {
		return nil, err
	}

	var jobs []aap.Job

	for _, job := range attempts {
		if job.Playbook != playbook {
			continue
		}

		scope, err := parseJobResourceScope(job)
		if err != nil {
			return nil, err
		}

		if scope.Metadata.UID != uid {
			continue
		}

		if scope.Metadata.Namespace != namespace || !tenantMatchesJob(scope, tenant) {
			return nil, fmt.Errorf("job %d has inconsistent resource scope", job.ID)
		}

		slog.DebugContext(ctx, "observed scoped AWX attempt",
			"resourceUID", uid,
			"namespace", namespace,
			"playbook", playbook,
			"job", job.ID,
			"status", job.Status,
		)
		jobs = append(jobs, job)
	}

	slices.SortFunc(jobs, func(a, b aap.Job) int { return a.ID - b.ID })

	return jobs, nil
}

// FailedAttemptsOverlap reports whether every unsuccessful attempt overlaps another
// execution or was submitted before an earlier successful attempt finished. Callers
// supply jobs scoped to one resource and playbook; only running attempts may have an open end.
func FailedAttemptsOverlap(jobs []aap.Job) bool {
	failed := false

	for _, job := range jobs {
		if job.Status == "error" || job.Status == "canceled" || job.Started.IsZero() {
			return false
		}

		if job.Finished.IsZero() {
			if job.Status != "running" {
				return false
			}
		} else if !job.Finished.After(job.Started) {
			return false
		}

		if job.Status != "failed" {
			continue
		}

		failed = true

		overlaps := slices.ContainsFunc(jobs, func(other aap.Job) bool {
			executionOverlap := other.Started.Before(job.Finished) &&
				(other.Finished.IsZero() || job.Started.Before(other.Finished))
			// Queued submissions can overlap while their executions remain sequential.
			submissionOverlap := other.Status == "successful" &&
				!other.Created.IsZero() && !job.Created.IsZero() &&
				!other.Created.After(other.Started) && !job.Created.After(job.Started) &&
				other.Created.Before(job.Created) && job.Created.Before(other.Finished)

			return other.ID != job.ID && (executionOverlap || submissionOverlap)
		})
		if !overlaps {
			return false
		}
	}

	return failed
}

// CheckIdleForResource checks retained attempts for one resource incarnation.
// Qualification separately requires every attempt to succeed.
func (e *Installation) CheckIdleForResource(ctx context.Context, resource metav1.Object, playbooks ...string) error {
	for _, playbook := range playbooks {
		jobs, err := e.JobsForResource(ctx, resource, playbook)
		if err != nil {
			return err
		}

		for _, job := range jobs {
			switch job.Status {
			case "successful", "failed", "error", "canceled":
			default:
				return fmt.Errorf("AWX job %d is still %s", job.ID, job.Status)
			}
		}
	}

	return nil
}

// CheckIdle rejects active scoped automation and unreadable job inputs before reuse.
func (e *Installation) CheckIdle(ctx context.Context, namespace string, playbooks ...string) error {
	for _, playbook := range playbooks {
		jobs, err := e.Client.ListActiveJobsByPlaybook(ctx, playbook)
		if err != nil {
			return err
		}

		for _, job := range jobs {
			switch job.Status {
			case "successful", "failed", "error", "canceled":
				continue
			}

			scope, err := parseJobResourceScope(job)
			if err != nil || scope.Metadata.Namespace == "" {
				return fmt.Errorf("active AWX job %d has unreadable resource scope", job.ID)
			}

			if scope.Metadata.Namespace == namespace {
				slog.DebugContext(ctx, "installation reuse blocked by active automation",
					"namespace", namespace,
					"job", job.ID,
					"status", job.Status,
					"playbook", playbook,
				)

				return fmt.Errorf("AWX job %d is still %s", job.ID, job.Status)
			}
		}
	}

	return nil
}
