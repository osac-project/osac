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

package models

import (
	"cmp"
	"context"
	"slices"
	"strings"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// CatalogApps names the Argo CD ApplicationSets on the hub that deliver what
// git mode commits. Each generates one Application per cluster, named
// <ApplicationSet>-<cluster> and owned by the ApplicationSet. Empty fields
// take the defaults, the names of kahowell/ai-grid-tenant's
// apps/acm-models/hub/catalog-04-applicationsets.yaml.
type CatalogApps struct {
	// Namespace holds the ApplicationSets and their Applications
	// (AI_GRID_CATALOG_APP_NAMESPACE, default openshift-gitops).
	Namespace string
	// Models delivers each cluster's LLMInferenceServices
	// (AI_GRID_CATALOG_MODELS_APPSET).
	Models string
	// Ingress delivers every model's ExternalModel and MaaSModelRef
	// (AI_GRID_CATALOG_INGRESS_APPSET).
	Ingress string
	// Subscriptions delivers every MaaSSubscription and MaaSAuthPolicy
	// (AI_GRID_CATALOG_SUBSCRIPTIONS_APPSET).
	Subscriptions string
}

// The defaults for CatalogApps.
const (
	DefaultCatalogAppNamespace        = "openshift-gitops"
	DefaultCatalogModelsAppSet        = "acm-models-catalog-models"
	DefaultCatalogIngressAppSet       = "acm-models-catalog-ingress"
	DefaultCatalogSubscriptionsAppSet = "acm-models-catalog-subscriptions"
)

func (a CatalogApps) withDefaults() CatalogApps {
	for _, field := range []struct {
		value *string
		def   string
	}{
		{&a.Namespace, DefaultCatalogAppNamespace},
		{&a.Models, DefaultCatalogModelsAppSet},
		{&a.Ingress, DefaultCatalogIngressAppSet},
		{&a.Subscriptions, DefaultCatalogSubscriptionsAppSet},
	} {
		if *field.value == "" {
			*field.value = field.def
		}
	}
	return a
}

// CatalogSet picks one of the catalog's ApplicationSets.
type CatalogSet int

const (
	ModelsSet CatalogSet = iota
	IngressSet
	SubscriptionsSet
)

func (a CatalogApps) name(set CatalogSet) string {
	switch set {
	case ModelsSet:
		return a.Models
	case IngressSet:
		return a.Ingress
	default:
		return a.Subscriptions
	}
}

// The kinds git mode reads status for.
const (
	kindLLMInferenceService = "LLMInferenceService"
	kindExternalModel       = "ExternalModel"
	kindMaaSModelRef        = "MaaSModelRef"
	kindMaaSSubscription    = "MaaSSubscription"
	kindMaaSAuthPolicy      = "MaaSAuthPolicy"
	kindNetworkPolicy       = "NetworkPolicy"
)

// CatalogStatusReader reads the persisted Application health observations
// reported by the MaaS Hub observer for objects that Git mode delivers.
type CatalogStatusReader struct {
	applications    []*privatev1.CatalogApplicationObservation
	apps            CatalogApps
	desiredRevision string
}

// NewCatalogStatusReader reads the latest Application observations stored by Fulfillment.
func NewCatalogStatusReader(applications []*privatev1.CatalogApplicationObservation, apps CatalogApps) *CatalogStatusReader {
	return &CatalogStatusReader{applications: applications, apps: apps.withDefaults()}
}

// AtRevision makes the reader treat an Application whose desired revision is
// not revision as out of sync: it cannot attest that the objects as of that
// revision are applied.
func (r *CatalogStatusReader) AtRevision(revision string) *CatalogStatusReader {
	return r.atRevision(revision)
}

func (r *CatalogStatusReader) atRevision(revision string) *CatalogStatusReader {
	r.desiredRevision = revision
	return r
}

// ObjectState is what a cluster reports about one object.
type ObjectState int

const (
	// StatePending: not delivered yet, out of sync, or still progressing.
	StatePending ObjectState = iota
	// StateReady: in sync and healthy.
	StateReady
	// StateFailed: degraded, or its sync failed.
	StateFailed
)

// ObjectReport is one cluster's report about one object.
type ObjectReport struct {
	State ObjectState
	// Message is Argo CD's health or sync message, when it has one.
	Message string
	// Retrying: pending because its sync failed and Argo CD is retrying it,
	// such as an AppProject refusing the kind or namespace. Message then
	// says why.
	Retrying bool
	// NoSubscription: a MaaSModelRef whose backend is healthy but that no
	// active MaaSSubscription and MaaSAuthPolicy pair covers yet. Its state
	// is pending, because MaaS doesn't serve it to anyone yet.
	NoSubscription bool
	// AwaitingSubscriptionAndBackend is a MaaSModelRef awaiting both a
	// governance pair and a ready external backend.
	AwaitingSubscriptionAndBackend bool
	// Sync is whether Argo CD has applied the object as Git has it, apart
	// from its health; SyncMessage is the sync operation's message while
	// that sync failed or is being retried.
	Sync        SyncState
	SyncMessage string
	// Live is what the object on the cluster says, apart from its sync: an
	// object out of sync can still be the previous revision, running.
	// LiveMessage is its health message.
	Live        LiveState
	LiveMessage string
}

// SyncState is whether Argo CD has applied an object as Git has it.
type SyncState int

const (
	// SyncPending: not applied yet. The object is OutOfSync or Missing,
	// or Argo CD is still retrying its sync.
	SyncPending SyncState = iota
	// SyncSynced: the live object matches Git.
	SyncSynced
	// SyncFailed: Argo CD's sync to the revision it wants failed and it has
	// stopped retrying.
	SyncFailed
)

// LiveState is what an object on the cluster says, from its Argo CD health
// alone.
type LiveState int

const (
	// LiveAbsent: the object isn't on the cluster (health Missing, or no
	// health while it is out of sync).
	LiveAbsent LiveState = iota
	// LiveStarting: Progressing, Suspended, Unknown or no health, or
	// Degraded with a message that names a step still under way.
	LiveStarting
	// LiveReady: Healthy.
	LiveReady
	// LiveFailed: Degraded for any other reason.
	LiveFailed
	// LiveStopped: an LLMInferenceService KServe reports stopped, because
	// it carries the serving.kserve.io/stop annotation.
	LiveStopped
)

// ObjectReports maps each cluster that has an Application in the set to the
// objects of one kind it lists, by name. A cluster without an Application in
// the set isn't in the map. An object its Application doesn't list isn't on
// that cluster yet.
type ObjectReports map[string]map[string]ObjectReport

// Read returns, for each cluster with an observed Application in set, what it
// reports about objects of kind. A nil reader reports nothing.
func (r *CatalogStatusReader) Read(ctx context.Context, set CatalogSet, kind string) (ObjectReports, error) {
	if r == nil {
		return nil, nil
	}
	_ = ctx
	appSet := r.apps.name(set)
	out := ObjectReports{}
	for _, app := range r.applications {
		if app.GetApplicationSet() != appSet || app.GetCluster() == "" {
			continue
		}
		out[app.GetCluster()] = applicationReports(app, kind, r.desiredRevision)
	}
	return out, nil
}

// ObjectKey names one namespaced object by kind.
type ObjectKey struct {
	Kind      string
	Namespace string
	Name      string
}

// SharedResource is an object a model would write that an Application outside
// the catalog already delivers.
type SharedResource struct {
	Object      ObjectKey
	Application string
	// Pruning: the Application no longer wants the object, but Argo CD hasn't
	// pruned it, so it still carries that Application's tracking.
	Pruning bool
}

// SharedResources returns matching resources from observed Applications that
// are not owned by one of the catalog ApplicationSets.
func (r *CatalogStatusReader) SharedResources(ctx context.Context, objects []ObjectKey) ([]SharedResource, error) {
	if r == nil || len(objects) == 0 {
		return nil, nil
	}
	_ = ctx
	var out []SharedResource
	for _, app := range r.applications {
		if r.isCatalogApp(app) {
			continue
		}
		for _, res := range app.GetResources() {
			key := ObjectKey{Kind: res.GetKind(), Namespace: res.GetNamespace(), Name: res.GetName()}
			if slices.Contains(objects, key) {
				out = append(out, SharedResource{Object: key, Application: app.GetName(), Pruning: res.GetRequiresPruning()})
			}
		}
	}
	slices.SortFunc(out, func(a, b SharedResource) int {
		return cmp.Or(
			strings.Compare(a.Application, b.Application),
			strings.Compare(a.Object.Kind, b.Object.Kind),
			strings.Compare(a.Object.Namespace, b.Object.Namespace),
			strings.Compare(a.Object.Name, b.Object.Name),
		)
	})
	return out, nil
}

// isCatalogApp reports whether one of the catalog's ApplicationSets
// generated app.
func (r *CatalogStatusReader) isCatalogApp(app *privatev1.CatalogApplicationObservation) bool {
	return app.GetApplicationSet() == r.apps.Models || app.GetApplicationSet() == r.apps.Ingress ||
		app.GetApplicationSet() == r.apps.Subscriptions
}

// applicationReports reads the objects of kind in an Application's
// status.resources. A resource is ready when it is Synced and Healthy;
// failed when Degraded, or out of sync or missing after a failed sync; and
// pending otherwise (OutOfSync, Progressing, Missing, Suspended, Unknown, or
// no health). OutOfSync outranks Healthy: the live object is then the
// previous revision. A failed sync counts only when it was a sync to the
// revision the Application now wants, so an old failure doesn't fail an
// object edited since. While Argo CD retries a failed sync (phase Running,
// retryCount above zero), an object it hasn't synced is pending with the
// operation's message: an AppProject refusal shows only there, not in
// status.conditions, while the resource reads Missing and the Application
// Healthy. Once the retries run out the phase is Failed. Resources Argo CD is pruning (requiresPruning) are
// left out, and when a name repeats (the same object in two namespaces while
// the models namespace moves) the worse report wins.
func applicationReports(app *privatev1.CatalogApplicationObservation, kind, desiredRevision string) map[string]ObjectReport {
	syncFailed, retrying, syncMessage := catalogOperationStatus(app, desiredRevision)
	out := map[string]ObjectReport{}
	for _, res := range app.GetResources() {
		if res.GetKind() != kind {
			continue
		}
		name := res.GetName()
		if name == "" || res.GetRequiresPruning() {
			continue
		}
		synced := catalogSyncStatusName(res.GetSyncStatus())
		if desiredRevision != "" && app.GetDesiredRevision() != desiredRevision {
			// The catalog has advanced past this observation. Its live health may
			// still describe a running previous deployment, but cannot attest that
			// the newly projected object is applied.
			synced = "OutOfSync"
		}
		health := catalogHealthStatusName(res.GetHealthStatus())
		message := res.GetHealthMessage()
		report := ObjectReport{State: StatePending, Message: message}
		split := splitReport(kind, synced, health, message, syncFailed, retrying, syncMessage)
		switch {
		case synced != "Synced" && syncFailed:
			report = ObjectReport{State: StateFailed, Message: syncMessage}
		case synced != "Synced" && retrying:
			report = ObjectReport{State: StatePending, Message: syncMessage, Retrying: true}
		case health == "Degraded":
			report.State = StateFailed
			if synced == "Synced" || !syncFailed {
				report.State, report.NoSubscription = degradedUnderWay(kind, message)
				// Out of sync, the live object is the previous revision:
				// pending, whatever it says.
				if synced != "Synced" {
					report.State, report.NoSubscription = StatePending, false
				}
			}
		case synced == "Synced" && health == "Healthy":
			report.State = StateReady
		}
		report.AwaitingSubscriptionAndBackend = kind == kindMaaSModelRef &&
			synced == "Synced" && message == maasAwaitingSubscriptionAndBackend
		report.Sync, report.SyncMessage, report.Live, report.LiveMessage = split.Sync, split.SyncMessage, split.Live, split.LiveMessage
		if previous, seen := out[name]; seen && worse(previous.State, report.State) {
			continue
		}
		out[name] = report
	}
	return out
}

func catalogOperationStatus(app *privatev1.CatalogApplicationObservation, desiredRevision string) (failed, retrying bool, message string) {
	message = app.GetOperationMessage()
	tried := app.GetOperationRevision()
	wanted := app.GetDesiredRevision()
	if desiredRevision != "" {
		wanted = desiredRevision
	}
	revisionMatches := tried != "" && wanted != "" && tried == wanted
	revisionUnknown := tried == ""
	phase := catalogOperationPhaseName(app.GetOperationPhase())
	switch {
	case (phase == "Failed" || phase == "Error") && revisionMatches:
		failed = true
	case phase == "Running" && app.GetRetryCount() > 0 && (revisionUnknown || revisionMatches):
		retrying = true
	}
	return failed, retrying, message
}

// catalogSyncStatusName returns the Argo CD name of a reported sync status,
// or an empty string when none was reported.
func catalogSyncStatusName(value privatev1.CatalogSyncStatus) string {
	switch value {
	case privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_SYNCED:
		return "Synced"
	case privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_OUT_OF_SYNC:
		return "OutOfSync"
	case privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_UNKNOWN:
		return "Unknown"
	default:
		return ""
	}
}

// catalogHealthStatusName returns the Argo CD name of a reported health
// status, or an empty string when none was reported.
func catalogHealthStatusName(value privatev1.CatalogHealthStatus) string {
	switch value {
	case privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_HEALTHY:
		return "Healthy"
	case privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_PROGRESSING:
		return "Progressing"
	case privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_DEGRADED:
		return "Degraded"
	case privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_SUSPENDED:
		return "Suspended"
	case privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_MISSING:
		return "Missing"
	case privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_UNKNOWN:
		return "Unknown"
	default:
		return ""
	}
}

// catalogOperationPhaseName returns the Argo CD name of a reported sync
// operation phase, or an empty string when none was reported.
func catalogOperationPhaseName(value privatev1.CatalogOperationPhase) string {
	switch value {
	case privatev1.CatalogOperationPhase_CATALOG_OPERATION_PHASE_RUNNING:
		return "Running"
	case privatev1.CatalogOperationPhase_CATALOG_OPERATION_PHASE_TERMINATING:
		return "Terminating"
	case privatev1.CatalogOperationPhase_CATALOG_OPERATION_PHASE_FAILED:
		return "Failed"
	case privatev1.CatalogOperationPhase_CATALOG_OPERATION_PHASE_ERROR:
		return "Error"
	case privatev1.CatalogOperationPhase_CATALOG_OPERATION_PHASE_SUCCEEDED:
		return "Succeeded"
	default:
		return ""
	}
}

// splitReport reads a resource's sync and its live state apart, for the
// fields ObjectReport keeps besides State. Sync: Synced is synced; failed
// when the sync to the wanted revision failed; pending otherwise, with the
// operation's message while Argo CD retries it. Live: Healthy is ready;
// Degraded is stopped, starting or failed by its message (degradedUnderWay);
// Missing, or no health while out of sync, is absent; anything else is
// starting.
func splitReport(kind, synced, health, message string, syncFailed, retrying bool, syncMessage string) ObjectReport {
	out := ObjectReport{Sync: SyncPending, Live: LiveStarting, LiveMessage: message}
	switch {
	case synced == "Synced":
		out.Sync = SyncSynced
	case syncFailed:
		out.Sync, out.SyncMessage = SyncFailed, syncMessage
	case retrying:
		out.SyncMessage = syncMessage
	}
	switch {
	case health == "Healthy":
		out.Live = LiveReady
	case health == "Degraded" && kind == kindLLMInferenceService && llmisvcStopped(message):
		out.Live = LiveStopped
	case health == "Degraded":
		if state, _ := degradedUnderWay(kind, message); state == StateFailed {
			out.Live = LiveFailed
		}
	case health == "Missing" || (health == "" && synced != "Synced"):
		out.Live, out.LiveMessage = LiveAbsent, ""
	}
	return out
}

// llmisvcStopped reports whether an LLMInferenceService's Ready message says
// KServe stopped it: with serving.kserve.io/stop "true", every workload and
// router condition is False with "Service is stopped" (opendatahub-io/kserve
// 5aabec9, pkg/controller/v1alpha2/llmisvc), and Ready carries it up.
func llmisvcStopped(message string) bool {
	return strings.Contains(strings.ToLower(message), "service is stopped")
}

// The Ready=False messages, by kind, that are steps still under way rather
// than failures. The catalog's Argo CD health checks (kahowell/ai-grid-tenant
// apps/gitops-config/manifests/argocd.yaml) map every Ready=False to
// Degraded and keep only the condition's message, so the message is all
// there is to tell them apart.
var (
	// KServe's LLMInferenceService copies the first unready step's message
	// into Ready (pkg/controller/v1alpha2/llmisvc, opendatahub-io/kserve
	// 5aabec9), lowercased here: a Deployment below its minimum availability
	// or rolling out, a ScaledObject, route, Gateway or inference pool not
	// accepted or ready yet. A message that dumps a route's or pool's
	// condition, "<type>=False (reason ...)", is a rejection and stays failed
	// (llmisvcRejected). A Deployment below its minimum availability has no
	// deadline: a pod that keeps crashing, can't pull its image or finds no
	// GPU leaves the same message, so it reads as starting too.
	llmisvcStartingMessages = []string{
		"does not have minimum availability",
		"rollout in progress",
		"is progressing",
		"has not been observed yet",
		"accepted them yet",
		"accepted it yet",
		"is not yet accepted by gateway",
		"scaledobject not yet visible",
		"scaledobject conditions not yet available",
		"scaledobject is not yet ready",
		"the following gateways are not ready",
		"is not ready", // "The inference pool <ns>/<name> is not ready"
		"waiting for",
	}
	// llmisvcRejected marks KServe's dump of a route's or pool's failed
	// condition, such as "ns/x: Accepted=False (reason ...)".
	llmisvcRejected = " (reason "
	// maas-controller's MaaSModelRef Ready messages for phase Pending and
	// Unhealthy (deriveModelPhase and its HTTPRoute and tenant steps,
	// opendatahub-io/models-as-a-service 05a5ff90). The first means the route
	// is healthy and only a subscription is missing. For an ExternalModel,
	// MaaS's "backend" is its HTTPRoute accepted by the gateway.
	maasAwaitingSubscription = "Awaiting governance pairing"
	maasPendingMessages      = []string{
		maasAwaitingSubscriptionAndBackend,
		"Governed but backend is not ready",
		"Waiting for HTTPRoute to be created",
	}
	// maas-controller's "Waiting for tenant resolution: <error>", also
	// pending: the route waits for the tenant.
	maasWaitingPrefix = "Waiting for tenant resolution:"
	// maas-controller's "Failed to reconcile HTTPRoute: ExternalModel <name>
	// not found in namespace <ns> ..." (providers_external.go): the
	// MaaSModelRef and its ExternalModel come in one Argo CD sync, and the
	// ref can be reconciled first. Pending, not failed: the next reconcile
	// finds it.
	maasExternalModelPrefix = "Failed to reconcile HTTPRoute: ExternalModel "
	maasNotFoundInNamespace = " not found in namespace "
	// The one pending message that also lacks a subscription.
	maasAwaitingSubscriptionAndBackend = "Awaiting governance pairing and backend readiness"
)

// degradedUnderWay reads the message of a Degraded resource of kind: pending
// when it names a step still under way (and, for a MaaSModelRef waiting only
// for a subscription, noSubscription), failed otherwise.
func degradedUnderWay(kind, message string) (state ObjectState, noSubscription bool) {
	switch kind {
	case kindLLMInferenceService:
		// Stopped on purpose: not serving, and not a failure.
		if llmisvcStopped(message) {
			return StatePending, false
		}
		if strings.Contains(message, llmisvcRejected) {
			return StateFailed, false
		}
		lower := strings.ToLower(message)
		for _, starting := range llmisvcStartingMessages {
			if strings.Contains(lower, starting) {
				return StatePending, false
			}
		}
	case kindMaaSModelRef:
		if message == maasAwaitingSubscription {
			return StatePending, true
		}
		if slices.Contains(maasPendingMessages, message) || strings.HasPrefix(message, maasWaitingPrefix) ||
			(strings.HasPrefix(message, maasExternalModelPrefix) && strings.Contains(message, maasNotFoundInNamespace)) {
			return StatePending, false
		}
	}
	return StateFailed, false
}

// worse reports whether state a is worse than b: failed, then pending, then
// ready.
func worse(a, b ObjectState) bool {
	rank := map[ObjectState]int{StateReady: 0, StatePending: 1, StateFailed: 2}
	return rank[a] > rank[b]
}
