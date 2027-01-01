/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package controllers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"sync"
	"time"

	"github.com/spf13/pflag"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	healthv1 "google.golang.org/grpc/health/grpc_health_v1"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/health"
	"github.com/osac-project/osac/fulfillment-service/internal/work"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// ReconcilerFunction is a function that receives the current state of an object and reconciles it.
type ReconcilerFunction[O dao.Object] func(ctx context.Context, object O) error

type fallbackSnapshotContextKey struct{}

// ContextWithFallbackSnapshot marks a context as reconciling the event payload
// because the fresh object read failed.
func ContextWithFallbackSnapshot(parent context.Context) context.Context {
	return context.WithValue(parent, fallbackSnapshotContextKey{}, true)
}

// UsingFallbackSnapshot reports whether the context is marked as a fallback
// snapshot reconcile.
func UsingFallbackSnapshot(ctx context.Context) bool {
	value, ok := ctx.Value(fallbackSnapshotContextKey{}).(bool)
	return ok && value
}

// RequeueAfter marks an error as retryable and asks the reconciler to retry the
// object after delay. The delay doubles after each failed retry, up to one
// minute. The original error remains available through errors.Is and errors.As.
func RequeueAfter(err error, delay time.Duration) error {
	if err == nil || delay <= 0 {
		return err
	}
	return &requeueAfterError{cause: err, delay: delay, exponentialBackoff: true}
}

// RequeueAtInterval marks an error as retryable and asks the reconciler to retry
// the object at the same interval after each failed retry. The original error
// remains available through errors.Is and errors.As.
func RequeueAtInterval(err error, interval time.Duration) error {
	if err == nil || interval <= 0 {
		return err
	}
	return &requeueAfterError{cause: err, delay: interval}
}

// RequeueAfterKubernetesDeletion retries a resource after requesting deletion
// of its Kubernetes object. Kubernetes finalizers complete asynchronously, and
// the fulfillment event stream does not observe those Kubernetes changes.
func RequeueAfterKubernetesDeletion(resource string) error {
	return RequeueAtInterval(fmt.Errorf("kubernetes %s deletion is still in progress", resource), time.Second)
}

// RequeueAfterNetworkingCleanup retries a workload after automatic attachments
// or ExternalIPs have been requested for deletion but still have finalizers.
func RequeueAfterNetworkingCleanup() error {
	return RequeueAtInterval(errors.New("automatic workload networking resources are still terminating"), time.Second)
}

// IsRequeueable reports whether err carries a reconciliation retry interval.
func IsRequeueable(err error) bool {
	var retryable interface{ RequeueAfter() time.Duration }
	return errors.As(err, &retryable)
}

type requeueAfterError struct {
	cause              error
	delay              time.Duration
	exponentialBackoff bool
}

func (e *requeueAfterError) Error() string               { return e.cause.Error() }
func (e *requeueAfterError) Unwrap() error               { return e.cause }
func (e *requeueAfterError) RequeueAfter() time.Duration { return e.delay }
func (e *requeueAfterError) UseExponentialBackoff() bool { return e.exponentialBackoff }

type scheduledRetry struct {
	timer  *time.Timer
	cancel chan struct{}
}

const maxRequeueDelay = time.Minute

// conflictRetryDelay is the initial delay before retrying a reconciliation that failed with an update conflict.
const conflictRetryDelay = time.Second

// ReconcilerBuilder contains the data and logic needed to create a controller. Don't create instances f this directly,
// use the NewReconciler function instead.
type ReconcilerBuilder[O dao.Object] struct {
	relatedObject  func(*privatev1.Event) O
	logger         *slog.Logger
	name           string
	flags          *pflag.FlagSet
	function       ReconcilerFunction[O]
	eventFilter    string
	objectFilter   string
	sync           bool
	syncInterval   time.Duration
	watchInterval  time.Duration
	grpcClient     *grpc.ClientConn
	healthReporter health.Reporter
}

// Reconciler simplifies use of the API for clients.
type Reconciler[O dao.Object] struct {
	relatedObject  func(*privatev1.Event) O
	logger         *slog.Logger
	name           string
	function       ReconcilerFunction[O]
	eventFilter    string
	objectFilter   string
	syncLoop       *work.Loop
	watchLoop      *work.Loop
	grpcClient     *grpc.ClientConn
	healthName     string
	healthReporter health.Reporter
	payloadField   protoreflect.FieldDescriptor
	listMethod     string
	listRequest    proto.Message
	listResponse   proto.Message
	getMethod      string
	getRequest     proto.Message
	getResponse    proto.Message
	objectChannel  chan O
	eventsClient   privatev1.EventsClient
	retryMu        sync.Mutex
	retryTimers    map[string]*scheduledRetry
	retryAttempts  map[string]uint8
}

// NewReconciler creates a builder that can then be used to configure and create a controller.
func NewReconciler[O dao.Object]() *ReconcilerBuilder[O] {
	return &ReconcilerBuilder[O]{
		sync:          true,
		syncInterval:  1 * time.Hour,
		watchInterval: 10 * time.Second,
	}
}

// SetLogger sets the logger. This is mandatory.
func (b *ReconcilerBuilder[O]) SetLogger(value *slog.Logger) *ReconcilerBuilder[O] {
	b.logger = value
	return b
}

// SetName sets the name of the reconciler. This is used for health reporting, logging and the event consumer group.
// It must be an RFC 1123 DNS label with at most 52 characters, leaving room for the event group's -reconciler suffix.
// Replicas of the same reconciler must use the same name; reconcilers with different filters must use different names.
func (b *ReconcilerBuilder[O]) SetName(value string) *ReconcilerBuilder[O] {
	b.name = value
	return b
}

// SetClient sets the gRPC client that will be used to talk to the server. This is mandatory.
func (b *ReconcilerBuilder[O]) SetClient(value *grpc.ClientConn) *ReconcilerBuilder[O] {
	b.grpcClient = value
	return b
}

// SetFunction sets the function that does the actual reconciliation. This is mandatory.
func (b *ReconcilerBuilder[O]) SetFunction(value ReconcilerFunction[O]) *ReconcilerBuilder[O] {
	b.function = value
	return b
}

// SetEventFilter sets the filter that will be used to decide which events trigger a reconciliation. This is optional,
// by default all events affecting objects of the type supported by the reconciler will trigger a reconciliation.
func (b *ReconcilerBuilder[O]) SetEventFilter(value string) *ReconcilerBuilder[O] {
	b.eventFilter = value
	return b
}

// SetRelatedObject maps a related event to the object ID that should be re-read.
// Return a nil object for events that still require a full sync.
func (b *ReconcilerBuilder[O]) SetRelatedObject(value func(*privatev1.Event) O) *ReconcilerBuilder[O] {
	b.relatedObject = value
	return b
}

// SetObjectFilter sets the filter that will be used to decide which objects will be reconciled during periodic
// synchronization. This is optional, by default all objects of the type supported by the reconciler will be
// reconciled.
func (b *ReconcilerBuilder[O]) SetObjectFilter(value string) *ReconcilerBuilder[O] {
	b.objectFilter = value
	return b
}

// SetSync enables or disables startup, periodic and watch-restart synchronization. This is optional, and the default
// is true. Event-driven reconciliation remains enabled, including full scans triggered by related-resource events.
func (b *ReconcilerBuilder[O]) SetSync(value bool) *ReconcilerBuilder[O] {
	b.sync = value
	return b
}

// SetSyncInterval sets how often the reconciler will fetch and reconcile again all the objects when sync is enabled.
// This is optional, and the default is one hour.
func (b *ReconcilerBuilder[O]) SetSyncInterval(value time.Duration) *ReconcilerBuilder[O] {
	b.syncInterval = value
	return b
}

// SetWatchInterval sets how long the reconciler will wait before trying to start watching again when the stream stops.
// This is optional, and the default is 10 seconds.
func (b *ReconcilerBuilder[O]) SetWatchInterval(value time.Duration) *ReconcilerBuilder[O] {
	b.watchInterval = value
	return b
}

// SetHealthReporter sets the health reporter that will be used to report the health of the reconciler. This is
// optional.
func (b *ReconcilerBuilder[O]) SetHealthReporter(value health.Reporter) *ReconcilerBuilder[O] {
	b.healthReporter = value
	return b
}

// SetFlags sets the command line flags that should be used to configure the reconciler. This is optional.
func (b *ReconcilerBuilder[O]) SetFlags(flags *pflag.FlagSet, name string) *ReconcilerBuilder[O] {
	b.flags = flags
	return b
}

// Build uses the data stored in the buider to create a new reconciler.
func (b *ReconcilerBuilder[O]) Build() (result *Reconciler[O], err error) {
	// Check parameters:
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.name == "" {
		err = errors.New("name is mandatory")
		return
	}
	if !reconcilerNameRE.MatchString(b.name) {
		err = errors.New("name must be a valid RFC 1123 DNS label")
		return
	}
	maxNameLength := 63 - len(reconcilerGroupSuffix)
	if len(b.name) > maxNameLength {
		err = fmt.Errorf(
			"name must be at most %d characters to allow the '%s' group suffix",
			maxNameLength, reconcilerGroupSuffix)
		return
	}
	if b.grpcClient == nil {
		err = errors.New("gRPC client is mandatory")
		return
	}
	if b.function == nil {
		err = errors.New("function is mandatory")
		return
	}
	if b.sync && b.syncInterval <= 0 {
		err = fmt.Errorf("sync interval should be positive, but it is %s", b.syncInterval)
		return
	}
	// Find the field of the event payload that contains the type of objects supported by the reconciler:
	payloadField, err := b.findPayloadField()
	if err != nil {
		err = fmt.Errorf("failed to find payload field: %w", err)
		return
	}

	// Find the method that will be used to list objects during synchronization:
	listMethod, listRequest, listResponse, err := b.findListMethod()
	if err != nil {
		err = fmt.Errorf("failed to find list method: %w", err)
		return
	}

	// Find the method that will be used to get a single object before reconciliation:
	getMethod, getRequest, getResponse, err := b.findGetMethod()
	if err != nil {
		err = fmt.Errorf("failed to find get method: %w", err)
		return
	}

	// Set the default event filter:
	eventFilter := b.eventFilter
	if eventFilter == "" {
		eventFilter = fmt.Sprintf("has(event.%s)", payloadField.Name())
	}

	// Set the default object filter:
	objectFilter := b.objectFilter
	if objectFilter == "" {
		// TODO: Calculate a default object filter once object filtering support is implemented.
		objectFilter = ""
	}

	// Create the events client:
	eventsClient := privatev1.NewEventsClient(b.grpcClient)

	// Calculate the name of the reconciler for health reporting:
	healthName := fmt.Sprintf("%s_reconciler", b.name)

	// Create and populate the object:
	reconciler := &Reconciler[O]{
		logger:         b.logger,
		function:       b.function,
		name:           b.name,
		eventFilter:    eventFilter,
		relatedObject:  b.relatedObject,
		objectFilter:   b.objectFilter,
		grpcClient:     b.grpcClient,
		healthName:     healthName,
		healthReporter: b.healthReporter,
		payloadField:   payloadField,
		listMethod:     listMethod,
		listRequest:    listRequest,
		listResponse:   listResponse,
		getMethod:      getMethod,
		getRequest:     getRequest,
		getResponse:    getResponse,
		objectChannel:  make(chan O),
		eventsClient:   eventsClient,
		retryTimers:    make(map[string]*scheduledRetry),
		retryAttempts:  make(map[string]uint8),
	}

	// Create the sync loop if enabled:
	if b.sync {
		reconciler.syncLoop, err = work.NewLoop().
			SetLogger(b.logger).
			SetName("sync").
			SetInterval(b.syncInterval).
			SetWorkFunc(reconciler.syncObjects).
			Build()
		if err != nil {
			err = fmt.Errorf("failed to create sync loop: %w", err)
			return
		}
	}

	// Create the watch loop:
	reconciler.watchLoop, err = work.NewLoop().
		SetLogger(b.logger).
		SetName("watch").
		SetInterval(b.watchInterval).
		SetWorkFunc(reconciler.watchEvents).
		Build()
	if err != nil {
		err = fmt.Errorf("failed to create watch loop: %w", err)
		return
	}

	// Return the result:
	result = reconciler
	return
}

// findPayloadField finds the field of the event type that contains the payload for the type supported by the
// reconciler. For example, if the type is a cluster order then the field will be `cluster`, if it is a cluster template
// it will be `cluster_template`, etc.
func (b *ReconcilerBuilder[O]) findPayloadField() (result protoreflect.FieldDescriptor, err error) {
	var (
		event  *privatev1.Event
		object O
	)
	eventDesc := event.ProtoReflect().Descriptor()
	eventFields := eventDesc.Fields()
	objectDesc := object.ProtoReflect().Descriptor()
	for i := range eventFields.Len() {
		eventField := eventFields.Get(i)
		if eventField.Kind() != protoreflect.MessageKind {
			continue
		}
		if eventField.Message().FullName() == objectDesc.FullName() {
			result = eventField
			return
		}
	}
	err = fmt.Errorf("failed to find event field for type '%T'", object)
	return
}

// findListMethod finds the method that will be used to list objects.
func (b *ReconcilerBuilder[O]) findListMethod() (name string, request, response proto.Message, err error) {
	// Determine the name of the package of the supported type:
	var object O
	objectDesc := object.ProtoReflect().Descriptor()
	objectName := objectDesc.FullName()
	objectPkg := objectName.Parent()

	// Iterate over all the files, services and methods of the package to find list method:
	var methodDesc protoreflect.MethodDescriptor
	protoregistry.GlobalFiles.RangeFilesByPackage(
		objectPkg,
		func(fileDesc protoreflect.FileDescriptor) bool {
			serviceDescs := fileDesc.Services()
			for i := range serviceDescs.Len() {
				serviceDesc := serviceDescs.Get(i)
				methodDescs := serviceDesc.Methods()
				for j := range methodDescs.Len() {
					currentDesc := methodDescs.Get(j)
					if currentDesc.Name() != protoreflect.Name("List") {
						continue
					}
					itemsDesc := currentDesc.Output().Fields().ByName("items")
					if itemsDesc == nil || !itemsDesc.IsList() {
						continue
					}
					if itemsDesc.Message().FullName() != objectName {
						continue
					}
					methodDesc = currentDesc
					return false
				}
			}
			return true
		},
	)
	if methodDesc == nil {
		err = fmt.Errorf("failed to find list method for type '%T", object)
		return
	}

	// Find the request and response types:
	requestType, err := protoregistry.GlobalTypes.FindMessageByName(methodDesc.Input().FullName())
	if err != nil {
		return
	}
	request = requestType.New().Interface()
	responseType, err := protoregistry.GlobalTypes.FindMessageByName(methodDesc.Output().FullName())
	if err != nil {
		return
	}
	response = responseType.New().Interface()

	// Calculate the name of the method with the `/service/method` format that is used to invoke it:
	fullMethodName := methodDesc.FullName()
	name = fmt.Sprintf("/%s/%s", fullMethodName.Parent(), fullMethodName.Name())

	return
}

// findGetMethod finds the method that will be used to get a single object by ID.
func (b *ReconcilerBuilder[O]) findGetMethod() (name string, request, response proto.Message, err error) {
	var object O
	objectDesc := object.ProtoReflect().Descriptor()
	objectName := objectDesc.FullName()
	objectPkg := objectName.Parent()

	var methodDesc protoreflect.MethodDescriptor
	protoregistry.GlobalFiles.RangeFilesByPackage(
		objectPkg,
		func(fileDesc protoreflect.FileDescriptor) bool {
			serviceDescs := fileDesc.Services()
			for i := range serviceDescs.Len() {
				serviceDesc := serviceDescs.Get(i)
				methodDescs := serviceDesc.Methods()
				for j := range methodDescs.Len() {
					currentDesc := methodDescs.Get(j)
					if currentDesc.Name() != protoreflect.Name("Get") {
						continue
					}
					objectField := currentDesc.Output().Fields().ByName("object")
					if objectField == nil {
						continue
					}
					if objectField.Message().FullName() != objectName {
						continue
					}
					methodDesc = currentDesc
					return false
				}
			}
			return true
		},
	)
	if methodDesc == nil {
		err = fmt.Errorf("failed to find get method for type '%T'", object)
		return
	}

	requestType, err := protoregistry.GlobalTypes.FindMessageByName(methodDesc.Input().FullName())
	if err != nil {
		return
	}
	request = requestType.New().Interface()
	responseType, err := protoregistry.GlobalTypes.FindMessageByName(methodDesc.Output().FullName())
	if err != nil {
		return
	}
	response = responseType.New().Interface()

	fullMethodName := methodDesc.FullName()
	name = fmt.Sprintf("/%s/%s", fullMethodName.Parent(), fullMethodName.Name())

	return
}

// getObject re-reads the current state of an object from the server by ID. This is used before
// reconciliation to avoid acting on stale data from the channel.
func (c *Reconciler[O]) getObject(ctx context.Context, id string) (result O, err error) {
	type requestIface interface {
		SetId(string)
	}
	type responseIface interface {
		GetObject() O
	}
	rpcCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	requestMsg := proto.Clone(c.getRequest).(requestIface)
	requestMsg.SetId(id)
	responseMsg := proto.Clone(c.getResponse).(responseIface)
	err = c.grpcClient.Invoke(rpcCtx, c.getMethod, requestMsg, responseMsg)
	if err != nil {
		return
	}
	result = responseMsg.GetObject()
	return
}

// Start starts the controller. To stop it cancel the context.
//
// Each reconciliation starts from a fresh read, and retries use a copy taken before the function ran. Conflicts
// (Aborted) without their own retry interval are retried after conflictRetryDelay with exponential backoff. A
// conflict-only failure logs at DEBUG until the backoff is capped, then at WARN; anything else logs at ERROR.
func (c *Reconciler[O]) Start(ctx context.Context) error {
	defer c.stopRetries()

	// Start the watch and sync loops:
	go func() {
		if err := c.watchLoop.Run(ctx); err != nil {
			c.logger.ErrorContext(ctx, "Watch loop failed", slog.Any("error", err))
		}
	}()
	if c.syncLoop != nil {
		go func() {
			if err := c.syncLoop.Run(ctx); err != nil {
				c.logger.ErrorContext(ctx, "Sync loop failed", slog.Any("error", err))
			}
		}()
	}

	// Run the reconcile loop:
	for {
		select {
		case <-ctx.Done():
			return context.Canceled
		case object := <-c.objectChannel:
			functionCtx := ctx
			fresh, err := c.getObject(ctx, object.GetId())
			if grpcstatus.Code(err) == grpccodes.NotFound {
				c.cancelRetry(object.GetId())
				continue
			}
			if err != nil {
				c.logger.ErrorContext(
					ctx,
					"Failed to re-read object before reconciliation, "+
						"will reconcile with potentially stale state",
					slog.String("id", object.GetId()),
					slog.Any("error", err),
				)
				fresh = object
				functionCtx = ContextWithFallbackSnapshot(ctx)
			}
			c.logger.DebugContext(ctx, "Reconciling object",
				slog.String("id", fresh.GetId()),
			)
			snapshot := proto.Clone(fresh).(O)
			err = c.function(functionCtx, fresh)
			if err != nil {
				conflict := !IsRequeueable(err) && IsConflict(err)
				if conflict && isOnlyConflict(err) {
					level := c.conflictLogLevel(snapshot.GetId())
					message := "Reconciliation conflicted with a concurrent update, will retry"
					if level >= slog.LevelWarn {
						message = "Reconciliation keeps conflicting with concurrent updates, will retry"
					}
					c.logger.Log(
						ctx,
						level,
						message,
						slog.String("id", snapshot.GetId()),
						slog.Any("error", err),
					)
				} else {
					c.logger.ErrorContext(
						ctx,
						"Reconciliation failed",
						slog.String("id", snapshot.GetId()),
						slog.Any("error", err),
					)
				}
				if conflict {
					err = RequeueAfter(err, conflictRetryDelay)
				}
				c.requeue(ctx, snapshot, err)
			} else {
				c.cancelRetry(fresh.GetId())
			}
		}
	}
}

// conflictLogLevel returns DEBUG while the retry of the object is still backing off, and WARN once it is capped.
func (c *Reconciler[O]) conflictLogLevel(id string) slog.Level {
	c.retryMu.Lock()
	attempt := c.retryAttempts[id]
	c.retryMu.Unlock()
	if requeueDelay(conflictRetryDelay, attempt) >= maxRequeueDelay {
		return slog.LevelWarn
	}
	return slog.LevelDebug
}

func (c *Reconciler[O]) requeue(ctx context.Context, object O, err error) {
	if ctx.Err() != nil {
		return
	}
	var retryable interface{ RequeueAfter() time.Duration }
	if !errors.As(err, &retryable) {
		return
	}
	useBackoff := true
	var policy interface{ UseExponentialBackoff() bool }
	if errors.As(err, &policy) {
		useBackoff = policy.UseExponentialBackoff()
	}
	c.scheduleRetry(ctx, object, retryable.RequeueAfter(), useBackoff)
}

func (c *Reconciler[O]) scheduleRetry(ctx context.Context, object O, requestedDelay time.Duration, useBackoff bool) {
	if requestedDelay <= 0 || ctx.Err() != nil {
		return
	}
	id := object.GetId()
	c.retryMu.Lock()
	if c.retryTimers == nil {
		c.retryTimers = make(map[string]*scheduledRetry)
	}
	if c.retryAttempts == nil {
		c.retryAttempts = make(map[string]uint8)
	}
	if !useBackoff {
		delete(c.retryAttempts, id)
	}
	if _, exists := c.retryTimers[id]; exists {
		c.retryMu.Unlock()
		return
	}
	delay := requestedDelay
	if useBackoff {
		attempt := c.retryAttempts[id]
		delay = requeueDelay(requestedDelay, attempt)
		if attempt < ^uint8(0) {
			c.retryAttempts[id] = attempt + 1
		}
	}
	retry := &scheduledRetry{timer: time.NewTimer(delay), cancel: make(chan struct{})}
	c.retryTimers[id] = retry
	c.retryMu.Unlock()

	go c.waitForRetry(ctx, id, object, retry)
}

func requeueDelay(requested time.Duration, attempt uint8) time.Duration {
	delay := requested
	for i := uint8(0); i < attempt && delay < maxRequeueDelay; i++ {
		if delay > maxRequeueDelay/2 {
			return maxRequeueDelay
		}
		delay *= 2
	}
	if delay > maxRequeueDelay {
		return maxRequeueDelay
	}
	return delay
}

func (c *Reconciler[O]) waitForRetry(ctx context.Context, id string, object O, retry *scheduledRetry) {
	select {
	case <-retry.timer.C:
		c.retryMu.Lock()
		if c.retryTimers[id] != retry {
			c.retryMu.Unlock()
			return
		}
		delete(c.retryTimers, id)
		c.retryMu.Unlock()
		select {
		case c.objectChannel <- object:
		case <-ctx.Done():
		}
	case <-retry.cancel:
		retry.timer.Stop()
	case <-ctx.Done():
		retry.timer.Stop()
		c.retryMu.Lock()
		if c.retryTimers[id] == retry {
			delete(c.retryTimers, id)
		}
		c.retryMu.Unlock()
	}
}

func (c *Reconciler[O]) cancelRetry(id string) {
	c.retryMu.Lock()
	retry := c.retryTimers[id]
	delete(c.retryTimers, id)
	delete(c.retryAttempts, id)
	c.retryMu.Unlock()
	if retry != nil {
		close(retry.cancel)
	}
}

func (c *Reconciler[O]) stopRetries() {
	c.retryMu.Lock()
	retries := make([]*scheduledRetry, 0, len(c.retryTimers))
	for _, retry := range c.retryTimers {
		retries = append(retries, retry)
	}
	c.retryTimers = make(map[string]*scheduledRetry)
	c.retryAttempts = make(map[string]uint8)
	c.retryMu.Unlock()
	for _, retry := range retries {
		close(retry.cancel)
	}
}

func (c *Reconciler[O]) watchEvents(ctx context.Context) error {
	if c.syncLoop != nil {
		c.syncLoop.Kick()
	}
	group := c.name + reconcilerGroupSuffix

	// Close the stream on every return. An abandoned stream keeps its server handler in the consumer group, and
	// that handler goes on taking partitions and committing offsets for events that nobody reads.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	stream, err := c.eventsClient.Watch(ctx, &privatev1.EventsWatchRequest{
		Filter: &c.eventFilter,
		Group:  &group,
	})
	if err != nil {
		c.reportHealth(ctx, healthv1.HealthCheckResponse_NOT_SERVING)
		return err
	}
	c.reportHealth(ctx, healthv1.HealthCheckResponse_SERVING)
	c.logger.DebugContext(
		ctx,
		"Started watching events",
		slog.String("filter", c.eventFilter),
	)
	for {
		response, err := stream.Recv()
		if err != nil {
			c.reportHealth(ctx, healthv1.HealthCheckResponse_NOT_SERVING)
			return err
		}
		event := response.Event.ProtoReflect()
		if event.Has(c.payloadField) {
			object := event.Get(c.payloadField).Message().Interface().(O)
			c.objectChannel <- object
		} else {
			if c.relatedObject != nil {
				if object := c.relatedObject(response.Event); object.GetId() != "" {
					c.objectChannel <- object
					continue
				}
			}
			// A related resource changed. Reconcilers subscribe to these events to retry dependent objects, so
			// they must still be processed when the background sync loop is disabled.
			c.logger.DebugContext(
				ctx,
				"Received event without the expected payload, will trigger a full sync",
				slog.String("eventType", response.GetEvent().GetType().String()),
				slog.String("objectId", eventObjectID(event)),
			)
			err = c.syncObjects(ctx)
			if err != nil {
				return err
			}
		}
	}
}

// eventObjectID returns the identifier of the object carried by the payload of an event, or an empty string when the
// payload carries none.
func eventObjectID(event protoreflect.Message) string {
	oneof := event.Descriptor().Oneofs().ByName("payload")
	if oneof == nil {
		return ""
	}
	field := event.WhichOneof(oneof)
	if field == nil {
		return ""
	}
	payload := event.Get(field).Message()
	idField := payload.Descriptor().Fields().ByName("id")
	if idField == nil {
		return ""
	}
	return payload.Get(idField).String()
}

func (c *Reconciler[O]) syncObjects(ctx context.Context) error {
	type responseIface interface {
		GetItems() []O
	}
	// The server caps the page size, so walk all the pages using the offset of the request and the total of the
	// response. List methods without those fields are invoked once.
	requestMsg := proto.Clone(c.listRequest)
	offsetField := requestMsg.ProtoReflect().Descriptor().Fields().ByName("offset")
	totalField := c.listResponse.ProtoReflect().Descriptor().Fields().ByName("total")
	paged := offsetField != nil && offsetField.Kind() == protoreflect.Int32Kind &&
		totalField != nil && totalField.Kind() == protoreflect.Int32Kind
	var offset int64
	for {
		if paged {
			if offset > math.MaxInt32 {
				return fmt.Errorf("list offset %d exceeds the maximum supported", offset)
			}
			requestMsg.ProtoReflect().Set(offsetField, protoreflect.ValueOfInt32(int32(offset)))
		}
		responseMsg := proto.Clone(c.listResponse)
		err := c.grpcClient.Invoke(ctx, c.listMethod, requestMsg, responseMsg)
		if err != nil {
			return err
		}
		items := responseMsg.(responseIface).GetItems()
		for _, item := range items {
			c.objectChannel <- item
		}
		if !paged || len(items) == 0 {
			return nil
		}
		offset += int64(len(items))
		if offset >= responseMsg.ProtoReflect().Get(totalField).Int() {
			return nil
		}
	}
}

func (c *Reconciler[O]) reportHealth(ctx context.Context, status healthv1.HealthCheckResponse_ServingStatus) {
	if c.healthReporter != nil {
		c.healthReporter.Report(ctx, c.healthName, status)
	}
}

// reconcilerGroupSuffix is the suffix added to the reconciler names to build the 'group' parameter passed to the
// events watch operation.
const reconcilerGroupSuffix = "-reconciler"

// reconcilerNameRE is the regular expression used to validate names of reconcilers, which must be valid DNS labels.
var reconcilerNameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
