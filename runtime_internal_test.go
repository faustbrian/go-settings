package settings

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestRuntimeWithoutPeriodicWorkOwnsNoBackgroundLoop(t *testing.T) {
	key := NewKey("internal", "idle-runtime", StringCodec{})
	runtime, err := NewRuntime(RuntimeConfig{
		Provider: internalSnapshotProvider{}, Chain: Chain(Global()), Definitions: []Definition{key},
		Provenance: ProvenanceProvider, RefreshTimeout: time.Second,
		Policies: map[SettingClass]ClassPolicy{ //nolint:exhaustive,nolintlint // a runtime needs policies only for the classes its definitions use
			ClassStandard: {
				FreshFor: time.Minute, MaxStaleness: time.Minute,
				OnUnavailable: FailClosed, OnStale: ServeLastKnownGood, OnExpired: FailClosed,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	startContext, cancelStart := context.WithTimeout(t.Context(), time.Second)
	defer cancelStart()
	if err := runtime.Start(startContext); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runtime.stopped:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("runtime without periodic work retained a background loop")
	}
	closeContext, cancelClose := context.WithTimeout(t.Context(), time.Second)
	defer cancelClose()
	if err := runtime.Close(closeContext); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshLoopCancellationDuringDebounceSkipsRefresh(t *testing.T) {
	key := NewKey("internal", "debounce-cancellation", StringCodec{})
	enteredDebounce := make(chan struct{})
	refreshAttempted := make(chan struct{}, 1)
	runtime, err := NewRuntime(RuntimeConfig{
		Provider: internalSnapshotProvider{}, Chain: Chain(Global()), Definitions: []Definition{key},
		Provenance: ProvenanceProvider, RefreshTimeout: time.Second,
		MaxJitter: time.Nanosecond,
		Jitter: func(time.Duration) time.Duration {
			close(enteredDebounce)
			return 0
		},
		InvalidationDebounce: time.Minute,
		Executor: RefreshExecutorFunc(func(ctx context.Context, _ func(context.Context) error) error {
			refreshAttempted <- struct{}{}
			return ctx.Err()
		}),
		Policies: map[SettingClass]ClassPolicy{ //nolint:exhaustive,nolintlint // a runtime needs policies only for the classes its definitions use
			ClassStandard: {
				FreshFor: time.Minute, MaxStaleness: time.Minute,
				OnUnavailable: FailClosed, OnStale: ServeLastKnownGood, OnExpired: FailClosed,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	runtime.waiters.Add(1)
	go runtime.runRefreshLoop(ctx)
	runtime.triggers <- struct{}{}
	select {
	case <-enteredDebounce:
	case <-time.After(time.Second):
		t.Fatal("refresh loop did not enter invalidation debounce")
	}
	cancel()

	drained := make(chan struct{})
	go func() {
		runtime.waiters.Wait()
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(time.Second):
		t.Fatal("refresh loop did not drain after debounce cancellation")
	}
	select {
	case <-refreshAttempted:
		t.Fatal("refresh started after debounce cancellation")
	default:
	}
}

func TestRuntimeConstructionRejectsDefaultEncodingFailure(t *testing.T) {
	key := NewKey("internal", "bad-default", StringCodec{}, WithDefault("safe"))
	for name, definition := range map[string]Definition{
		"encoding":   failingDefaultDefinition{Definition: key},
		"validation": invalidDefaultDefinition{Definition: key},
	} {
		_, err := NewRuntime(RuntimeConfig{
			Provider: internalSnapshotProvider{}, Chain: Chain(Global()), Definitions: []Definition{definition},
			Provenance: ProvenanceProvider, RefreshTimeout: time.Second,
			Policies: map[SettingClass]ClassPolicy{ //nolint:exhaustive,nolintlint // a runtime needs policies only for the classes its definitions use
				ClassStandard: {
					FreshFor: time.Minute, MaxStaleness: time.Minute,
					OnUnavailable: UseDefault, OnStale: UseDefault, OnExpired: UseDefault,
				},
			},
		})
		if !errors.Is(err, ErrInvalidDefinition) {
			t.Errorf("%s runtime construction error = %v", name, err)
		}
	}
}

func TestRuntimeClassifiesEveryInvalidationBoundary(t *testing.T) {
	runtime := &Runtime{
		chain: Chain(Global()),
		definitionsByID: map[string]runtimeDefinitionContract{
			"fleet/key": {definition: NewKey("fleet", "key", StringCodec{})},
		},
	}
	valid := Invalidation{
		ProtocolVersion: InvalidationProtocolVersion,
		Scope:           Global(), Key: "fleet/key", Version: 2, State: StateValue,
	}
	malformed := []Invalidation{
		func() Invalidation { event := valid; event.ProtocolVersion++; return event }(),
		func() Invalidation { event := valid; event.Version = 0; return event }(),
		func() Invalidation { event := valid; event.Key = ""; return event }(),
		func() Invalidation { event := valid; event.Scope = Tenant(""); return event }(),
		func() Invalidation { event := valid; event.State = State(255); return event }(),
	}
	for index, event := range malformed {
		if !runtime.acceptInvalidation(event) {
			t.Errorf("malformed invalidation %d was dropped instead of reconciled", index)
		}
	}
	for _, state := range []State{StateMissing, StateValue, StateCleared} {
		event := valid
		event.State = state
		if !runtime.acceptInvalidation(event) {
			t.Errorf("valid state %d did not request reconciliation", state)
		}
		runtime.state.Store(&runtimeState{snapshot: Snapshot{records: map[snapshotCoordinate]Record{
			{scope: event.Scope, key: event.Key}: {Version: event.Version},
		}}})
		if runtime.acceptInvalidation(event) {
			t.Errorf("duplicate state %d invalidation was not dropped", state)
		}
		event.Version--
		if runtime.acceptInvalidation(event) {
			t.Errorf("reordered state %d invalidation was not dropped", state)
		}
		runtime.state.Store(nil)
	}
}

func TestRuntimeUnknownInvalidationsDoNotRetainAttackerControlledCoordinates(t *testing.T) {
	t.Parallel()

	key := NewKey("fleet", "credential", StringCodec{})
	runtime := &Runtime{
		chain: Chain(Global()),
		definitionsByID: map[string]runtimeDefinitionContract{
			key.StableID(): {definition: key},
		},
	}
	for index := range 10_000 {
		event := Invalidation{
			ProtocolVersion: InvalidationProtocolVersion,
			Scope:           Global(), Key: fmt.Sprintf("unregistered/%d", index),
			Version: 1, State: StateValue,
		}
		if !runtime.acceptInvalidation(event) {
			t.Fatalf("unknown coordinate %d did not request reconciliation", index)
		}
	}
}

func TestRuntimeUntrustedFutureInvalidationCannotSuppressLaterChange(t *testing.T) {
	t.Parallel()

	key := NewKey("fleet", "credential", StringCodec{})
	runtime := &Runtime{
		chain: Chain(Global()),
		definitionsByID: map[string]runtimeDefinitionContract{
			key.StableID(): {definition: key},
		},
	}
	forged := Invalidation{
		ProtocolVersion: InvalidationProtocolVersion,
		Scope:           Global(), Key: key.StableID(), Version: ^uint64(0), State: StateValue,
	}
	if !runtime.acceptInvalidation(forged) {
		t.Fatal("future invalidation did not request reconciliation")
	}
	legitimate := forged
	legitimate.Version = 2
	if !runtime.acceptInvalidation(legitimate) {
		t.Fatal("future invalidation suppressed a later legitimate change")
	}
}

func TestRuntimeJitterClampsToInclusiveConfiguredBounds(t *testing.T) {
	const (
		base    = 20 * time.Millisecond
		maximum = 10 * time.Millisecond
	)
	for _, test := range []struct {
		name   string
		jitter time.Duration
		want   time.Duration
	}{
		{name: "negative", jitter: -1, want: base},
		{name: "zero", jitter: 0, want: base},
		{name: "maximum", jitter: maximum, want: base + maximum},
		{name: "excessive", jitter: maximum + 1, want: base + maximum},
	} {
		runtime := &Runtime{maxJitter: maximum, jitter: func(time.Duration) time.Duration { return test.jitter }}
		if got := runtime.withJitter(base); got != test.want {
			t.Errorf("%s jitter = %v, want %v", test.name, got, test.want)
		}
	}
	if got := (&Runtime{}).withJitter(base); got != base {
		t.Fatalf("disabled jitter = %v, want %v", got, base)
	}
}

type failingDefaultDefinition struct{ Definition }

func (failingDefaultDefinition) DefaultEncoded() ([]byte, bool, error) {
	return nil, true, errors.New("encode default")
}

type invalidDefaultDefinition struct{ Definition }

func (invalidDefaultDefinition) ValidateEncoded([]byte) error {
	return errors.New("invalid encoded default")
}

type internalSnapshotProvider struct{}

func (internalSnapshotProvider) Capabilities() Capabilities {
	return Capabilities{Snapshots: true}
}
func (internalSnapshotProvider) Get(context.Context, Scope, string) (Record, bool, error) {
	return Record{}, false, nil
}
func (internalSnapshotProvider) BulkGet(context.Context, []Scope, []string) ([]Record, error) {
	return nil, nil
}
func (internalSnapshotProvider) Apply(context.Context, Mutation) (Record, error) {
	return Record{}, ErrUnsupported
}
func (internalSnapshotProvider) BulkApply(context.Context, []Mutation) ([]Record, error) {
	return nil, ErrUnsupported
}
func (internalSnapshotProvider) History(context.Context, HistoryQuery) ([]ChangeRecord, error) {
	return nil, ErrUnsupported
}
