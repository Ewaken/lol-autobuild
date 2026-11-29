package autobuild

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/controlado/lol-autobuild/internal/autobuild/domain"
)

func TestWatchLocalPickTriggersOnce(t *testing.T) {
	t.Parallel()

	events := make(chan domain.LCUEvent)
	lcu := watchTestLCU(watchEventsWithNoticesFrom(events))
	sessionChanges := make(chan uint64, 4)
	cycles := make(chan WatchCycle, 4)
	req := watchTestRequest(func(cycle WatchCycle) {
		cycles <- cycle
	})
	req.OnSessionChange = func(_ domain.ChampSelectIdentity, generation uint64) {
		sessionChanges <- generation
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- newWatchTestService(t, lcu).Watch(ctx, req)
	}()

	identity := domain.ChampSelectIdentity{GameID: "9876"}
	sendWatchEvent(t, events, watchSnapshotEvent(identity, domain.LocalPickUnlocked, 0))
	waitForWatchGeneration(t, sessionChanges)

	sendWatchEvent(t, events, watchUpdateEvent(identity, domain.LocalPickUnlocked, 0))
	sendWatchEvent(t, events, watchUpdateEvent(identity, domain.LocalPickUnlocked, 240))
	sendWatchEvent(t, events, watchUpdateEvent(identity, domain.LocalPickUnlocked, 240))
	sendWatchEvent(t, events, watchUpdateEvent(identity, domain.LocalPickLocked, 240))
	sendWatchEvent(t, events, watchUpdateEvent(identity, domain.LocalPickLocked, 240))
	sendWatchEvent(t, events, watchUpdateEvent(identity, domain.LocalPickUnlocked, 0))
	sendWatchEvent(t, events, domain.LCUEvent{
		EventType:        "Update",
		URI:              champSelectSessionURI,
		ChampSelectPhase: "FINALIZATION",
	})

	cycle := waitForWatchCycle(t, cycles)
	if cycle.Trigger != WatchTriggerEvent {
		t.Fatalf("cycle.Trigger = %q, want %q", cycle.Trigger, WatchTriggerEvent)
	}
	assertNoWatchCycle(t, cycles, 60*time.Millisecond)

	cancel()
	waitForWatchExit(t, errCh)
}

func TestWatchInitialSnapshotDoesNotSync(t *testing.T) {
	t.Parallel()

	t.Run("stale lifecycle events for a locked snapshot", func(t *testing.T) {
		t.Parallel()

		events := make(chan domain.LCUEvent)
		lcu := watchTestLCU(watchEventsWithNoticesFrom(events))
		identity := domain.ChampSelectIdentity{GameID: "42"}
		lcu.snapshotFn = func(context.Context) (domain.ChampSelectState, domain.SnapshotState, error) {
			return domain.ChampSelectState{SessionKey: "game:42", Identity: identity}, domain.SnapshotPresent, nil
		}
		sessionChanges := make(chan uint64, 4)
		cycles := make(chan WatchCycle, 4)
		req := watchTestRequest(func(cycle WatchCycle) { cycles <- cycle })
		req.OnSessionChange = func(_ domain.ChampSelectIdentity, generation uint64) {
			sessionChanges <- generation
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		errCh := make(chan error, 1)
		go func() { errCh <- newWatchTestService(t, lcu).Watch(ctx, req) }()

		sendWatchEvent(t, events, watchSnapshotEvent(identity, domain.LocalPickLocked, 240))
		waitForWatchGeneration(t, sessionChanges)

		sendWatchEvent(t, events, domain.LCUEvent{EventType: "Delete", URI: champSelectSessionURI})
		sendWatchEvent(t, events, domain.LCUEvent{EventType: "Create", URI: champSelectSessionURI})
		sendWatchEvent(t, events, watchUpdateEvent(identity, domain.LocalPickUnlocked, 0))
		sendWatchEvent(t, events, watchUpdateEvent(identity, domain.LocalPickLocked, 240))

		assertNoWatchCycle(t, cycles, 60*time.Millisecond)
		assertNoWatchGeneration(t, sessionChanges, 30*time.Millisecond)

		cancel()
		waitForWatchExit(t, errCh)
	})

	t.Run("initial absence then stale create", func(t *testing.T) {
		t.Parallel()

		events := make(chan domain.LCUEvent)
		lcu := watchTestLCU(watchEventsWithNoticesFrom(events))
		var (
			mu      sync.Mutex
			present bool
			state   domain.ChampSelectState
		)
		lcu.snapshotFn = func(context.Context) (domain.ChampSelectState, domain.SnapshotState, error) {
			mu.Lock()
			defer mu.Unlock()
			if !present {
				return domain.ChampSelectState{}, domain.SnapshotAbsent, nil
			}
			return state, domain.SnapshotPresent, nil
		}
		cycles := make(chan WatchCycle, 4)
		req := watchTestRequest(func(cycle WatchCycle) { cycles <- cycle })

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		errCh := make(chan error, 1)
		go func() { errCh <- newWatchTestService(t, lcu).Watch(ctx, req) }()

		sendWatchEvent(t, events, watchSnapshotAbsentEvent())
		sendWatchEvent(t, events, domain.LCUEvent{EventType: "Create", URI: champSelectSessionURI})
		assertNoWatchCycle(t, cycles, 50*time.Millisecond)

		identity := domain.ChampSelectIdentity{GameID: "7"}
		mu.Lock()
		present = true
		state = domain.ChampSelectState{SessionKey: "game:7", Identity: identity}
		mu.Unlock()
		sendWatchEvent(t, events, domain.LCUEvent{EventType: "Create", URI: champSelectSessionURI})
		sendWatchEvent(t, events, watchUpdateEvent(identity, domain.LocalPickLocked, 99))

		cycle := waitForWatchCycle(t, cycles)
		if cycle.Trigger != WatchTriggerEvent {
			t.Fatalf("cycle.Trigger = %q, want event", cycle.Trigger)
		}

		cancel()
		waitForWatchExit(t, errCh)
	})

	t.Run("unknown snapshot establishes baseline", func(t *testing.T) {
		t.Parallel()

		events := make(chan domain.LCUEvent)
		lcu := watchTestLCU(watchEventsWithNoticesFrom(events))
		cycles := make(chan WatchCycle, 2)
		req := watchTestRequest(func(cycle WatchCycle) { cycles <- cycle })

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		errCh := make(chan error, 1)
		go func() { errCh <- newWatchTestService(t, lcu).Watch(ctx, req) }()

		identity := domain.ChampSelectIdentity{GameID: "8"}
		sendWatchEvent(t, events, domain.LCUEvent{EventType: "Snapshot", URI: champSelectSessionURI, Source: domain.LCUEventSourceSnapshot, SnapshotState: domain.SnapshotUnknown})
		sendWatchEvent(t, events, watchSnapshotEvent(identity, domain.LocalPickLocked, 10))
		assertNoWatchCycle(t, cycles, 50*time.Millisecond)

		sendWatchEvent(t, events, watchUpdateEvent(identity, domain.LocalPickUnlocked, 0))
		sendWatchEvent(t, events, watchUpdateEvent(identity, domain.LocalPickLocked, 10))
		assertNoWatchCycle(t, cycles, 50*time.Millisecond)

		cancel()
		waitForWatchExit(t, errCh)
	})

	t.Run("reconnect catches one missed lock", func(t *testing.T) {
		t.Parallel()

		events := make(chan domain.LCUEvent)
		lcu := watchTestLCU(watchEventsWithNoticesFrom(events))
		cycles := make(chan WatchCycle, 2)
		req := watchTestRequest(func(cycle WatchCycle) { cycles <- cycle })

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		errCh := make(chan error, 1)
		go func() { errCh <- newWatchTestService(t, lcu).Watch(ctx, req) }()

		identity := domain.ChampSelectIdentity{GameID: "9"}
		sendWatchEvent(t, events, watchSnapshotEvent(identity, domain.LocalPickUnlocked, 0))
		sendWatchEvent(t, events, watchSnapshotEvent(identity, domain.LocalPickLocked, 55))
		cycle := waitForWatchCycle(t, cycles)
		if cycle.Trigger != WatchTriggerEvent {
			t.Fatalf("cycle.Trigger = %q, want event", cycle.Trigger)
		}
		sendWatchEvent(t, events, watchSnapshotEvent(identity, domain.LocalPickLocked, 55))
		assertNoWatchCycle(t, cycles, 50*time.Millisecond)

		cancel()
		waitForWatchExit(t, errCh)
	})

	t.Run("anonymous session promotion", func(t *testing.T) {
		t.Parallel()

		events := make(chan domain.LCUEvent)
		lcu := watchTestLCU(watchEventsWithNoticesFrom(events))
		cycles := make(chan WatchCycle, 2)
		req := watchTestRequest(func(cycle WatchCycle) { cycles <- cycle })

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		errCh := make(chan error, 1)
		go func() { errCh <- newWatchTestService(t, lcu).Watch(ctx, req) }()

		anonymous := domain.ChampSelectIdentity{Fingerprint: "queue:420:local:1:my:1,:their:6,"}
		promoted := domain.ChampSelectIdentity{GameID: "123", Fingerprint: anonymous.Fingerprint}
		sendWatchEvent(t, events, watchSnapshotEvent(anonymous, domain.LocalPickUnlocked, 0))
		sendWatchEvent(t, events, watchSnapshotEvent(promoted, domain.LocalPickUnlocked, 0))
		assertNoWatchCycle(t, cycles, 50*time.Millisecond)

		sendWatchEvent(t, events, watchUpdateEvent(promoted, domain.LocalPickLocked, 145))
		_ = waitForWatchCycle(t, cycles)

		cancel()
		waitForWatchExit(t, errCh)
	})

	t.Run("confirmed delete then new session", func(t *testing.T) {
		t.Parallel()

		events := make(chan domain.LCUEvent)
		lcu := watchTestLCU(watchEventsWithNoticesFrom(events))
		var (
			mu      sync.Mutex
			present bool
			state   domain.ChampSelectState
		)
		lcu.snapshotFn = func(context.Context) (domain.ChampSelectState, domain.SnapshotState, error) {
			mu.Lock()
			defer mu.Unlock()
			if !present {
				return domain.ChampSelectState{}, domain.SnapshotAbsent, nil
			}
			return state, domain.SnapshotPresent, nil
		}
		sessionChanges := make(chan uint64, 4)
		cycles := make(chan WatchCycle, 2)
		req := watchTestRequest(func(cycle WatchCycle) { cycles <- cycle })
		req.OnSessionChange = func(_ domain.ChampSelectIdentity, generation uint64) {
			sessionChanges <- generation
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		errCh := make(chan error, 1)
		go func() { errCh <- newWatchTestService(t, lcu).Watch(ctx, req) }()

		first := domain.ChampSelectIdentity{GameID: "1"}
		sendWatchEvent(t, events, watchSnapshotEvent(first, domain.LocalPickUnlocked, 0))
		waitForWatchGeneration(t, sessionChanges)
		sendWatchEvent(t, events, domain.LCUEvent{EventType: "Delete", URI: champSelectSessionURI})
		waitForWatchGeneration(t, sessionChanges)

		second := domain.ChampSelectIdentity{GameID: "2"}
		mu.Lock()
		present = true
		state = domain.ChampSelectState{SessionKey: "game:2", Identity: second}
		mu.Unlock()
		sendWatchEvent(t, events, domain.LCUEvent{EventType: "Create", URI: champSelectSessionURI})
		sendWatchEvent(t, events, watchUpdateEvent(second, domain.LocalPickLocked, 22))
		_ = waitForWatchCycle(t, cycles)

		cancel()
		waitForWatchExit(t, errCh)
	})

	t.Run("ambiguous identity does not invent transition", func(t *testing.T) {
		t.Parallel()

		events := make(chan domain.LCUEvent)
		lcu := watchTestLCU(watchEventsWithNoticesFrom(events))
		cycles := make(chan WatchCycle, 2)
		req := watchTestRequest(func(cycle WatchCycle) { cycles <- cycle })

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		errCh := make(chan error, 1)
		go func() { errCh <- newWatchTestService(t, lcu).Watch(ctx, req) }()

		identity := domain.ChampSelectIdentity{GameID: "10"}
		sendWatchEvent(t, events, watchSnapshotEvent(domain.ChampSelectIdentity{}, domain.LocalPickLocked, 10))
		sendWatchEvent(t, events, watchSnapshotEvent(identity, domain.LocalPickLocked, 10))
		assertNoWatchCycle(t, cycles, 50*time.Millisecond)

		cancel()
		waitForWatchExit(t, errCh)
	})
}

func TestWatchIgnoresSelectionChangeBeforePickLock(t *testing.T) {
	t.Parallel()

	events := make(chan domain.LCUEvent)
	lcu := watchTestLCU(watchEventsWithNoticesFrom(events))
	sessionChanges := make(chan uint64, 4)
	cycles := make(chan WatchCycle, 4)
	req := watchTestRequest(func(cycle WatchCycle) { cycles <- cycle })
	req.OnSessionChange = func(_ domain.ChampSelectIdentity, generation uint64) {
		sessionChanges <- generation
	}
	selectionChanges := make(chan uint64, 4)
	req.SelectionChanges = selectionChanges

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- newWatchTestService(t, lcu).Watch(ctx, req) }()

	identity := domain.ChampSelectIdentity{GameID: "77"}
	sendWatchEvent(t, events, watchSnapshotEvent(identity, domain.LocalPickUnlocked, 145))
	waitForWatchGeneration(t, sessionChanges)

	selectionChanges <- 1
	assertNoWatchCycle(t, cycles, 50*time.Millisecond)

	sendWatchEvent(t, events, watchUpdateEvent(identity, domain.LocalPickLocked, 145))
	cycle := waitForWatchCycle(t, cycles)
	if cycle.Trigger != WatchTriggerEvent {
		t.Fatalf("cycle.Trigger = %q, want event", cycle.Trigger)
	}

	cancel()
	waitForWatchExit(t, errCh)
}

func TestWatchReportsWritesFromDiscardedSync(t *testing.T) {
	t.Parallel()

	events := make(chan domain.LCUEvent)
	lcu := watchTestLCU(watchEventsWithNoticesFrom(events))
	var (
		mu      sync.Mutex
		present = true
		state   = domain.ChampSelectState{SessionKey: "game:9", Identity: domain.ChampSelectIdentity{GameID: "9"}}
	)
	lcu.snapshotFn = func(context.Context) (domain.ChampSelectState, domain.SnapshotState, error) {
		mu.Lock()
		defer mu.Unlock()
		if !present {
			return domain.ChampSelectState{}, domain.SnapshotAbsent, nil
		}
		return state, domain.SnapshotPresent, nil
	}

	started := make(chan struct{})
	cycles := make(chan WatchCycle, 4)
	req := watchTestRequest(func(cycle WatchCycle) { cycles <- cycle })
	req.RunSync = func(ctx context.Context, request WatchSyncRequest) (SyncResult, uint64, error) {
		close(started)
		<-ctx.Done()
		return SyncResult{RunePageApplied: true}, request.SelectionRevision, ctx.Err()
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- newWatchTestService(t, lcu).Watch(ctx, req) }()

	sendWatchEvent(t, events, watchSnapshotEvent(state.Identity, domain.LocalPickUnlocked, 0))
	sendWatchEvent(t, events, watchUpdateEvent(state.Identity, domain.LocalPickLocked, 145))
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for sync start")
	}

	mu.Lock()
	present = false
	mu.Unlock()
	sendWatchEvent(t, events, domain.LCUEvent{EventType: "Delete", URI: champSelectSessionURI})

	cycle := waitForWatchCycle(t, cycles)
	if cycle.Result == nil || !cycle.Result.RunePageApplied {
		t.Fatalf("cycle.Result = %+v, want applied rune page", cycle.Result)
	}
	if cycle.Err != nil {
		t.Fatalf("cycle.Err = %v, want nil for a canceled sync that applied writes", cycle.Err)
	}

	cancel()
	waitForWatchExit(t, errCh)
}

func TestWatchProcessesChangesWhileSyncRuns(t *testing.T) {
	t.Parallel()

	events := make(chan domain.LCUEvent)
	lcu := watchTestLCU(watchEventsWithNoticesFrom(events))
	var (
		mu      sync.Mutex
		present = true
		state   = domain.ChampSelectState{SessionKey: "game:5", Identity: domain.ChampSelectIdentity{GameID: "5"}}
	)
	lcu.snapshotFn = func(context.Context) (domain.ChampSelectState, domain.SnapshotState, error) {
		mu.Lock()
		defer mu.Unlock()
		if !present {
			return domain.ChampSelectState{}, domain.SnapshotAbsent, nil
		}
		return state, domain.SnapshotPresent, nil
	}

	firstStarted := make(chan uint64, 4)
	cycles := make(chan WatchCycle, 4)
	req := watchTestRequest(func(cycle WatchCycle) { cycles <- cycle })
	req.Debounce = 10 * time.Millisecond
	req.RunSync = func(ctx context.Context, request WatchSyncRequest) (SyncResult, uint64, error) {
		if request.SelectionRevision == 1 {
			firstStarted <- request.SelectionRevision
			<-ctx.Done()
			return SyncResult{}, request.SelectionRevision, ctx.Err()
		}
		return SyncResult{DetectedChampionID: 145}, request.SelectionRevision, nil
	}
	selectionChanges := make(chan uint64, 4)
	req.SelectionChanges = selectionChanges

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- newWatchTestService(t, lcu).Watch(ctx, req) }()

	sendWatchEvent(t, events, watchSnapshotEvent(state.Identity, domain.LocalPickUnlocked, 0))
	sendWatchEvent(t, events, watchUpdateEvent(state.Identity, domain.LocalPickLocked, 145))

	lockCycle := waitForWatchCycle(t, cycles)
	if lockCycle.Trigger != WatchTriggerEvent {
		t.Fatalf("lock cycle.Trigger = %q, want event", lockCycle.Trigger)
	}

	selectionChanges <- 1
	waitForSelectionStart(t, firstStarted, 1)
	selectionChanges <- 2

	cycle := waitForWatchCycle(t, cycles)
	if cycle.Trigger != WatchTriggerSelection || cycle.EventType != "Selection" {
		t.Fatalf("cycle = %+v, want selection", cycle)
	}
	if cycle.Result == nil || cycle.Result.DetectedChampionID != 145 {
		t.Fatalf("cycle.Result = %+v, want champion 145", cycle.Result)
	}

	mu.Lock()
	present = false
	mu.Unlock()
	sendWatchEvent(t, events, domain.LCUEvent{EventType: "Delete", URI: champSelectSessionURI})

	cancel()
	waitForWatchExit(t, errCh)
	assertNoWatchCycle(t, cycles, 30*time.Millisecond)
}

func newWatchTestService(t *testing.T, lcu *lcuStub) Service {
	t.Helper()

	svc, err := NewService(ServiceDeps{
		Coachless: &coachlessStub{},
		Tokens:    tokenProviderStub{token: "t"},
		LCU:       lcu,
	})
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}
	return svc
}

func watchTestLCU(watcher func(context.Context, chan<- domain.LCUEvent, chan<- domain.LCUWatchNotice) error) *lcuStub {
	return &lcuStub{
		detectedSelection: domain.DetectedSelection{
			ChampionID: 240,
			Position:   domain.Mid,
			QueueID:    420,
		},
		watchEventsWithNoticesFn: watcher,
	}
}

func watchTestRequest(onCycle func(WatchCycle)) WatchRequest {
	return WatchRequest{
		ApplyItems:  true,
		ApplyRunes:  true,
		ApplySpells: true,
		KeepFlash:   true,
		DryRun:      true,
		Debounce:    10 * time.Millisecond,
		OnCycle:     onCycle,
	}
}

func watchEventsWithNoticesFrom(events <-chan domain.LCUEvent) func(context.Context, chan<- domain.LCUEvent, chan<- domain.LCUWatchNotice) error {
	return func(ctx context.Context, out chan<- domain.LCUEvent, _ chan<- domain.LCUWatchNotice) error {
		for {
			select {
			case event := <-events:
				select {
				case out <- event:
				case <-ctx.Done():
					return nil
				}
			case <-ctx.Done():
				return nil
			}
		}
	}
}

func watchSnapshotEvent(identity domain.ChampSelectIdentity, pick domain.LocalPickState, championID int) domain.LCUEvent {
	return domain.LCUEvent{
		EventType:           "Snapshot",
		URI:                 champSelectSessionURI,
		Source:              domain.LCUEventSourceSnapshot,
		SnapshotState:       domain.SnapshotPresent,
		Identity:            identity,
		GameID:              identity.GameID,
		LocalPickState:      pick,
		LocalPickChampionID: championID,
	}
}

func watchSnapshotAbsentEvent() domain.LCUEvent {
	return domain.LCUEvent{
		EventType:     "Snapshot",
		URI:           champSelectSessionURI,
		Source:        domain.LCUEventSourceSnapshot,
		SnapshotState: domain.SnapshotAbsent,
	}
}

func watchUpdateEvent(identity domain.ChampSelectIdentity, pick domain.LocalPickState, championID int) domain.LCUEvent {
	return domain.LCUEvent{
		EventType:           "Update",
		URI:                 champSelectSessionURI,
		Identity:            identity,
		GameID:              identity.GameID,
		LocalPickState:      pick,
		LocalPickChampionID: championID,
	}
}

func sendWatchEvent(t *testing.T, events chan<- domain.LCUEvent, event domain.LCUEvent) {
	t.Helper()

	select {
	case events <- event:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out sending watch event %+v", event)
	}
}

func waitForWatchCycle(t *testing.T, cycles <-chan WatchCycle) WatchCycle {
	t.Helper()

	select {
	case cycle := <-cycles:
		return cycle
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for watch cycle")
		return WatchCycle{}
	}
}

func assertNoWatchCycle(t *testing.T, cycles <-chan WatchCycle, duration time.Duration) {
	t.Helper()

	select {
	case cycle := <-cycles:
		t.Fatalf("unexpected watch cycle: %+v", cycle)
	case <-time.After(duration):
	}
}

func waitForWatchExit(t *testing.T, errCh <-chan error) {
	t.Helper()

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Watch() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for watch exit")
	}
}

func waitForWatchGeneration(t *testing.T, generations <-chan uint64) uint64 {
	t.Helper()

	select {
	case generation := <-generations:
		return generation
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for session change")
		return 0
	}
}

func assertNoWatchGeneration(t *testing.T, generations <-chan uint64, duration time.Duration) {
	t.Helper()

	select {
	case generation := <-generations:
		t.Fatalf("unexpected session change generation %d", generation)
	case <-time.After(duration):
	}
}

func waitForSelectionStart(t *testing.T, started <-chan uint64, revision uint64) {
	t.Helper()

	select {
	case got := <-started:
		if got != revision {
			t.Fatalf("started revision = %d, want %d", got, revision)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for selection sync")
	}
}
