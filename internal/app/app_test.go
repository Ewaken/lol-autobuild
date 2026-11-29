package app

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/controlado/lol-autobuild/internal/autobuild"
	"github.com/controlado/lol-autobuild/internal/autobuild/domain"
)

const testTimeout = 2 * time.Second

type testAppOptions struct {
	cfg            RuntimeConfig
	serviceFactory ServiceFactory
	lcuStatus      LCUStatusProvider
	champSelect    ChampSelectProvider
	coachlessAuth  CoachlessAuthSession
	updateChecker  UpdateChecker
	configStore    ConfigStore
	messageFromErr MessageMapper
}

func newTestApp(t *testing.T, opts testAppOptions) *App {
	t.Helper()

	if reflect.DeepEqual(opts.cfg, RuntimeConfig{}) {
		opts.cfg = testConfig()
	}
	if opts.serviceFactory == nil {
		opts.serviceFactory = func(RuntimeConfig) (autobuild.Service, error) {
			return newStubService(), nil
		}
	}
	if opts.lcuStatus == nil {
		opts.lcuStatus = func(context.Context, RuntimeConfig) LCUStatus {
			return LCUStatus{State: LCUConnectionStateOff, Message: NewMessageDescriptor("", "LCU is off")}
		}
	}
	if opts.updateChecker == nil {
		opts.updateChecker = &stubUpdateChecker{currentVersion: "0.1.0"}
	}
	if opts.configStore == nil {
		opts.configStore = &recordingConfigStore{}
	}

	app, err := New(Options{
		ServiceFactory:   opts.serviceFactory,
		LCUStatus:        opts.lcuStatus,
		ChampSelect:      opts.champSelect,
		CoachlessAuth:    opts.coachlessAuth,
		UpdateChecker:    opts.updateChecker,
		ConfigStore:      opts.configStore,
		RuntimeConfig:    opts.cfg,
		MessageFromError: opts.messageFromErr,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	return app
}

type stubUpdateChecker struct {
	mu             sync.Mutex
	currentVersion string
	checkFn        func(context.Context) (UpdateCheckResult, error)
	calls          int
}

func (s *stubUpdateChecker) CurrentVersion() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.currentVersion
}

func (s *stubUpdateChecker) Check(ctx context.Context) (UpdateCheckResult, error) {
	s.mu.Lock()
	s.calls++
	fn := s.checkFn
	currentVersion := s.currentVersion
	s.mu.Unlock()

	if fn != nil {
		return fn(ctx)
	}

	return UpdateCheckResult{CurrentVersion: currentVersion, LatestVersion: currentVersion}, nil
}

func (s *stubUpdateChecker) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.calls
}

type recordingConfigStore struct {
	mu       sync.Mutex
	saveErr  error
	savedCfg []RuntimeConfig
}

func (s *recordingConfigStore) Save(newCfg RuntimeConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.savedCfg = append(s.savedCfg, cloneRuntimeConfig(newCfg))
	return s.saveErr
}

func (s *recordingConfigStore) saveCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.savedCfg)
}

func (s *recordingConfigStore) lastSaved() RuntimeConfig {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.savedCfg) == 0 {
		return RuntimeConfig{}
	}

	return cloneRuntimeConfig(s.savedCfg[len(s.savedCfg)-1])
}

type syncCall struct {
	ctx context.Context
	req autobuild.SyncRequest
}

type watchCall struct {
	ctx context.Context
	req autobuild.WatchRequest
}

type stubService struct {
	mu sync.Mutex

	syncFn  func(context.Context, autobuild.SyncRequest) (autobuild.SyncResult, error)
	watchFn func(context.Context, autobuild.WatchRequest) error

	syncCalls  []syncCall
	watchCalls []watchCall

	syncCalled  chan syncCall
	watchCalled chan watchCall
}

type stubCoachlessAuth struct {
	mu sync.Mutex

	status CoachlessAuthState
	err    error

	loginCalls  int
	logoutCalls int
}

func (s *stubCoachlessAuth) Status(context.Context) CoachlessAuthState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneCoachlessAuthState(s.status)
}

func (s *stubCoachlessAuth) Login(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loginCalls++
	return s.err
}

func (s *stubCoachlessAuth) Logout(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logoutCalls++
	return s.err
}

func newStubService() *stubService {
	return &stubService{
		syncCalled:  make(chan syncCall, 8),
		watchCalled: make(chan watchCall, 8),
	}
}

func (s *stubService) Sync(ctx context.Context, req autobuild.SyncRequest) (autobuild.SyncResult, error) {
	call := syncCall{ctx: ctx, req: req}

	s.mu.Lock()
	s.syncCalls = append(s.syncCalls, call)
	fn := s.syncFn
	ch := s.syncCalled
	s.mu.Unlock()

	if ch != nil {
		select {
		case ch <- call:
		default:
		}
	}

	if fn != nil {
		return fn(ctx, req)
	}

	return autobuild.SyncResult{}, nil
}

func (s *stubService) Watch(ctx context.Context, req autobuild.WatchRequest) error {
	call := watchCall{ctx: ctx, req: req}

	s.mu.Lock()
	s.watchCalls = append(s.watchCalls, call)
	fn := s.watchFn
	ch := s.watchCalled
	s.mu.Unlock()

	if ch != nil {
		select {
		case ch <- call:
		default:
		}
	}

	if fn != nil {
		return fn(ctx, req)
	}

	return nil
}

func (s *stubService) EnsureCoachlessAuth(ctx context.Context) error {
	return nil
}

func (s *stubService) syncCallCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.syncCalls)
}

func (s *stubService) watchCallCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.watchCalls)
}

func TestStateReturnsSnapshotAndCopy(t *testing.T) {
	cfg := testConfig()
	cfg.Settings.Patch = "14.8"
	cfg.Settings.ApplyRunes = false
	cfg.Settings.DryRun = false
	cfg.Settings.LCUEnabled = true
	cfg.Settings.Regions = []int{autobuild.CoachlessRegionBR, autobuild.CoachlessRegionNA}

	wantStatus := LCUStatus{
		State:  LCUConnectionStateConnected,
		Source: "status-check",
	}

	statusCalls := 0
	app := newTestApp(t, testAppOptions{
		cfg: cfg,
		lcuStatus: func(_ context.Context, got RuntimeConfig) LCUStatus {
			statusCalls++
			if !runtimeConfigEqual(got, cfg) {
				t.Fatalf("status checker received config %+v, want %+v", got, cfg)
			}
			return wantStatus
		},
	})

	lastSyncAt := time.Date(2026, time.April, 25, 12, 30, 0, 0, time.UTC)
	wantLastSync := &autobuild.SyncResult{
		DetectedChampionID:   238,
		DetectedChampionName: "Zed",
		DetectedPosition:     "mid",
		DetectedQueueID:      420,
		ItemSetApplied:       true,
		RunePageApplied:      true,
		SpellsApplied:        false,
		Warnings:             []string{"low sample"},
	}

	app.syncRunning = true
	app.watcherRunning = true
	app.lastError = NewMessageDescriptor("test.error", "previous error")
	app.lastSync = syncSummaryFromResult(*wantLastSync)
	app.lastSyncAt = lastSyncAt
	app.updateState = UpdateState{
		Status:         UpdateStatusAvailable,
		CurrentVersion: "0.1.0",
		LatestVersion:  "v0.2.0",
		DownloadURL:    "https://example.test/latest",
		CheckedAt:      &lastSyncAt,
		Message:        NewMessageDescriptor("", "Download v0.2.0."),
	}

	state := app.State(context.Background())
	if statusCalls != 1 {
		t.Fatalf("status checker calls = %d, want 1", statusCalls)
	}

	if !settingsEqual(state.Settings, cfg.Settings) {
		t.Fatalf("state.Settings = %+v, want %+v", state.Settings, cfg.Settings)
	}
	if len(state.CoachlessRegions) != len(autobuild.CoachlessRegionIDs()) || state.CoachlessRegions[0].ID != autobuild.CoachlessRegionBR {
		t.Fatalf("state.CoachlessRegions = %+v", state.CoachlessRegions)
	}
	if state.LCU != wantStatus {
		t.Fatalf("state.LCU = %+v, want %+v", state.LCU, wantStatus)
	}
	if !state.Watcher.Running {
		t.Fatal("expected watcher to be running")
	}
	if state.Update.Status != UpdateStatusAvailable {
		t.Fatalf("state.Update.Status = %q, want %q", state.Update.Status, UpdateStatusAvailable)
	}
	if state.Update.CheckedAt == nil || !state.Update.CheckedAt.Equal(lastSyncAt) {
		t.Fatalf("state.Update.CheckedAt = %v, want %v", state.Update.CheckedAt, lastSyncAt)
	}
	if state.Update.CheckedAt == app.updateState.CheckedAt {
		t.Fatal("state.Update.CheckedAt should be a copy")
	}
	if !state.SyncRunning {
		t.Fatal("expected sync to be running")
	}
	assertMessageDescriptor(t, state.LastError, "test.error", "previous error")
	assertSyncResultEqual(t, state.LastSync, wantLastSync)
	if state.LastSync == app.lastSync {
		t.Fatal("state.LastSync should be a copy")
	}
	if state.LastSyncAt == nil || !state.LastSyncAt.Equal(lastSyncAt) {
		t.Fatalf("state.LastSyncAt = %v, want %v", state.LastSyncAt, lastSyncAt)
	}

	state.LastSync.Warnings[0].Fallback = "mutated"
	state.LastSync.Warnings = append(state.LastSync.Warnings, MessageDescriptor{Fallback: "extra"})
	state.LastError.Fallback = "mutated"
	state.Update.Message.Fallback = "mutated"
	state.Settings.Regions[0] = autobuild.CoachlessRegionKR
	*state.LastSyncAt = state.LastSyncAt.Add(5 * time.Minute)
	*state.Update.CheckedAt = state.Update.CheckedAt.Add(5 * time.Minute)

	next := app.State(context.Background())
	if !settingsEqual(next.Settings, cfg.Settings) {
		t.Fatalf("next.Settings = %+v, want %+v", next.Settings, cfg.Settings)
	}
	assertMessageDescriptor(t, next.LastError, "test.error", "previous error")
	assertMessageDescriptor(t, next.Update.Message, "", "Download v0.2.0.")
	assertSyncResultEqual(t, next.LastSync, wantLastSync)
	if next.LastSyncAt == nil || !next.LastSyncAt.Equal(lastSyncAt) {
		t.Fatalf("next.LastSyncAt = %v, want %v", next.LastSyncAt, lastSyncAt)
	}
	if next.Update.CheckedAt == nil || !next.Update.CheckedAt.Equal(lastSyncAt) {
		t.Fatalf("next.Update.CheckedAt = %v, want %v", next.Update.CheckedAt, lastSyncAt)
	}
}

func TestStateCopiesCoachlessAuthState(t *testing.T) {
	expiresAt := time.Date(2026, time.May, 4, 12, 0, 0, 0, time.UTC)
	authSession := &stubCoachlessAuth{status: CoachlessAuthState{
		Status:    CoachlessAuthStatusStored,
		Plan:      CoachlessAuthPlanPremium,
		ExpiresAt: &expiresAt,
		Message:   NewMessageDescriptor("", "stored"),
	}}
	app := newTestApp(t, testAppOptions{coachlessAuth: authSession})

	state := app.State(context.Background())
	if state.CoachlessAuth.Status != CoachlessAuthStatusStored || state.CoachlessAuth.Plan != CoachlessAuthPlanPremium {
		t.Fatalf("CoachlessAuth = %+v", state.CoachlessAuth)
	}
	if state.CoachlessAuth.ExpiresAt == nil || !state.CoachlessAuth.ExpiresAt.Equal(expiresAt) {
		t.Fatalf("CoachlessAuth.ExpiresAt = %v, want %v", state.CoachlessAuth.ExpiresAt, expiresAt)
	}
	assertMessageDescriptor(t, state.CoachlessAuth.Message, "", "stored")

	*state.CoachlessAuth.ExpiresAt = state.CoachlessAuth.ExpiresAt.Add(time.Hour)
	state.CoachlessAuth.Message.Fallback = "mutated"
	next := app.State(context.Background())
	if next.CoachlessAuth.ExpiresAt == nil || !next.CoachlessAuth.ExpiresAt.Equal(expiresAt) {
		t.Fatalf("next CoachlessAuth.ExpiresAt = %v, want %v", next.CoachlessAuth.ExpiresAt, expiresAt)
	}
	assertMessageDescriptor(t, next.CoachlessAuth.Message, "", "stored")
}

func TestStateBoundsLCUStatusRefresh(t *testing.T) {
	app := newTestApp(t, testAppOptions{
		lcuStatus: func(ctx context.Context, _ RuntimeConfig) LCUStatus {
			<-ctx.Done()
			return LCUStatus{State: LCUConnectionStateNotConnected, Message: NewMessageDescriptor("", ctx.Err().Error())}
		},
	})

	start := time.Now()
	state := app.State(context.Background())
	elapsed := time.Since(start)

	if elapsed > lcuStateRefreshTimeout+500*time.Millisecond {
		t.Fatalf("State() took %v, want bounded by LCU state refresh timeout", elapsed)
	}
	if state.LCU.State != LCUConnectionStateNotConnected {
		t.Fatalf("LCU state = %q, want not_connected", state.LCU.State)
	}
	assertMessageDescriptor(t, state.LCU.Message, "", context.DeadlineExceeded.Error())
}

func TestStateReadsChampSelectAndSelectionStaysInMemory(t *testing.T) {
	cfg := testConfig()
	cfg.Settings.LCUEnabled = true
	store := &recordingConfigStore{}

	champSelectState := domain.ChampSelectState{
		SessionKey: "game:1",
		EnemyChampions: []domain.ChampionRef{
			{ID: 10, Name: "Kayle"},
			{ID: 20, Name: "Nunu & Willump"},
			{ID: 30, Name: "Ashe"},
		},
	}
	app := newTestApp(t, testAppOptions{
		cfg:         cfg,
		configStore: store,
		champSelect: func(context.Context, RuntimeConfig) (domain.ChampSelectState, error) {
			return champSelectState, nil
		},
	})

	state := app.State(context.Background())
	if !slices.Equal(state.ChampSelect.EnemyChampions, []ChampionRef{
		{ID: 10, Name: "Kayle"},
		{ID: 20, Name: "Nunu & Willump"},
		{ID: 30, Name: "Ashe"},
	}) {
		t.Fatalf("enemy champions = %+v", state.ChampSelect.EnemyChampions)
	}
	if len(state.ChampSelect.SelectedEnemyChampionIDs) != 0 {
		t.Fatalf("selected ids = %+v, want empty", state.ChampSelect.SelectedEnemyChampionIDs)
	}

	selection, message := app.SetEnemyChampionSelection(context.Background(), []int{20})
	if !message.Empty() {
		t.Fatalf("SetEnemyChampionSelection() message = %q, want empty", message.Text)
	}
	if !slices.Equal(selection.SelectedEnemyChampionIDs, []int{20}) {
		t.Fatalf("selected ids = %+v, want [20]", selection.SelectedEnemyChampionIDs)
	}
	if store.saveCount() != 0 {
		t.Fatalf("config saves = %d, want 0", store.saveCount())
	}

	selection, message = app.SetEnemyChampionSelection(context.Background(), []int{})
	if !message.Empty() {
		t.Fatalf("deselect message = %q, want empty", message.Text)
	}
	if len(selection.SelectedEnemyChampionIDs) != 0 {
		t.Fatalf("selected ids after deselect = %+v, want empty", selection.SelectedEnemyChampionIDs)
	}

	champSelectState = domain.ChampSelectState{
		SessionKey:     "game:2",
		EnemyChampions: []domain.ChampionRef{{ID: 20, Name: "Nunu & Willump"}},
	}
	state = app.State(context.Background())
	if len(state.ChampSelect.SelectedEnemyChampionIDs) != 0 {
		t.Fatalf("selected ids after new session = %+v, want empty", state.ChampSelect.SelectedEnemyChampionIDs)
	}
}

func TestEnemySelectionValidation(t *testing.T) {
	t.Parallel()

	cfg := testConfig()
	cfg.Settings.LCUEnabled = true
	champSelectState := domain.ChampSelectState{
		SessionKey:     "game:1",
		EnemyChampions: []domain.ChampionRef{{ID: 10, Name: "Kayle"}, {ID: 20, Name: "Nunu & Willump"}},
	}
	app := newTestApp(t, testAppOptions{
		cfg: cfg,
		champSelect: func(context.Context, RuntimeConfig) (domain.ChampSelectState, error) {
			return champSelectState, nil
		},
	})
	_ = app.State(context.Background())

	if _, message := app.SetEnemyChampionSelection(context.Background(), []int{20}); !message.Empty() {
		t.Fatalf("valid selection message = %q, want empty", message.Text)
	}

	tests := []struct {
		name string
		ids  []int
	}{
		{name: "two champions", ids: []int{10, 20}},
		{name: "zero id", ids: []int{0}},
		{name: "negative id", ids: []int{-1}},
		{name: "not in roster", ids: []int{222}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state, message := app.SetEnemyChampionSelection(context.Background(), tt.ids)
			if message.Code != MessageCodeEnemySelectionInvalid {
				t.Fatalf("message = %+v, want %q", message, MessageCodeEnemySelectionInvalid)
			}
			if !slices.Equal(state.SelectedEnemyChampionIDs, []int{20}) {
				t.Fatalf("selected ids = %+v, want previous [20]", state.SelectedEnemyChampionIDs)
			}
		})
	}

	state, message := app.SetEnemyChampionSelection(context.Background(), []int{10})
	if !message.Empty() || !slices.Equal(state.SelectedEnemyChampionIDs, []int{10}) {
		t.Fatalf("replacement = %+v / %+v, want [10]", state.SelectedEnemyChampionIDs, message)
	}
}

func TestEnemySelectionRequiresVerifiableRoster(t *testing.T) {
	t.Parallel()

	cfg := testConfig()
	cfg.Settings.LCUEnabled = true
	app := newTestApp(t, testAppOptions{
		cfg: cfg,
		champSelect: func(context.Context, RuntimeConfig) (domain.ChampSelectState, error) {
			return domain.ChampSelectState{}, errors.New("champ select unavailable")
		},
	})

	state, message := app.SetEnemyChampionSelection(context.Background(), []int{20})
	if message.Code != MessageCodeEnemySelectionInvalid {
		t.Fatalf("message = %+v, want %q", message, MessageCodeEnemySelectionInvalid)
	}
	if len(state.SelectedEnemyChampionIDs) != 0 {
		t.Fatalf("selected ids = %+v, want empty", state.SelectedEnemyChampionIDs)
	}
}

func TestRunSyncUsesSelectedEnemyChampionIDs(t *testing.T) {
	cfg := testConfig()
	cfg.Settings.LCUEnabled = true

	champSelectState := domain.ChampSelectState{
		SessionKey: "game:1",
		EnemyChampions: []domain.ChampionRef{
			{ID: 10, Name: "Kayle"},
			{ID: 20, Name: "Nunu & Willump"},
		},
	}
	svc := newStubService()
	app := newTestApp(t, testAppOptions{
		cfg: cfg,
		champSelect: func(context.Context, RuntimeConfig) (domain.ChampSelectState, error) {
			return champSelectState, nil
		},
		serviceFactory: func(RuntimeConfig) (autobuild.Service, error) {
			return svc, nil
		},
	})

	app.SetEnemyChampionSelection(context.Background(), []int{20})
	if _, message := app.RunSync(context.Background()); !message.Empty() {
		t.Fatalf("RunSync() message = %q, want empty", message.Text)
	}

	call := waitForSyncCall(t, svc)
	if !slices.Equal(call.req.MatchupChampionIDs, []int{20}) {
		t.Fatalf("MatchupChampionIDs = %+v, want [20]", call.req.MatchupChampionIDs)
	}
}

func TestRunSyncKeepsSelectedEnemyChampionIDsWhenRefreshFails(t *testing.T) {
	cfg := testConfig()
	cfg.Settings.LCUEnabled = true

	champSelectState := domain.ChampSelectState{
		SessionKey: "game:1",
		EnemyChampions: []domain.ChampionRef{
			{ID: 10, Name: "Kayle"},
			{ID: 20, Name: "Nunu & Willump"},
		},
	}
	var champSelectErr error
	svc := newStubService()
	app := newTestApp(t, testAppOptions{
		cfg: cfg,
		champSelect: func(context.Context, RuntimeConfig) (domain.ChampSelectState, error) {
			if champSelectErr != nil {
				return domain.ChampSelectState{}, champSelectErr
			}
			return champSelectState, nil
		},
		serviceFactory: func(RuntimeConfig) (autobuild.Service, error) {
			return svc, nil
		},
	})

	app.SetEnemyChampionSelection(context.Background(), []int{20})
	champSelectErr = errors.New("champ select refresh failed")
	state := app.State(context.Background())
	if len(state.ChampSelect.EnemyChampions) != 0 {
		t.Fatalf("enemy champions after failed state refresh = %+v, want empty", state.ChampSelect.EnemyChampions)
	}

	if _, message := app.RunSync(context.Background()); !message.Empty() {
		t.Fatalf("RunSync() message = %q, want empty", message.Text)
	}

	call := waitForSyncCall(t, svc)
	if !slices.Equal(call.req.MatchupChampionIDs, []int{20}) {
		t.Fatalf("MatchupChampionIDs = %+v, want [20]", call.req.MatchupChampionIDs)
	}
}

func TestSetEnemyChampionSelectionKeepsCachedRosterWhenRefreshFails(t *testing.T) {
	cfg := testConfig()
	cfg.Settings.LCUEnabled = true

	champSelectState := domain.ChampSelectState{
		SessionKey: "game:1",
		EnemyChampions: []domain.ChampionRef{
			{ID: 10, Name: "Kayle"},
			{ID: 20, Name: "Nunu & Willump"},
		},
	}
	var champSelectErr error
	app := newTestApp(t, testAppOptions{
		cfg: cfg,
		champSelect: func(context.Context, RuntimeConfig) (domain.ChampSelectState, error) {
			if champSelectErr != nil {
				return domain.ChampSelectState{}, champSelectErr
			}
			return champSelectState, nil
		},
	})

	state := app.State(context.Background())
	if len(state.ChampSelect.EnemyChampions) != 2 {
		t.Fatalf("enemy champions = %+v, want cached roster", state.ChampSelect.EnemyChampions)
	}

	champSelectErr = errors.New("champ select refresh failed")
	selection, message := app.SetEnemyChampionSelection(context.Background(), []int{20})
	if !message.Empty() {
		t.Fatalf("SetEnemyChampionSelection() message = %+v, want empty", message)
	}
	if !slices.Equal(selection.SelectedEnemyChampionIDs, []int{20}) {
		t.Fatalf("selected ids = %+v, want [20]", selection.SelectedEnemyChampionIDs)
	}
}

func TestWatcherKeepsSelectedEnemyChampionIDsWhenRefreshFails(t *testing.T) {
	cfg := testConfig()
	cfg.Settings.LCUEnabled = true

	champSelectState := domain.ChampSelectState{
		SessionKey:     "game:1",
		EnemyChampions: []domain.ChampionRef{{ID: 20, Name: "Nunu & Willump"}},
	}
	var champSelectErr error
	svc := newStubService()
	watchStopped := make(chan struct{})
	svc.watchFn = func(ctx context.Context, req autobuild.WatchRequest) error {
		<-ctx.Done()
		close(watchStopped)
		return nil
	}

	app := newTestApp(t, testAppOptions{
		cfg: cfg,
		champSelect: func(context.Context, RuntimeConfig) (domain.ChampSelectState, error) {
			if champSelectErr != nil {
				return domain.ChampSelectState{}, champSelectErr
			}
			return champSelectState, nil
		},
		serviceFactory: func(RuntimeConfig) (autobuild.Service, error) {
			return svc, nil
		},
	})

	app.SetEnemyChampionSelection(context.Background(), []int{20})
	state, message := app.StartWatcher(context.Background())
	if !message.Empty() {
		t.Fatalf("StartWatcher() message = %q, want empty", message.Text)
	}
	if !state.Watcher.Running {
		t.Fatal("expected watcher to be running")
	}

	call := waitForWatchCall(t, svc)
	champSelectErr = errors.New("champ select refresh failed")
	if got := call.req.SelectedMatchupChampionIDs(); !slices.Equal(got, []int{20}) {
		t.Fatalf("SelectedMatchupChampionIDs() = %+v, want [20]", got)
	}

	app.StopWatcher(context.Background())
	waitForSignal(t, watchStopped, "watch stop")
}

func TestRunSyncDropsSelectedEnemyChampionIDsWhenLCUDisabled(t *testing.T) {
	cfg := testConfig()
	cfg.Settings.LCUEnabled = true

	champSelectState := domain.ChampSelectState{
		SessionKey:     "game:1",
		EnemyChampions: []domain.ChampionRef{{ID: 20, Name: "Nunu & Willump"}},
	}
	svc := newStubService()
	app := newTestApp(t, testAppOptions{
		cfg: cfg,
		champSelect: func(context.Context, RuntimeConfig) (domain.ChampSelectState, error) {
			return champSelectState, nil
		},
		serviceFactory: func(RuntimeConfig) (autobuild.Service, error) {
			return svc, nil
		},
	})

	app.SetEnemyChampionSelection(context.Background(), []int{20})
	settings := cfg.Settings
	settings.LCUEnabled = false
	if _, message := app.SaveSettings(context.Background(), settings); !message.Empty() {
		t.Fatalf("SaveSettings() message = %q, want empty", message.Text)
	}
	if _, message := app.RunSync(context.Background()); !message.Empty() {
		t.Fatalf("RunSync() message = %q, want empty", message.Text)
	}

	call := waitForSyncCall(t, svc)
	if len(call.req.MatchupChampionIDs) != 0 {
		t.Fatalf("MatchupChampionIDs = %+v, want empty", call.req.MatchupChampionIDs)
	}
}

func TestSyncSummaryMapsKnownWarningsToMessageDescriptors(t *testing.T) {
	fallback := autobuild.MatchupFallbackWarning + ": no stats"
	summary := syncSummaryFromResult(autobuild.SyncResult{
		Warnings: []string{
			autobuild.RunePageLimitReachedWarning,
			fallback,
			"low sample",
		},
	})

	wantWarnings := []MessageDescriptor{
		{Key: MessageCodeSyncRunePageLimitReached, Fallback: autobuild.RunePageLimitReachedWarning},
		{Key: MessageCodeSyncMatchupFallback, Fallback: fallback},
		{Fallback: "low sample"},
	}
	if !slices.Equal(summary.Warnings, wantWarnings) {
		t.Fatalf("warnings = %+v, want %+v", summary.Warnings, wantWarnings)
	}
}

func TestCoachlessAuthActionsUseSessionWithoutSavingConfig(t *testing.T) {
	store := &recordingConfigStore{}
	authSession := &stubCoachlessAuth{
		status: CoachlessAuthState{Status: CoachlessAuthStatusStored, Plan: CoachlessAuthPlanUnknown},
	}
	app := newTestApp(t, testAppOptions{configStore: store, coachlessAuth: authSession})
	app.lastError = NewMessageDescriptor("", "old error")

	state, message := app.LoginCoachlessAuth(context.Background())
	if !message.Empty() {
		t.Fatalf("LoginCoachlessAuth() message = %+v, want empty", message)
	}
	if state.CoachlessAuth.Status != CoachlessAuthStatusStored {
		t.Fatalf("state.CoachlessAuth = %+v", state.CoachlessAuth)
	}

	state, message = app.LogoutCoachlessAuth(context.Background())
	if !message.Empty() {
		t.Fatalf("LogoutCoachlessAuth() message = %+v, want empty", message)
	}

	if authSession.loginCalls != 1 || authSession.logoutCalls != 1 {
		t.Fatalf("auth calls = login:%d logout:%d", authSession.loginCalls, authSession.logoutCalls)
	}
	if store.saveCount() != 0 {
		t.Fatalf("config saves = %d, want 0", store.saveCount())
	}
	if state.LastError != nil {
		t.Fatalf("LastError = %+v, want nil", state.LastError)
	}
}

func TestCoachlessAuthActionErrorRecordsLastError(t *testing.T) {
	authSession := &stubCoachlessAuth{err: errors.New("auth failed")}
	app := newTestApp(t, testAppOptions{coachlessAuth: authSession})

	state, message := app.LoginCoachlessAuth(context.Background())
	if message.Text != "auth failed" {
		t.Fatalf("LoginCoachlessAuth() message = %+v", message)
	}
	if !reflect.DeepEqual(state, ViewState{}) {
		t.Fatalf("LoginCoachlessAuth() state = %+v, want zero", state)
	}

	current := app.State(context.Background())
	assertMessageDescriptor(t, current.LastError, "", "auth failed")
}

func TestSaveSettingsPersistsTrimmedSettings(t *testing.T) {
	cfg := testConfig()
	cfg.Settings.LCUEnabled = false

	store := &recordingConfigStore{}
	factoryCalls := 0
	app := newTestApp(t, testAppOptions{
		cfg:         cfg,
		configStore: store,
		serviceFactory: func(RuntimeConfig) (autobuild.Service, error) {
			factoryCalls++
			return newStubService(), nil
		},
		lcuStatus: func(_ context.Context, got RuntimeConfig) LCUStatus {
			if got.Settings.LCUEnabled {
				return LCUStatus{State: LCUConnectionStateConnected, Source: "settings"}
			}
			return LCUStatus{State: LCUConnectionStateOff, Message: NewMessageDescriptor("", "LCU is off")}
		},
	})

	app.lastError = NewMessageDescriptor("", "stale error")

	settings := Settings{
		Patch:              " 14.9 ",
		PatchAdditionsMode: " " + autobuild.PatchAdditionsModeManual + " ",
		PatchAdditions:     autobuild.PatchAdditionsMax,
		LeagueTierPreset:   " " + autobuild.LeagueTierPresetMasterPlus + " ",
		Regions:            []int{autobuild.CoachlessRegionNA, autobuild.CoachlessRegionBR, autobuild.CoachlessRegionNA},
		ApplyItems:         false,
		ApplyRunes:         true,
		ApplySpells:        false,
		KeepFlash:          false,
		DryRun:             false,
		LCUEnabled:         true,
	}

	state, message := app.SaveSettings(context.Background(), settings)
	if !message.Empty() {
		t.Fatalf("SaveSettings() message = %q, want empty", message.Text)
	}
	if factoryCalls != 0 {
		t.Fatalf("serviceFactory calls = %d, want 0", factoryCalls)
	}
	if store.saveCount() != 1 {
		t.Fatalf("Save() calls = %d, want 1", store.saveCount())
	}

	wantCfg := cfg
	wantCfg.Settings = normalizeSettings(settings)

	if got := store.lastSaved(); !runtimeConfigEqual(got, wantCfg) {
		t.Fatalf("saved config = %+v, want %+v", got, wantCfg)
	}
	if !settingsEqual(state.Settings, wantCfg.Settings) {
		t.Fatalf("state.Settings = %+v, want %+v", state.Settings, wantCfg.Settings)
	}
	if state.LastError != nil {
		t.Fatalf("state.LastError = %+v, want nil", state.LastError)
	}
	if state.LCU.State != LCUConnectionStateConnected {
		t.Fatalf("state.LCU.State = %q, want %q", state.LCU.State, LCUConnectionStateConnected)
	}
}

func TestSaveSettingsReturnsErrorWithoutMutatingConfig(t *testing.T) {
	cfg := testConfig()
	store := &recordingConfigStore{saveErr: errors.New("save failed")}

	factoryCalls := 0
	cancelCalled := false
	app := newTestApp(t, testAppOptions{
		cfg:         cfg,
		configStore: store,
		serviceFactory: func(RuntimeConfig) (autobuild.Service, error) {
			factoryCalls++
			return newStubService(), nil
		},
	})

	app.watcherRunning = true
	app.cancelWatcher = func() { cancelCalled = true }
	app.lastError = NewMessageDescriptor("", "previous error")

	state, message := app.SaveSettings(context.Background(), Settings{
		Patch:       " 15.1 ",
		ApplyItems:  false,
		ApplyRunes:  false,
		ApplySpells: false,
		KeepFlash:   false,
		DryRun:      false,
		LCUEnabled:  true,
	})

	if message.Text != "save failed" {
		t.Fatalf("SaveSettings() message = %q, want %q", message.Text, "save failed")
	}
	if !reflect.DeepEqual(state, ViewState{}) {
		t.Fatalf("SaveSettings() state = %+v, want zero value", state)
	}
	if factoryCalls != 0 {
		t.Fatalf("serviceFactory calls = %d, want 0", factoryCalls)
	}
	if cancelCalled {
		t.Fatal("watcher cancel should not be called on save failure")
	}

	current := app.State(context.Background())
	if !settingsEqual(current.Settings, cfg.Settings) {
		t.Fatalf("current.Settings = %+v, want %+v", current.Settings, cfg.Settings)
	}
	if !current.Watcher.Running {
		t.Fatal("expected watcher to remain running after save failure")
	}
	assertMessageDescriptor(t, current.LastError, "", "previous error")
}

func TestSaveSettingsMarksRunningWatcherConfigStaleWithoutRestart(t *testing.T) {
	cfg := testConfig()
	cfg.Settings.Patch = "14.10"

	store := &recordingConfigStore{}
	firstSvc := newStubService()
	firstStopped := make(chan struct{})

	firstSvc.watchFn = func(ctx context.Context, req autobuild.WatchRequest) error {
		<-ctx.Done()
		close(firstStopped)
		return nil
	}

	var (
		factoryMu   sync.Mutex
		factoryCfgs []RuntimeConfig
	)
	app := newTestApp(t, testAppOptions{
		cfg:         cfg,
		configStore: store,
		serviceFactory: func(got RuntimeConfig) (autobuild.Service, error) {
			factoryMu.Lock()
			defer factoryMu.Unlock()
			factoryCfgs = append(factoryCfgs, got)
			return firstSvc, nil
		},
	})

	startState, message := app.StartWatcher(context.Background())
	if !message.Empty() {
		t.Fatalf("StartWatcher() message = %q, want empty", message.Text)
	}
	if !startState.Watcher.Running {
		t.Fatal("expected watcher to be running after first start")
	}
	if startState.Watcher.ConfigStale {
		t.Fatal("expected watcher config to start fresh")
	}

	firstCall := waitForWatchCall(t, firstSvc)
	assertWatchRequestMatchesConfig(t, firstCall.req, cfg)

	newSettings := Settings{
		Patch:              " 15.2 ",
		PatchAdditionsMode: autobuild.PatchAdditionsModeManual,
		PatchAdditions:     1,
		LeagueTierPreset:   autobuild.LeagueTierPresetPlatinumPlus,
		Regions:            []int{autobuild.CoachlessRegionKR},
		ApplyItems:         false,
		ApplyRunes:         true,
		ApplySpells:        false,
		KeepFlash:          false,
		DryRun:             false,
		LCUEnabled:         true,
	}

	wantCfg := cfg
	wantCfg.Settings = normalizeSettings(newSettings)

	state, message := app.SaveSettings(context.Background(), newSettings)
	if !message.Empty() {
		t.Fatalf("SaveSettings() message = %q, want empty", message.Text)
	}

	if store.saveCount() != 1 {
		t.Fatalf("Save() calls = %d, want 1", store.saveCount())
	}
	if got := store.lastSaved(); !runtimeConfigEqual(got, wantCfg) {
		t.Fatalf("saved config = %+v, want %+v", got, wantCfg)
	}

	factoryMu.Lock()
	gotFactoryCfgs := slices.Clone(factoryCfgs)
	factoryMu.Unlock()

	if len(gotFactoryCfgs) != 1 {
		t.Fatalf("factory configs recorded = %d, want 1", len(gotFactoryCfgs))
	}
	if !runtimeConfigEqual(gotFactoryCfgs[0], cfg) {
		t.Fatalf("first factory config = %+v, want %+v", gotFactoryCfgs[0], cfg)
	}

	select {
	case <-firstStopped:
		t.Fatal("watcher should not stop during settings save")
	default:
	}

	if !state.Watcher.Running {
		t.Fatal("expected watcher to remain running after save")
	}
	if !state.Watcher.ConfigStale {
		t.Fatal("expected watcher config to be stale after save")
	}
	if !settingsEqual(state.Settings, wantCfg.Settings) {
		t.Fatalf("state.Settings = %+v, want %+v", state.Settings, wantCfg.Settings)
	}

	stopped := app.StopWatcher(context.Background())
	if stopped.Watcher.Running {
		t.Fatal("expected watcher to stop")
	}
	if stopped.Watcher.ConfigStale {
		t.Fatal("expected stopped watcher config to be fresh")
	}
	waitForSignal(t, firstStopped, "first watcher stop")
}

func TestSaveSettingsKeepsRunningWatcherConfigFreshForEquivalentConfig(t *testing.T) {
	cfg := testConfig()
	cfg.Settings.Patch = "14.10"
	cfg.Settings.Regions = []int{autobuild.CoachlessRegionBR, autobuild.CoachlessRegionNA}

	store := &recordingConfigStore{}
	svc := newStubService()
	watchStopped := make(chan struct{})
	svc.watchFn = func(ctx context.Context, req autobuild.WatchRequest) error {
		<-ctx.Done()
		close(watchStopped)
		return nil
	}

	app := newTestApp(t, testAppOptions{
		cfg:         cfg,
		configStore: store,
		serviceFactory: func(RuntimeConfig) (autobuild.Service, error) {
			return svc, nil
		},
	})

	if state, message := app.StartWatcher(context.Background()); !message.Empty() || !state.Watcher.Running {
		t.Fatalf("StartWatcher() state = %+v, message = %q", state, message.Text)
	}
	waitForWatchCall(t, svc)

	settings := cfg.Settings
	settings.Regions = []int{autobuild.CoachlessRegionNA, autobuild.CoachlessRegionBR, autobuild.CoachlessRegionNA}
	state, message := app.SaveSettings(context.Background(), settings)
	if !message.Empty() {
		t.Fatalf("SaveSettings() message = %q, want empty", message.Text)
	}
	if state.Watcher.ConfigStale {
		t.Fatal("expected equivalent settings to keep watcher config fresh")
	}
	if !state.Watcher.Running {
		t.Fatal("expected watcher to remain running")
	}

	_ = app.StopWatcher(context.Background())
	waitForSignal(t, watchStopped, "watcher stop")
}

func TestStartWatcherUsesLatestSavedConfig(t *testing.T) {
	cfg := testConfig()
	cfg.Settings.Patch = "14.10"

	store := &recordingConfigStore{}
	svc := newStubService()
	watchStopped := make(chan struct{})
	svc.watchFn = func(ctx context.Context, req autobuild.WatchRequest) error {
		<-ctx.Done()
		close(watchStopped)
		return nil
	}

	var gotFactoryCfg RuntimeConfig
	app := newTestApp(t, testAppOptions{
		cfg:         cfg,
		configStore: store,
		serviceFactory: func(got RuntimeConfig) (autobuild.Service, error) {
			gotFactoryCfg = got
			return svc, nil
		},
	})

	settings := cfg.Settings
	settings.Patch = "15.2"
	settings.ApplyItems = false
	wantCfg := cfg
	wantCfg.Settings = normalizeSettings(settings)

	if _, message := app.SaveSettings(context.Background(), settings); !message.Empty() {
		t.Fatalf("SaveSettings() message = %q, want empty", message.Text)
	}

	state, message := app.StartWatcher(context.Background())
	if !message.Empty() {
		t.Fatalf("StartWatcher() message = %q, want empty", message.Text)
	}
	if state.Watcher.ConfigStale {
		t.Fatal("expected started watcher config to be fresh")
	}
	if !runtimeConfigEqual(gotFactoryCfg, wantCfg) {
		t.Fatalf("factory config = %+v, want %+v", gotFactoryCfg, wantCfg)
	}

	call := waitForWatchCall(t, svc)
	assertWatchRequestMatchesConfig(t, call.req, wantCfg)

	_ = app.StopWatcher(context.Background())
	waitForSignal(t, watchStopped, "watcher stop")
}

func TestStartWatcherLifecycle(t *testing.T) {
	cfg := testConfig()
	cfg.Settings.Patch = "15.3"
	cfg.Settings.ApplyItems = true
	cfg.Settings.ApplyRunes = false
	cfg.Settings.ApplySpells = true
	cfg.Settings.KeepFlash = true
	cfg.Settings.DryRun = false
	cfg.WatchDebounce = 321 * time.Millisecond

	wantStatus := LCUStatus{
		State:  LCUConnectionStateConnected,
		Source: "lockfile",
	}

	svc := newStubService()
	watchStopped := make(chan struct{})
	svc.watchFn = func(ctx context.Context, req autobuild.WatchRequest) error {
		<-ctx.Done()
		close(watchStopped)
		return nil
	}

	var factoryCfg RuntimeConfig
	app := newTestApp(t, testAppOptions{
		cfg: cfg,
		serviceFactory: func(got RuntimeConfig) (autobuild.Service, error) {
			factoryCfg = got
			return svc, nil
		},
		lcuStatus: func(context.Context, RuntimeConfig) LCUStatus {
			return wantStatus
		},
	})

	state, message := app.StartWatcher(context.Background())
	if !message.Empty() {
		t.Fatalf("StartWatcher() message = %q, want empty", message.Text)
	}
	if !state.Watcher.Running {
		t.Fatal("expected watcher to be running")
	}
	if state.LCU != wantStatus {
		t.Fatalf("state.LCU = %+v, want %+v", state.LCU, wantStatus)
	}
	if !runtimeConfigEqual(factoryCfg, cfg) {
		t.Fatalf("factory config = %+v, want %+v", factoryCfg, cfg)
	}

	call := waitForWatchCall(t, svc)
	assertWatchRequestMatchesConfig(t, call.req, cfg)

	beforeSuccess := time.Now().UTC()
	wantResult := &autobuild.SyncResult{
		DetectedChampionID:   240,
		DetectedChampionName: "Kled",
		DetectedPosition:     "mid",
		DetectedQueueID:      420,
		ItemSetApplied:       true,
		RunePageApplied:      true,
		SpellsApplied:        true,
		Warnings:             []string{"manual review"},
	}
	call.req.OnCycle(autobuild.WatchCycle{Result: wantResult})
	afterSuccess := time.Now().UTC()

	current := app.State(context.Background())
	assertSyncResultEqual(t, current.LastSync, wantResult)
	assertTimeBetween(t, current.LastSyncAt, beforeSuccess, afterSuccess)
	if current.LastError != nil {
		t.Fatalf("current.LastError = %+v, want nil", current.LastError)
	}

	beforeNotice := time.Now().UTC()
	call.req.OnNotice(autobuild.WatchNotice{
		Kind:         autobuild.WatchNoticeSnapshotFinalization,
		Message:      "snapshot finalized",
		URI:          "/lol-champ-select/v1/session",
		Phase:        "FINALIZATION",
		ConnectionID: 2,
	})
	afterNotice := time.Now().UTC()

	current = app.State(context.Background())
	if current.Watcher.LastNotice == nil {
		t.Fatal("expected watcher notice in state")
	}
	if current.Watcher.LastNotice.Kind != string(autobuild.WatchNoticeSnapshotFinalization) {
		t.Fatalf("notice kind = %q, want %q", current.Watcher.LastNotice.Kind, autobuild.WatchNoticeSnapshotFinalization)
	}
	if current.Watcher.LastNotice.Phase != "FINALIZATION" || current.Watcher.LastNotice.ConnectionID != 2 {
		t.Fatalf("unexpected watcher notice: %+v", current.Watcher.LastNotice)
	}
	assertMessageDescriptor(t, current.Watcher.LastNotice.Message, MessageCodeWatchNoticeSnapshotFinalization, "snapshot finalized")
	if current.Watcher.LastNotice.Error != nil {
		t.Fatalf("notice error = %+v, want nil", current.Watcher.LastNotice.Error)
	}
	assertTimeBetween(t, &current.Watcher.LastNotice.At, beforeNotice, afterNotice)
	assertSyncResultEqual(t, current.LastSync, wantResult)

	call.req.OnCycle(autobuild.WatchCycle{Err: errors.New("watch cycle failed")})
	current = app.State(context.Background())
	assertMessageDescriptor(t, current.LastError, "", "watch cycle failed")
	assertSyncResultEqual(t, current.LastSync, wantResult)

	stopped := app.StopWatcher(context.Background())
	if stopped.Watcher.Running {
		t.Fatal("expected watcher to stop")
	}
	waitForSignal(t, watchStopped, "watch stop")
}

func TestEnemySelectionWatchTriggers(t *testing.T) {
	cfg := testConfig()
	cfg.Settings.LCUEnabled = true

	var rosterMu sync.Mutex
	champSelectState := domain.ChampSelectState{
		SessionKey: "game:1",
		Identity:   domain.ChampSelectIdentity{GameID: "1"},
		EnemyChampions: []domain.ChampionRef{
			{ID: 10, Name: "Kayle"},
			{ID: 20, Name: "Nunu & Willump"},
		},
	}
	setRoster := func(champions ...domain.ChampionRef) {
		rosterMu.Lock()
		champSelectState.EnemyChampions = champions
		rosterMu.Unlock()
	}
	provider := func(context.Context, RuntimeConfig) (domain.ChampSelectState, error) {
		rosterMu.Lock()
		defer rosterMu.Unlock()
		return champSelectState, nil
	}

	svc := newStubService()
	watchStopped := make(chan struct{})
	svc.watchFn = func(ctx context.Context, _ autobuild.WatchRequest) error {
		<-ctx.Done()
		close(watchStopped)
		return nil
	}

	app := newTestApp(t, testAppOptions{
		cfg:         cfg,
		champSelect: provider,
		serviceFactory: func(RuntimeConfig) (autobuild.Service, error) {
			return svc, nil
		},
	})

	// No watcher means no automation, even for explicit selections.
	if _, message := app.SetEnemyChampionSelection(context.Background(), []int{10}); !message.Empty() {
		t.Fatalf("SetEnemyChampionSelection() message = %q, want empty", message.Text)
	}
	if app.selectionChanges != nil {
		t.Fatal("selection changes channel should be nil while the watcher is stopped")
	}
	if svc.syncCallCount() != 0 {
		t.Fatalf("sync calls = %d, want 0", svc.syncCallCount())
	}

	if _, message := app.StartWatcher(context.Background()); !message.Empty() {
		t.Fatalf("StartWatcher() message = %q, want empty", message.Text)
	}
	call := waitForWatchCall(t, svc)
	if call.req.SelectionChanges == nil {
		t.Fatal("watcher SelectionChanges channel should not be nil")
	}

	assertNoSelectionChange(t, call.req.SelectionChanges)

	if _, message := app.SetEnemyChampionSelection(context.Background(), []int{20}); !message.Empty() {
		t.Fatalf("replace selection message = %q, want empty", message.Text)
	}
	replaced := waitForSelectionChange(t, call.req.SelectionChanges)

	// Periodic refresh and the same explicit choice must not publish again.
	_ = app.State(context.Background())
	if _, message := app.SetEnemyChampionSelection(context.Background(), []int{20}); !message.Empty() {
		t.Fatalf("same selection message = %q, want empty", message.Text)
	}
	assertNoSelectionChange(t, call.req.SelectionChanges)

	// Rapid changes coalesce to the latest revision in the bounded channel.
	if _, message := app.SetEnemyChampionSelection(context.Background(), []int{10}); !message.Empty() {
		t.Fatalf("select 10 message = %q, want empty", message.Text)
	}
	if _, message := app.SetEnemyChampionSelection(context.Background(), []int{20}); !message.Empty() {
		t.Fatalf("select 20 message = %q, want empty", message.Text)
	}
	latest := waitForSelectionChange(t, call.req.SelectionChanges)
	if latest <= replaced {
		t.Fatalf("latest revision = %d, want > %d", latest, replaced)
	}
	assertNoSelectionChange(t, call.req.SelectionChanges)

	// Deselect is an explicit change too.
	if _, message := app.SetEnemyChampionSelection(context.Background(), []int{}); !message.Empty() {
		t.Fatalf("deselect message = %q, want empty", message.Text)
	}
	deselected := waitForSelectionChange(t, call.req.SelectionChanges)
	if deselected <= latest {
		t.Fatalf("deselected revision = %d, want > %d", deselected, latest)
	}

	// A missing champion keeps the explicit choice and reports an error.
	if _, message := app.SetEnemyChampionSelection(context.Background(), []int{10}); !message.Empty() {
		t.Fatalf("select 10 message = %q, want empty", message.Text)
	}
	_ = waitForSelectionChange(t, call.req.SelectionChanges)
	setRoster(domain.ChampionRef{ID: 20, Name: "Nunu & Willump"})
	if _, message := app.SetEnemyChampionSelection(context.Background(), []int{10}); message.Code != MessageCodeEnemySelectionInvalid {
		t.Fatalf("missing champion message = %+v, want %q", message, MessageCodeEnemySelectionInvalid)
	}
	if got := app.State(context.Background()).ChampSelect.SelectedEnemyChampionIDs; !slices.Equal(got, []int{10}) {
		t.Fatalf("selection after missing champion = %+v, want [10]", got)
	}
	assertNoSelectionChange(t, call.req.SelectionChanges)
	setRoster(
		domain.ChampionRef{ID: 10, Name: "Kayle"},
		domain.ChampionRef{ID: 20, Name: "Nunu & Willump"},
	)

	app.StopWatcher(context.Background())
	waitForSignal(t, watchStopped, "watch stop")

	if _, message := app.SetEnemyChampionSelection(context.Background(), []int{20}); !message.Empty() {
		t.Fatalf("selection after stop message = %q, want empty", message.Text)
	}
	assertNoSelectionChange(t, call.req.SelectionChanges)
}

func TestManualAndWatcherSyncAreSerialized(t *testing.T) {
	identity := domain.ChampSelectIdentity{GameID: "1"}

	t.Run("manual sync while watcher writes", func(t *testing.T) {
		cfg := testConfig()
		cfg.Settings.LCUEnabled = true
		svc := newStubService()
		started := make(chan struct{})
		release := make(chan struct{})
		svc.syncFn = func(context.Context, autobuild.SyncRequest) (autobuild.SyncResult, error) {
			close(started)
			<-release
			return autobuild.SyncResult{}, nil
		}
		app, call := startTestWatcher(t, cfg, svc)
		defer stopTestWatcher(t, app)

		call.req.OnSessionChange(identity, 1)
		watcherDone := make(chan error, 1)
		go func() {
			_, _, err := call.req.RunSync(context.Background(), autobuild.WatchSyncRequest{SessionGeneration: 1})
			watcherDone <- err
		}()
		waitForSignal(t, started, "watcher sync start")

		if _, message := app.RunSync(context.Background()); message.Code != MessageCodeSyncAlreadyRunning {
			t.Fatalf("manual RunSync() message = %+v, want %q", message, MessageCodeSyncAlreadyRunning)
		}

		close(release)
		if err := <-watcherDone; err != nil {
			t.Fatalf("watcher RunSync() error = %v", err)
		}
		if svc.syncCallCount() != 1 {
			t.Fatalf("sync calls = %d, want 1", svc.syncCallCount())
		}
	})

	t.Run("watcher waits and uses latest selection", func(t *testing.T) {
		cfg := testConfig()
		cfg.Settings.LCUEnabled = true
		var rosterMu sync.Mutex
		champSelectState := domain.ChampSelectState{
			SessionKey:     "game:1",
			Identity:       identity,
			EnemyChampions: []domain.ChampionRef{{ID: 10, Name: "Kayle"}, {ID: 20, Name: "Nunu & Willump"}},
		}
		provider := func(context.Context, RuntimeConfig) (domain.ChampSelectState, error) {
			rosterMu.Lock()
			defer rosterMu.Unlock()
			return champSelectState, nil
		}

		svc := newStubService()
		watchStopped := make(chan struct{})
		svc.watchFn = func(ctx context.Context, _ autobuild.WatchRequest) error {
			<-ctx.Done()
			close(watchStopped)
			return nil
		}
		started := make(chan autobuild.SyncRequest, 2)
		release := make(chan struct{})
		var active, maxActive int32
		svc.syncFn = func(ctx context.Context, req autobuild.SyncRequest) (autobuild.SyncResult, error) {
			n := atomic.AddInt32(&active, 1)
			for {
				current := atomic.LoadInt32(&maxActive)
				if n <= current || atomic.CompareAndSwapInt32(&maxActive, current, n) {
					break
				}
			}
			started <- req
			if req.MatchupChampionIDs[0] == 10 {
				<-release
			}
			atomic.AddInt32(&active, -1)
			return autobuild.SyncResult{}, nil
		}

		app := newTestApp(t, testAppOptions{
			cfg:         cfg,
			champSelect: provider,
			serviceFactory: func(RuntimeConfig) (autobuild.Service, error) {
				return svc, nil
			},
		})
		if _, message := app.SetEnemyChampionSelection(context.Background(), []int{10}); !message.Empty() {
			t.Fatalf("select 10 message = %q, want empty", message.Text)
		}
		if _, message := app.StartWatcher(context.Background()); !message.Empty() {
			t.Fatalf("StartWatcher() message = %q, want empty", message.Text)
		}
		call := waitForWatchCall(t, svc)
		call.req.OnSessionChange(identity, 1)

		manualDone := make(chan UserMessage, 1)
		go func() {
			_, message := app.RunSync(context.Background())
			manualDone <- message
		}()
		first := <-started
		if !slices.Equal(first.MatchupChampionIDs, []int{10}) {
			t.Fatalf("first sync matchup = %+v, want [10]", first.MatchupChampionIDs)
		}

		if _, message := app.SetEnemyChampionSelection(context.Background(), []int{20}); !message.Empty() {
			t.Fatalf("replace selection message = %q, want empty", message.Text)
		}
		watcherDone := make(chan error, 1)
		go func() {
			_, _, err := call.req.RunSync(context.Background(), autobuild.WatchSyncRequest{SessionGeneration: 1})
			watcherDone <- err
		}()

		close(release)
		if message := <-manualDone; !message.Empty() {
			t.Fatalf("manual RunSync() message = %q, want empty", message.Text)
		}
		if err := <-watcherDone; err != nil {
			t.Fatalf("watcher RunSync() error = %v", err)
		}
		second := <-started
		if !slices.Equal(second.MatchupChampionIDs, []int{20}) {
			t.Fatalf("second sync matchup = %+v, want [20]", second.MatchupChampionIDs)
		}
		if got := atomic.LoadInt32(&maxActive); got != 1 {
			t.Fatalf("max concurrent syncs = %d, want 1", got)
		}
		stopTestWatcher(t, app)
		waitForSignal(t, watchStopped, "watch stop")
	})

	t.Run("stop cancels waiting watcher", func(t *testing.T) {
		cfg := testConfig()
		cfg.Settings.LCUEnabled = true
		svc := newStubService()
		started := make(chan struct{})
		release := make(chan struct{})
		svc.syncFn = func(context.Context, autobuild.SyncRequest) (autobuild.SyncResult, error) {
			close(started)
			<-release
			return autobuild.SyncResult{}, nil
		}
		app, call := startTestWatcher(t, cfg, svc)
		call.req.OnSessionChange(identity, 1)

		manualDone := make(chan struct{})
		go func() {
			app.RunSync(context.Background())
			close(manualDone)
		}()
		waitForSignal(t, started, "manual sync start")

		watcherDone := make(chan error, 1)
		go func() {
			_, _, err := call.req.RunSync(call.ctx, autobuild.WatchSyncRequest{SessionGeneration: 1})
			watcherDone <- err
		}()
		app.StopWatcher(context.Background())
		select {
		case err := <-watcherDone:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("waiting watcher error = %v, want context.Canceled", err)
			}
		case <-time.After(testTimeout):
			t.Fatal("timed out waiting for canceled watcher")
		}

		close(release)
		waitForSignal(t, manualDone, "manual sync finish")
	})

	t.Run("stale selection interrupts before apply", func(t *testing.T) {
		cfg := testConfig()
		cfg.Settings.LCUEnabled = true
		svc := newStubService()
		started := make(chan struct{})
		release := make(chan struct{})
		svc.syncFn = func(ctx context.Context, req autobuild.SyncRequest) (autobuild.SyncResult, error) {
			close(started)
			<-release
			if req.BeforeApply == nil {
				t.Fatal("BeforeApply should be set")
			}
			return autobuild.SyncResult{}, req.BeforeApply(ctx, domain.DetectedSelection{Identity: identity})
		}
		app, call := startTestWatcher(t, cfg, svc)
		defer stopTestWatcher(t, app)
		call.req.OnSessionChange(identity, 1)

		if _, message := app.SetEnemyChampionSelection(context.Background(), []int{10}); !message.Empty() {
			t.Fatalf("select 10 message = %q, want empty", message.Text)
		}
		watcherDone := make(chan error, 1)
		go func() {
			_, _, err := call.req.RunSync(context.Background(), autobuild.WatchSyncRequest{SessionGeneration: 1})
			watcherDone <- err
		}()
		waitForSignal(t, started, "watcher sync start")
		if _, message := app.SetEnemyChampionSelection(context.Background(), []int{20}); !message.Empty() {
			t.Fatalf("select 20 message = %q, want empty", message.Text)
		}
		close(release)
		if err := <-watcherDone; !errors.Is(err, autobuild.ErrSelectionChanged) {
			t.Fatalf("watcher RunSync() error = %v, want ErrSelectionChanged", err)
		}
	})

	t.Run("session change cancels stale generation", func(t *testing.T) {
		cfg := testConfig()
		cfg.Settings.LCUEnabled = true
		svc := newStubService()
		app, call := startTestWatcher(t, cfg, svc)
		defer stopTestWatcher(t, app)
		call.req.OnSessionChange(identity, 1)
		if _, message := app.SetEnemyChampionSelection(context.Background(), []int{10}); !message.Empty() {
			t.Fatalf("select message = %q, want empty", message.Text)
		}

		call.req.OnSessionChange(domain.ChampSelectIdentity{GameID: "2"}, 2)
		_, _, err := call.req.RunSync(context.Background(), autobuild.WatchSyncRequest{SessionGeneration: 1})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("stale generation error = %v, want context.Canceled", err)
		}
		if svc.syncCallCount() != 0 {
			t.Fatalf("sync calls = %d, want 0", svc.syncCallCount())
		}
		if got := app.State(context.Background()).ChampSelect.SelectedEnemyChampionIDs; len(got) != 0 {
			t.Fatalf("selection after session change = %+v, want empty", got)
		}
	})
}

func TestSelectionSessionPromotion(t *testing.T) {
	cfg := testConfig()
	cfg.Settings.LCUEnabled = true
	svc := newStubService()
	app, call := startTestWatcher(t, cfg, svc)
	defer stopTestWatcher(t, app)

	fingerprint := domain.ChampSelectIdentity{Fingerprint: "queue:420:local:1:my:1,:their:2,"}
	gameIdentity := domain.ChampSelectIdentity{GameID: "123", Fingerprint: fingerprint.Fingerprint}

	call.req.OnSessionChange(fingerprint, 1)
	if _, message := app.SetEnemyChampionSelection(context.Background(), []int{10}); !message.Empty() {
		t.Fatalf("select message = %q, want empty", message.Text)
	}
	_ = waitForSelectionChange(t, call.req.SelectionChanges)

	call.req.OnSessionChange(gameIdentity, 2)
	if got := app.State(context.Background()).ChampSelect.SelectedEnemyChampionIDs; !slices.Equal(got, []int{10}) {
		t.Fatalf("selection after game id promotion = %+v, want [10]", got)
	}
	assertNoSelectionChange(t, call.req.SelectionChanges)

	// A stale lifecycle callback must not erase a newer selection.
	call.req.OnSessionChange(fingerprint, 1)
	if got := app.State(context.Background()).ChampSelect.SelectedEnemyChampionIDs; !slices.Equal(got, []int{10}) {
		t.Fatalf("selection after stale callback = %+v, want [10]", got)
	}

	newSession := domain.ChampSelectIdentity{Fingerprint: "queue:420:local:1:my:1,:their:3,"}
	call.req.OnSessionChange(newSession, 3)
	if got := app.State(context.Background()).ChampSelect.SelectedEnemyChampionIDs; len(got) != 0 {
		t.Fatalf("selection after new session = %+v, want empty", got)
	}
	assertNoSelectionChange(t, call.req.SelectionChanges)

	if _, message := app.SetEnemyChampionSelection(context.Background(), []int{10}); !message.Empty() {
		t.Fatalf("select after new session message = %q, want empty", message.Text)
	}
	_ = waitForSelectionChange(t, call.req.SelectionChanges)
	call.req.OnSessionChange(gameIdentity, 2)
	if got := app.State(context.Background()).ChampSelect.SelectedEnemyChampionIDs; !slices.Equal(got, []int{10}) {
		t.Fatalf("selection after late stale callback = %+v, want [10]", got)
	}
}

func TestWatchCycleKeepsPartialResult(t *testing.T) {
	cfg := testConfig()
	svc := newStubService()
	app, call := startTestWatcher(t, cfg, svc)
	defer stopTestWatcher(t, app)

	want := autobuild.SyncResult{
		DetectedChampionID: 145,
		RunePageApplied:    true,
		Warnings:           []string{autobuild.MatchupFallbackWarning + ": no stats"},
	}
	call.req.OnCycle(autobuild.WatchCycle{
		Result: &want,
		Err:    errors.New("champ select changed during sync"),
	})

	state := app.State(context.Background())
	assertSyncResultEqual(t, state.LastSync, &want)
	assertMessageDescriptor(t, state.LastError, "", "champ select changed during sync")
}

func startTestWatcher(t *testing.T, cfg RuntimeConfig, svc *stubService) (*App, watchCall) {
	t.Helper()
	watchStopped := make(chan struct{})
	svc.watchFn = func(ctx context.Context, _ autobuild.WatchRequest) error {
		<-ctx.Done()
		close(watchStopped)
		return nil
	}
	app := newTestApp(t, testAppOptions{
		cfg: cfg,
		champSelect: func(context.Context, RuntimeConfig) (domain.ChampSelectState, error) {
			return domain.ChampSelectState{
				SessionKey:     "game:1",
				Identity:       domain.ChampSelectIdentity{GameID: "1"},
				EnemyChampions: []domain.ChampionRef{{ID: 10, Name: "Kayle"}, {ID: 20, Name: "Nunu & Willump"}},
			}, nil
		},
		serviceFactory: func(RuntimeConfig) (autobuild.Service, error) {
			return svc, nil
		},
	})
	if _, message := app.StartWatcher(context.Background()); !message.Empty() {
		t.Fatalf("StartWatcher() message = %q, want empty", message.Text)
	}
	call := waitForWatchCall(t, svc)
	t.Cleanup(func() {
		app.StopWatcher(context.Background())
		waitForSignal(t, watchStopped, "watch stop")
	})
	return app, call
}

func stopTestWatcher(t *testing.T, app *App) {
	t.Helper()
	app.StopWatcher(context.Background())
}

func waitForSelectionChange(t *testing.T, ch <-chan uint64) uint64 {
	t.Helper()
	select {
	case revision := <-ch:
		return revision
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for selection change")
		return 0
	}
}

func assertNoSelectionChange(t *testing.T, ch <-chan uint64) {
	t.Helper()
	select {
	case revision := <-ch:
		t.Fatalf("unexpected selection revision %d", revision)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestStartWatcherRejectsSecondStart(t *testing.T) {
	cfg := testConfig()

	svc := newStubService()
	watchStopped := make(chan struct{})
	svc.watchFn = func(ctx context.Context, req autobuild.WatchRequest) error {
		<-ctx.Done()
		close(watchStopped)
		return nil
	}

	factoryCalls := 0
	app := newTestApp(t, testAppOptions{
		cfg: cfg,
		serviceFactory: func(RuntimeConfig) (autobuild.Service, error) {
			factoryCalls++
			return svc, nil
		},
	})

	if _, message := app.StartWatcher(context.Background()); !message.Empty() {
		t.Fatalf("StartWatcher() message = %q, want empty", message.Text)
	}
	_ = waitForWatchCall(t, svc)

	state, message := app.StartWatcher(context.Background())
	if message.Text != "Watcher pre-start failed." {
		t.Fatalf("second StartWatcher() message = %q, want %q", message.Text, "Watcher start failed.")
	}
	if message.Code != MessageCodeWatcherPreStartFailed {
		t.Fatalf("second StartWatcher() code = %q, want %q", message.Code, MessageCodeWatcherPreStartFailed)
	}
	if !state.Watcher.Running {
		t.Fatal("expected original watcher to keep running")
	}
	if factoryCalls != 1 {
		t.Fatalf("serviceFactory calls = %d, want 1", factoryCalls)
	}
	if svc.watchCallCount() != 1 {
		t.Fatalf("watch calls = %d, want 1", svc.watchCallCount())
	}

	app.StopWatcher(context.Background())
	waitForSignal(t, watchStopped, "watch stop")
}

func TestStartWatcherReleasesReservationOnFactoryError(t *testing.T) {
	cfg := testConfig()
	factoryErr := errors.New("factory failed")

	svc := newStubService()
	watchStopped := make(chan struct{})
	svc.watchFn = func(ctx context.Context, req autobuild.WatchRequest) error {
		<-ctx.Done()
		close(watchStopped)
		return nil
	}

	factoryCalls := 0
	app := newTestApp(t, testAppOptions{
		cfg: cfg,
		serviceFactory: func(RuntimeConfig) (autobuild.Service, error) {
			factoryCalls++
			if factoryCalls == 1 {
				return nil, factoryErr
			}
			return svc, nil
		},
	})

	state, message := app.StartWatcher(context.Background())
	if message.Text != "factory failed" {
		t.Fatalf("StartWatcher() message = %q, want %q", message.Text, "factory failed")
	}
	if !reflect.DeepEqual(state, ViewState{}) {
		t.Fatalf("StartWatcher() state = %+v, want zero value", state)
	}

	current := app.State(context.Background())
	if current.Watcher.Running {
		t.Fatal("expected watcher reservation to be released")
	}
	assertMessageDescriptor(t, current.LastError, "", "factory failed")

	started, message := app.StartWatcher(context.Background())
	if !message.Empty() {
		t.Fatalf("second StartWatcher() message = %q, want empty", message.Text)
	}
	if !started.Watcher.Running {
		t.Fatal("expected watcher to start after factory error")
	}
	_ = waitForWatchCall(t, svc)

	app.StopWatcher(context.Background())
	waitForSignal(t, watchStopped, "watch stop")
}

func TestRunSyncSuccess(t *testing.T) {
	cfg := testConfig()
	cfg.Settings.Patch = "15.4"
	cfg.Settings.ApplyItems = true
	cfg.Settings.ApplyRunes = false
	cfg.Settings.ApplySpells = false
	cfg.Settings.DryRun = false

	wantResult := autobuild.SyncResult{
		DetectedChampionID:   84,
		DetectedChampionName: "Akali",
		DetectedPosition:     "support",
		DetectedQueueID:      420,
		ItemSetApplied:       true,
		RunePageApplied:      false,
		SpellsApplied:        false,
		Warnings:             []string{"partial sync"},
	}

	svc := newStubService()
	svc.syncFn = func(context.Context, autobuild.SyncRequest) (autobuild.SyncResult, error) {
		return wantResult, nil
	}

	var factoryCfg RuntimeConfig
	app := newTestApp(t, testAppOptions{
		cfg: cfg,
		serviceFactory: func(got RuntimeConfig) (autobuild.Service, error) {
			factoryCfg = got
			return svc, nil
		},
	})
	app.lastError = NewMessageDescriptor("", "stale error")

	before := time.Now().UTC()
	state, message := app.RunSync(context.Background())
	after := time.Now().UTC()

	if !message.Empty() {
		t.Fatalf("RunSync() message = %q, want empty", message.Text)
	}
	if !runtimeConfigEqual(factoryCfg, cfg) {
		t.Fatalf("factory config = %+v, want %+v", factoryCfg, cfg)
	}

	call := waitForSyncCall(t, svc)
	assertSyncRequestMatchesConfig(t, call.req, cfg)
	if state.SyncRunning {
		t.Fatal("expected sync to be finished")
	}
	if state.LastError != nil {
		t.Fatalf("state.LastError = %+v, want nil", state.LastError)
	}
	assertSyncResultEqual(t, state.LastSync, &wantResult)
	assertTimeBetween(t, state.LastSyncAt, before, after)
}

func TestRunSyncFailureCases(t *testing.T) {
	tests := []struct {
		name          string
		factoryErr    error
		syncErr       error
		wantMessage   string
		wantSyncCalls int
	}{
		{
			name:        "factory error",
			factoryErr:  errors.New("factory failed"),
			wantMessage: "factory failed",
		},
		{
			name:          "sync error",
			syncErr:       errors.New("sync failed"),
			wantMessage:   "sync failed",
			wantSyncCalls: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testConfig()
			oldSyncAt := time.Date(2026, time.April, 25, 8, 0, 0, 0, time.UTC)
			oldSync := &autobuild.SyncResult{
				DetectedChampionID: 55,
				Warnings:           []string{"keep me"},
			}

			svc := newStubService()
			svc.syncFn = func(context.Context, autobuild.SyncRequest) (autobuild.SyncResult, error) {
				return autobuild.SyncResult{DetectedChampionID: 999}, tt.syncErr
			}

			app := newTestApp(t, testAppOptions{
				cfg: cfg,
				serviceFactory: func(RuntimeConfig) (autobuild.Service, error) {
					if tt.factoryErr != nil {
						return nil, tt.factoryErr
					}
					return svc, nil
				},
			})
			app.lastSync = syncSummaryFromResult(*oldSync)
			app.lastSyncAt = oldSyncAt

			state, message := app.RunSync(context.Background())
			if message.Text != tt.wantMessage {
				t.Fatalf("RunSync() message = %q, want %q", message.Text, tt.wantMessage)
			}
			if !reflect.DeepEqual(state, ViewState{}) {
				t.Fatalf("RunSync() state = %+v, want zero value", state)
			}
			if svc.syncCallCount() != tt.wantSyncCalls {
				t.Fatalf("sync calls = %d, want %d", svc.syncCallCount(), tt.wantSyncCalls)
			}

			current := app.State(context.Background())
			if current.SyncRunning {
				t.Fatal("expected syncRunning to be released after failure")
			}
			assertMessageDescriptor(t, current.LastError, "", tt.wantMessage)
			assertSyncResultEqual(t, current.LastSync, oldSync)
			if current.LastSyncAt == nil || !current.LastSyncAt.Equal(oldSyncAt) {
				t.Fatalf("current.LastSyncAt = %v, want %v", current.LastSyncAt, oldSyncAt)
			}
		})
	}
}

func TestRunSyncPreservesPartialWritesOnError(t *testing.T) {
	cfg := testConfig()
	syncErr := errors.New("champ select changed during sync")
	svc := newStubService()
	svc.syncFn = func(context.Context, autobuild.SyncRequest) (autobuild.SyncResult, error) {
		return autobuild.SyncResult{
			DetectedChampionID: 145,
			RunePageApplied:    true,
			Warnings:           []string{"champ select changed during sync"},
		}, syncErr
	}

	app := newTestApp(t, testAppOptions{
		cfg: cfg,
		serviceFactory: func(RuntimeConfig) (autobuild.Service, error) {
			return svc, nil
		},
	})

	if _, message := app.RunSync(context.Background()); message.Text != syncErr.Error() {
		t.Fatalf("RunSync() message = %q, want %q", message.Text, syncErr.Error())
	}

	current := app.State(context.Background())
	if current.LastSync == nil || !current.LastSync.RunePageApplied {
		t.Fatalf("LastSync = %+v, want partial rune write", current.LastSync)
	}
	if current.LastSync.DetectedChampionID != 145 {
		t.Fatalf("LastSync champion = %d, want 145", current.LastSync.DetectedChampionID)
	}
	assertMessageDescriptor(t, current.LastError, "", syncErr.Error())
}

func TestRunSyncRejectsConcurrentCalls(t *testing.T) {
	cfg := testConfig()

	blockSync := make(chan struct{})
	startedSync := make(chan struct{})

	svc := newStubService()
	svc.syncFn = func(context.Context, autobuild.SyncRequest) (autobuild.SyncResult, error) {
		close(startedSync)
		<-blockSync
		return autobuild.SyncResult{DetectedChampionID: 99}, nil
	}

	app := newTestApp(t, testAppOptions{
		cfg: cfg,
		serviceFactory: func(RuntimeConfig) (autobuild.Service, error) {
			return svc, nil
		},
	})

	type runSyncResult struct {
		state   ViewState
		message UserMessage
	}

	firstDone := make(chan runSyncResult, 1)
	go func() {
		state, message := app.RunSync(context.Background())
		firstDone <- runSyncResult{state: state, message: message}
	}()

	waitForSignal(t, startedSync, "first sync start")

	state, message := app.RunSync(context.Background())
	if message.Text != "Another sync is already running" {
		t.Fatalf("second RunSync() message = %q, want %q", message.Text, "Another sync is already running")
	}
	if message.Code != MessageCodeSyncAlreadyRunning {
		t.Fatalf("second RunSync() code = %q, want %q", message.Code, MessageCodeSyncAlreadyRunning)
	}
	if !reflect.DeepEqual(state, ViewState{}) {
		t.Fatalf("second RunSync() state = %+v, want zero value", state)
	}

	close(blockSync)

	var first runSyncResult
	select {
	case first = <-firstDone:
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for first sync to finish")
	}

	if !first.message.Empty() {
		t.Fatalf("first RunSync() message = %q, want empty", first.message.Text)
	}
	if svc.syncCallCount() != 1 {
		t.Fatalf("sync calls = %d, want 1", svc.syncCallCount())
	}
}

func TestRunSyncFailureSetsLastErrorDescriptor(t *testing.T) {
	cfg := testConfig()
	championNotSelectedErr := errors.New("champion not selected")

	svc := newStubService()
	svc.syncFn = func(context.Context, autobuild.SyncRequest) (autobuild.SyncResult, error) {
		return autobuild.SyncResult{}, fmt.Errorf("sync: %w", championNotSelectedErr)
	}

	app := newTestApp(t, testAppOptions{
		cfg: cfg,
		serviceFactory: func(RuntimeConfig) (autobuild.Service, error) {
			return svc, nil
		},
		messageFromErr: func(err error) UserMessage {
			if errors.Is(err, championNotSelectedErr) {
				return UserMessage{Code: MessageCodeLCUChampionNotSelected, Text: "Select a champion first."}
			}
			return userMessageFromErr(err)
		},
	})

	state, message := app.RunSync(context.Background())
	if message.Text != "Select a champion first." {
		t.Fatalf("RunSync() message = %q, want %q", message.Text, "Select a champion first.")
	}
	if message.Code != MessageCodeLCUChampionNotSelected {
		t.Fatalf("RunSync() code = %q, want %q", message.Code, MessageCodeLCUChampionNotSelected)
	}
	if !reflect.DeepEqual(state, ViewState{}) {
		t.Fatalf("RunSync() state = %+v, want zero value", state)
	}

	current := app.State(context.Background())
	assertMessageDescriptor(t, current.LastError, MessageCodeLCUChampionNotSelected, "Select a champion first.")
}

func TestCheckUpdatesAvailable(t *testing.T) {
	checker := &stubUpdateChecker{
		currentVersion: "0.1.0",
		checkFn: func(context.Context) (UpdateCheckResult, error) {
			return UpdateCheckResult{
				CurrentVersion: "0.1.0",
				LatestVersion:  "v0.2.0",
				DownloadURL:    "https://github.com/controlado/lol-autobuild/releases/tag/v0.2.0",
				Available:      true,
			}, nil
		},
	}
	app := newTestApp(t, testAppOptions{updateChecker: checker})
	app.lastError = NewMessageDescriptor("", "sync failed")

	state, message := app.CheckUpdates(context.Background())
	if !message.Empty() {
		t.Fatalf("CheckUpdates() message = %q, want empty", message.Text)
	}
	if checker.callCount() != 1 {
		t.Fatalf("update checker calls = %d, want 1", checker.callCount())
	}
	if state.Update.Status != UpdateStatusAvailable {
		t.Fatalf("Update.Status = %q, want %q", state.Update.Status, UpdateStatusAvailable)
	}
	if state.Update.CurrentVersion != "0.1.0" || state.Update.LatestVersion != "v0.2.0" {
		t.Fatalf("Update versions = %+v", state.Update)
	}
	if state.Update.DownloadURL == "" {
		t.Fatal("expected download URL")
	}
	assertMessageDescriptor(t, state.Update.Message, "", "Download v0.2.0.")
	if state.Update.CheckedAt == nil {
		t.Fatal("expected checked_at")
	}
	assertMessageDescriptor(t, state.LastError, "", "sync failed")
}

func TestCheckUpdatesCurrent(t *testing.T) {
	checker := &stubUpdateChecker{
		currentVersion: "0.2.0",
		checkFn: func(context.Context) (UpdateCheckResult, error) {
			return UpdateCheckResult{
				CurrentVersion: "0.2.0",
				LatestVersion:  "v0.2.0",
				DownloadURL:    "https://example.test/latest",
				Available:      false,
			}, nil
		},
	}
	app := newTestApp(t, testAppOptions{updateChecker: checker})

	state, message := app.CheckUpdates(context.Background())
	if !message.Empty() {
		t.Fatalf("CheckUpdates() message = %q, want empty", message.Text)
	}
	if state.Update.Status != UpdateStatusCurrent {
		t.Fatalf("Update.Status = %q, want %q", state.Update.Status, UpdateStatusCurrent)
	}
	assertMessageDescriptor(t, state.Update.Message, "update.up_to_date", "You have the latest version.")
}

func TestCheckUpdatesUnavailableDoesNotSetLastError(t *testing.T) {
	checker := &stubUpdateChecker{
		currentVersion: "dev",
		checkFn: func(context.Context) (UpdateCheckResult, error) {
			return UpdateCheckResult{CurrentVersion: "dev"}, ErrUpdateUnavailable
		},
	}
	app := newTestApp(t, testAppOptions{updateChecker: checker})
	app.lastError = NewMessageDescriptor("", "watch failed")

	state, message := app.CheckUpdates(context.Background())
	if !message.Empty() {
		t.Fatalf("CheckUpdates() message = %q, want empty", message.Text)
	}
	if state.Update.Status != UpdateStatusUnavailable {
		t.Fatalf("Update.Status = %q, want %q", state.Update.Status, UpdateStatusUnavailable)
	}
	assertMessageDescriptor(t, state.Update.Message, "update.cannot_check", "This build cannot check updates.")
	assertMessageDescriptor(t, state.LastError, "", "watch failed")
}

func TestCheckUpdatesErrorDoesNotSetLastError(t *testing.T) {
	checker := &stubUpdateChecker{
		currentVersion: "0.1.0",
		checkFn: func(context.Context) (UpdateCheckResult, error) {
			return UpdateCheckResult{CurrentVersion: "0.1.0"}, errors.New("github failed")
		},
	}
	app := newTestApp(t, testAppOptions{updateChecker: checker})
	app.lastError = NewMessageDescriptor("", "sync failed")

	state, message := app.CheckUpdates(context.Background())
	if !message.Empty() {
		t.Fatalf("CheckUpdates() message = %q, want empty", message.Text)
	}
	if state.Update.Status != UpdateStatusError {
		t.Fatalf("Update.Status = %q, want %q", state.Update.Status, UpdateStatusError)
	}
	assertMessageDescriptor(t, state.Update.Message, "", "github failed")
	assertMessageDescriptor(t, state.LastError, "", "sync failed")
}

func TestCheckUpdatesRejectsConcurrentChecks(t *testing.T) {
	blockCheck := make(chan struct{})
	startedCheck := make(chan struct{})
	checker := &stubUpdateChecker{
		currentVersion: "0.1.0",
		checkFn: func(context.Context) (UpdateCheckResult, error) {
			close(startedCheck)
			<-blockCheck
			return UpdateCheckResult{CurrentVersion: "0.1.0", LatestVersion: "0.1.0"}, nil
		},
	}
	app := newTestApp(t, testAppOptions{updateChecker: checker})

	type updateResult struct {
		state   ViewState
		message UserMessage
	}

	firstDone := make(chan updateResult, 1)
	go func() {
		state, message := app.CheckUpdates(context.Background())
		firstDone <- updateResult{state: state, message: message}
	}()

	waitForSignal(t, startedCheck, "first update check start")

	state, message := app.CheckUpdates(context.Background())
	if !message.Empty() {
		t.Fatalf("second CheckUpdates() message = %q, want empty", message.Text)
	}
	if state.Update.Status != UpdateStatusChecking {
		t.Fatalf("second Update.Status = %q, want %q", state.Update.Status, UpdateStatusChecking)
	}
	if checker.callCount() != 1 {
		t.Fatalf("update checker calls = %d, want 1", checker.callCount())
	}

	close(blockCheck)

	var first updateResult
	select {
	case first = <-firstDone:
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for first update check to finish")
	}
	if !first.message.Empty() {
		t.Fatalf("first CheckUpdates() message = %q, want empty", first.message.Text)
	}
	if first.state.Update.Status != UpdateStatusCurrent {
		t.Fatalf("first Update.Status = %q, want %q", first.state.Update.Status, UpdateStatusCurrent)
	}
	if checker.callCount() != 1 {
		t.Fatalf("update checker calls = %d, want 1", checker.callCount())
	}
}

func testConfig() RuntimeConfig {
	return RuntimeConfig{
		Settings: Settings{
			Patch:              "14.7",
			PatchAdditionsMode: autobuild.PatchAdditionsModeAuto,
			PatchAdditions:     autobuild.PatchAdditionsDefault,
			LeagueTierPreset:   autobuild.LeagueTierPresetDefault,
			Regions:            []int{autobuild.CoachlessRegionBR, autobuild.CoachlessRegionNA},
			ApplyItems:         true,
			ApplyRunes:         true,
			ApplySpells:        true,
			KeepFlash:          true,
			DryRun:             true,
			LCUEnabled:         false,
		},
		WatchDebounce: 250 * time.Millisecond,
	}
}

func waitForSyncCall(t *testing.T, svc *stubService) syncCall {
	t.Helper()

	select {
	case call := <-svc.syncCalled:
		return call
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for sync call")
		return syncCall{}
	}
}

func waitForWatchCall(t *testing.T, svc *stubService) watchCall {
	t.Helper()

	select {
	case call := <-svc.watchCalled:
		return call
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for watch call")
		return watchCall{}
	}
}

func waitForSignal(t *testing.T, ch <-chan struct{}, label string) {
	t.Helper()

	select {
	case <-ch:
	case <-time.After(testTimeout):
		t.Fatalf("timed out waiting for %s", label)
	}
}

func assertSyncRequestMatchesConfig(t *testing.T, got autobuild.SyncRequest, cfg RuntimeConfig) {
	t.Helper()

	if got.Patch != cfg.Settings.Patch {
		t.Fatalf("sync patch = %q, want %q", got.Patch, cfg.Settings.Patch)
	}
	if got.PatchAdditionsMode != cfg.Settings.PatchAdditionsMode {
		t.Fatalf("sync PatchAdditionsMode = %q, want %q", got.PatchAdditionsMode, cfg.Settings.PatchAdditionsMode)
	}
	if got.PatchAdditions != cfg.Settings.PatchAdditions {
		t.Fatalf("sync PatchAdditions = %d, want %d", got.PatchAdditions, cfg.Settings.PatchAdditions)
	}
	if got.LeagueTierPreset != cfg.Settings.LeagueTierPreset {
		t.Fatalf("sync LeagueTierPreset = %q, want %q", got.LeagueTierPreset, cfg.Settings.LeagueTierPreset)
	}
	if !slices.Equal(got.Regions, cfg.Settings.Regions) {
		t.Fatalf("sync Regions = %+v, want %+v", got.Regions, cfg.Settings.Regions)
	}
	if got.ApplyItems != cfg.Settings.ApplyItems {
		t.Fatalf("sync ApplyItems = %t, want %t", got.ApplyItems, cfg.Settings.ApplyItems)
	}
	if got.ApplyRunes != cfg.Settings.ApplyRunes {
		t.Fatalf("sync ApplyRunes = %t, want %t", got.ApplyRunes, cfg.Settings.ApplyRunes)
	}
	if got.ApplySpells != cfg.Settings.ApplySpells {
		t.Fatalf("sync ApplySpells = %t, want %t", got.ApplySpells, cfg.Settings.ApplySpells)
	}
	if got.KeepFlash != cfg.Settings.KeepFlash {
		t.Fatalf("sync KeepFlash = %t, want %t", got.KeepFlash, cfg.Settings.KeepFlash)
	}
	if got.DryRun != cfg.Settings.DryRun {
		t.Fatalf("sync DryRun = %t, want %t", got.DryRun, cfg.Settings.DryRun)
	}
}

func assertWatchRequestMatchesConfig(t *testing.T, got autobuild.WatchRequest, cfg RuntimeConfig) {
	t.Helper()

	if got.Patch != cfg.Settings.Patch {
		t.Fatalf("watch patch = %q, want %q", got.Patch, cfg.Settings.Patch)
	}
	if got.PatchAdditionsMode != cfg.Settings.PatchAdditionsMode {
		t.Fatalf("watch PatchAdditionsMode = %q, want %q", got.PatchAdditionsMode, cfg.Settings.PatchAdditionsMode)
	}
	if got.PatchAdditions != cfg.Settings.PatchAdditions {
		t.Fatalf("watch PatchAdditions = %d, want %d", got.PatchAdditions, cfg.Settings.PatchAdditions)
	}
	if got.LeagueTierPreset != cfg.Settings.LeagueTierPreset {
		t.Fatalf("watch LeagueTierPreset = %q, want %q", got.LeagueTierPreset, cfg.Settings.LeagueTierPreset)
	}
	if !slices.Equal(got.Regions, cfg.Settings.Regions) {
		t.Fatalf("watch Regions = %+v, want %+v", got.Regions, cfg.Settings.Regions)
	}
	if got.ApplyItems != cfg.Settings.ApplyItems {
		t.Fatalf("watch ApplyItems = %t, want %t", got.ApplyItems, cfg.Settings.ApplyItems)
	}
	if got.ApplyRunes != cfg.Settings.ApplyRunes {
		t.Fatalf("watch ApplyRunes = %t, want %t", got.ApplyRunes, cfg.Settings.ApplyRunes)
	}
	if got.ApplySpells != cfg.Settings.ApplySpells {
		t.Fatalf("watch ApplySpells = %t, want %t", got.ApplySpells, cfg.Settings.ApplySpells)
	}
	if got.KeepFlash != cfg.Settings.KeepFlash {
		t.Fatalf("watch KeepFlash = %t, want %t", got.KeepFlash, cfg.Settings.KeepFlash)
	}
	if got.DryRun != cfg.Settings.DryRun {
		t.Fatalf("watch DryRun = %t, want %t", got.DryRun, cfg.Settings.DryRun)
	}
	wantDebounce := cfg.WatchDebounce
	if got.Debounce != wantDebounce {
		t.Fatalf("watch Debounce = %v, want %v", got.Debounce, wantDebounce)
	}
	if got.OnCycle == nil {
		t.Fatal("watch OnCycle should not be nil")
	}
	if got.OnNotice == nil {
		t.Fatal("watch OnNotice should not be nil")
	}
	if got.SelectedMatchupChampionIDs == nil {
		t.Fatal("watch SelectedMatchupChampionIDs should not be nil")
	}
}

func assertSyncResultEqual(t *testing.T, got *SyncSummary, want *autobuild.SyncResult) {
	t.Helper()

	if !reflect.DeepEqual(got, syncSummaryFromResult(*want)) {
		t.Fatalf("sync result = %+v, want %+v", got, want)
	}
}

func assertTimeBetween(t *testing.T, got *time.Time, before, after time.Time) {
	t.Helper()

	if got == nil {
		t.Fatal("expected time to be set")
	}
	if got.Before(before) || got.After(after) {
		t.Fatalf("time = %v, want between %v and %v", *got, before, after)
	}
}

func assertMessageDescriptor(t *testing.T, got *MessageDescriptor, wantKey, wantFallback string) {
	t.Helper()

	if got == nil {
		t.Fatalf("message descriptor = nil, want key %q fallback %q", wantKey, wantFallback)
	}
	if got.Key != wantKey || got.Fallback != wantFallback {
		t.Fatalf("message descriptor = %+v, want key %q fallback %q", got, wantKey, wantFallback)
	}
}
