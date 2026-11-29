package autobuild

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/controlado/lol-autobuild/internal/autobuild/domain"
)

const (
	defaultWatchDebounce  = 500 * time.Millisecond
	champSelectSessionURI = "/lol-champ-select/v1/session"
)

func (s *syncService) Watch(ctx context.Context, req WatchRequest) error {
	debounce := req.Debounce
	if debounce <= 0 {
		debounce = defaultWatchDebounce
	}

	var (
		watchErrCh = make(chan error, 1)
		eventsCh   = make(chan domain.LCUEvent, 64)
		noticesCh  chan domain.LCUWatchNotice
	)
	if req.OnNotice != nil {
		noticesCh = make(chan domain.LCUWatchNotice, 64)
	}

	go func() {
		watchErrCh <- s.deps.LCU.WatchEventsWithNotices(ctx, eventsCh, noticesCh)
	}()

	var (
		state    watchState
		pending  watchPending
		worker   watchWorker
		lastRev  uint64
		workerCh = make(chan watchWorkerResult, 1)
		workerWG sync.WaitGroup
	)
	// runCtx lives until Watch returns, so a stopped worker can still report
	// the writes it already applied.
	runCtx, cancelRun := context.WithCancel(ctx)
	worker.wg = &workerWG
	defer pending.stop()

	finish := func() {
		worker.stop(true)
		cancelRun()
		workerWG.Wait()
	}
	defer finish()

	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-watchErrCh:
			if err == nil || errors.Is(err, context.Canceled) {
				return nil
			}
			return fmt.Errorf("watch lcu events: %w", err)
		case notice := <-noticesCh:
			req.OnNotice(watchNoticeFromLCU(notice))
		case event := <-eventsCh:
			beforeGen := state.generation
			beforeID := state.identity
			trigger, changed := s.applyWatchEvent(ctx, &state, event)
			if changed && (state.generation != beforeGen || state.identity != beforeID) && req.OnSessionChange != nil {
				req.OnSessionChange(state.identity, state.generation)
			}
			if state.generation != beforeGen {
				pending.clear()
				worker.stop(true)
			}
			if trigger != nil {
				pending.schedule(trigger.trigger, trigger.revision, state.generation, debounce)
				if worker.running && state.generation != worker.request.SessionGeneration {
					worker.stop(true)
				}
			}
		case revision := <-req.SelectionChanges:
			if !state.present || state.localPick != domain.LocalPickLocked || revision == 0 || revision <= lastRev {
				continue
			}
			lastRev = revision
			pending.schedule(WatchTriggerSelection, revision, state.generation, debounce)
			if worker.running && revision > worker.request.SelectionRevision {
				worker.stop(true)
			}
		case <-pending.timerC():
			pending.due = true
			if !worker.running {
				worker.start(runCtx, s, req, pending.consume(), workerCh)
			}
		case result := <-workerCh:
			if result.id != worker.id {
				continue
			}
			discarded := worker.discarded
			worker.running = false
			worker.cancel = nil
			worker.discarded = false
			applied := result.result.ItemSetApplied || result.result.RunePageApplied || result.result.SpellsApplied
			if applied || (!discarded && !result.canceled) {
				cycle := WatchCycle{
					Trigger: result.request.Trigger,
				}
				// A canceled worker reported for its applied writes is not an error.
				if !result.canceled {
					cycle.Err = result.err
				}
				if result.request.Trigger == WatchTriggerSelection {
					cycle.EventType = "Selection"
				}
				if result.err == nil || result.result.ItemSetApplied || result.result.RunePageApplied || result.result.SpellsApplied {
					resultCopy := result.result
					cycle.Result = &resultCopy
				}
				if req.OnCycle != nil {
					req.OnCycle(cycle)
				}
			}
			if pending.scheduled {
				switch pending.trigger {
				case WatchTriggerSelection:
					if pending.revision <= result.capturedRevision {
						pending.clear()
					}
				default:
					if pending.generation <= result.request.SessionGeneration {
						pending.clear()
					}
				}
			}
			if pending.scheduled && pending.due && !worker.running {
				worker.start(runCtx, s, req, pending.consume(), workerCh)
			}
		}
	}
}

type watchTrigger struct {
	trigger  WatchTrigger
	revision uint64
}

func (s *syncService) applyWatchEvent(ctx context.Context, state *watchState, event domain.LCUEvent) (*watchTrigger, bool) {
	if event.Source == domain.LCUEventSourceSnapshot || event.SnapshotState != domain.SnapshotNotSnapshot {
		beforeGen := state.generation
		beforeID := state.identity
		lock, changed, ambiguous := state.observeSnapshot(event)
		if ambiguous {
			state.invalidate()
			return nil, false
		}
		if lock && event.LocalPickChampionID > 0 {
			return &watchTrigger{trigger: WatchTriggerEvent}, true
		}
		return nil, changed && (state.generation != beforeGen || state.identity != beforeID)
	}

	switch strings.ToLower(strings.TrimSpace(event.EventType)) {
	case "delete":
		verified, presence, err := s.deps.LCU.ChampSelectSnapshot(ctx)
		if err != nil || presence == domain.SnapshotUnknown {
			state.invalidate()
			return nil, false
		}
		if presence == domain.SnapshotAbsent {
			changed := state.endSession()
			return nil, changed
		}
		return nil, state.observeVerifiedSnapshot(verified)
	case "create":
		verified, presence, err := s.deps.LCU.ChampSelectSnapshot(ctx)
		if err != nil || presence != domain.SnapshotPresent {
			return nil, false
		}
		if state.present && sameWatchSession(state.identity, verified.Identity) {
			return nil, false
		}
		return nil, state.observeVerifiedSnapshot(verified)
	case "update":
		if watchIdentityKey(event.Identity) == "" {
			if !state.present {
				return nil, false
			}
		} else if !state.present || !sameWatchSession(state.identity, event.Identity) {
			verified, presence, err := s.deps.LCU.ChampSelectSnapshot(ctx)
			if err != nil || presence != domain.SnapshotPresent {
				return nil, false
			}
			if state.present && sameWatchSession(state.identity, verified.Identity) {
				return nil, false
			}
			return nil, state.observeVerifiedSnapshot(verified)
		}

		if event.LocalPickState == domain.LocalPickLocked && event.LocalPickChampionID > 0 && state.localPick != domain.LocalPickLocked {
			state.localPick = domain.LocalPickLocked
			return &watchTrigger{trigger: WatchTriggerEvent}, true
		}
		if event.LocalPickState == domain.LocalPickUnlocked && state.localPick != domain.LocalPickLocked {
			state.localPick = domain.LocalPickUnlocked
			return nil, true
		}
	}
	return nil, false
}

type watchWorkerResult struct {
	id               uint64
	request          WatchSyncRequest
	result           SyncResult
	capturedRevision uint64
	err              error
	canceled         bool
}

type watchWorker struct {
	running   bool
	discarded bool
	nextID    uint64
	id        uint64
	cancel    context.CancelFunc
	wg        *sync.WaitGroup
	request   WatchSyncRequest
}

func (w *watchWorker) start(ctx context.Context, service *syncService, req WatchRequest, pending watchPendingRequest, done chan<- watchWorkerResult) {
	workerCtx, cancel := context.WithCancel(ctx)
	w.nextID++
	w.id = w.nextID
	w.running = true
	w.discarded = false
	w.cancel = cancel
	w.request = WatchSyncRequest{
		Trigger:           pending.trigger,
		SelectionRevision: pending.revision,
		SessionGeneration: pending.generation,
	}

	w.wg.Add(1)
	go func(id uint64, request WatchSyncRequest) {
		defer w.wg.Done()

		var (
			result   SyncResult
			captured = request.SelectionRevision
			err      error
		)
		if req.RunSync != nil {
			result, captured, err = req.RunSync(workerCtx, request)
		} else {
			result, err = service.Sync(workerCtx, req.syncRequest())
		}
		out := watchWorkerResult{
			id:               id,
			request:          request,
			result:           result,
			capturedRevision: captured,
			err:              err,
			canceled:         errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded),
		}
		select {
		case done <- out:
		case <-ctx.Done():
		}
	}(w.id, w.request)
}

func (w *watchWorker) stop(discard bool) {
	if !w.running {
		return
	}
	if w.cancel != nil {
		w.cancel()
	}
	w.cancel = nil
	w.running = false
	w.discarded = w.discarded || discard
}

type watchPendingRequest struct {
	trigger    WatchTrigger
	revision   uint64
	generation uint64
}

type watchPending struct {
	timer      *time.Timer
	timerCh    <-chan time.Time
	trigger    WatchTrigger
	revision   uint64
	generation uint64
	scheduled  bool
	due        bool
}

func (p *watchPending) timerC() <-chan time.Time {
	return p.timerCh
}

func (p *watchPending) schedule(trigger WatchTrigger, revision uint64, generation uint64, debounce time.Duration) {
	p.trigger = trigger
	p.revision = revision
	p.generation = generation
	p.scheduled = true
	p.due = false
	p.timer, p.timerCh = resetWatchTimer(p.timer, debounce)
}

func (p *watchPending) consume() watchPendingRequest {
	p.timerCh = nil
	p.scheduled = false
	p.due = false
	return watchPendingRequest{trigger: p.trigger, revision: p.revision, generation: p.generation}
}

func (p *watchPending) clear() {
	p.trigger = ""
	p.revision = 0
	p.generation = 0
	p.scheduled = false
	p.due = false
	p.stop()
}

func (p *watchPending) stop() {
	stopWatchTimer(p.timer)
	p.timer = nil
	p.timerCh = nil
}

type watchState struct {
	initialized bool
	present     bool
	identity    domain.ChampSelectIdentity
	localPick   domain.LocalPickState
	generation  uint64
}

func (s *watchState) observeSnapshot(event domain.LCUEvent) (lock bool, changed bool, ambiguous bool) {
	switch event.SnapshotState {
	case domain.SnapshotPresent:
		if watchIdentityKey(event.Identity) == "" {
			return false, false, true
		}
		if !s.initialized {
			s.initialized = true
			s.present = true
			s.identity = event.Identity
			s.localPick = event.LocalPickState
			if s.generation == 0 {
				s.generation = 1
			} else {
				s.generation++
			}
			return false, true, false
		}
		if !s.present {
			s.present = true
			s.identity = event.Identity
			s.localPick = event.LocalPickState
			s.generation++
			return false, true, false
		}
		if sameWatchSession(s.identity, event.Identity) {
			previous := s.localPick
			s.identity = event.Identity
			if event.LocalPickState == domain.LocalPickLocked {
				s.localPick = domain.LocalPickLocked
			} else if s.localPick != domain.LocalPickLocked {
				s.localPick = event.LocalPickState
			}
			return previous != domain.LocalPickLocked && s.localPick == domain.LocalPickLocked, true, false
		}
		s.identity = event.Identity
		s.localPick = event.LocalPickState
		s.generation++
		return false, true, false
	case domain.SnapshotAbsent:
		if !s.initialized {
			s.initialized = true
			s.present = false
			return false, false, false
		}
		if s.present {
			s.present = false
			s.identity = domain.ChampSelectIdentity{}
			s.localPick = domain.LocalPickUnknown
			s.generation++
			return false, true, false
		}
	case domain.SnapshotUnknown:
		s.invalidate()
		return false, false, false
	}
	return false, false, false
}

func (s *watchState) observeVerifiedSnapshot(state domain.ChampSelectState) bool {
	beforeGen := s.generation
	beforeID := s.identity
	event := domain.LCUEvent{
		EventType:      "Snapshot",
		URI:            champSelectSessionURI,
		Source:         domain.LCUEventSourceSnapshot,
		SnapshotState:  domain.SnapshotPresent,
		Identity:       state.Identity,
		LocalPickState: domain.LocalPickUnknown,
	}
	_, changed, ambiguous := s.observeSnapshot(event)
	if ambiguous {
		s.invalidate()
		return false
	}
	return changed && (s.generation != beforeGen || s.identity != beforeID)
}

func (s *watchState) invalidate() {
	s.initialized = false
	s.present = false
	s.localPick = domain.LocalPickUnknown
}

func (s *watchState) endSession() bool {
	if !s.present {
		return false
	}
	s.present = false
	s.identity = domain.ChampSelectIdentity{}
	s.localPick = domain.LocalPickUnknown
	s.generation++
	return true
}

func watchIdentityKey(identity domain.ChampSelectIdentity) string {
	if identity.GameID != "" {
		return "game:" + identity.GameID
	}
	if identity.Fingerprint != "" {
		return "fingerprint:" + identity.Fingerprint
	}
	return ""
}

func sameWatchSession(a domain.ChampSelectIdentity, b domain.ChampSelectIdentity) bool {
	if a == b {
		return true
	}
	if a.Fingerprint != "" && a.Fingerprint == b.Fingerprint {
		return (a.GameID == "" && b.GameID != "") || (a.GameID != "" && b.GameID == "")
	}
	return false
}

func watchNoticeFromLCU(notice domain.LCUWatchNotice) WatchNotice {
	return WatchNotice{
		Kind:         WatchNoticeKind(notice.Kind),
		Message:      notice.Message,
		Err:          notice.Err,
		Source:       notice.Source,
		URI:          notice.URI,
		Phase:        notice.Phase,
		ConnectionID: notice.ConnectionID,
	}
}

func (r WatchRequest) syncRequest() SyncRequest {
	var matchupChampionIDs []int
	if r.SelectedMatchupChampionIDs != nil {
		matchupChampionIDs = cloneInts(r.SelectedMatchupChampionIDs())
	}

	return SyncRequest{
		Patch:              r.Patch,
		PatchAdditionsMode: r.PatchAdditionsMode,
		PatchAdditions:     r.PatchAdditions,
		LeagueTierPreset:   r.LeagueTierPreset,
		Regions:            cloneInts(r.Regions),
		MatchupChampionIDs: matchupChampionIDs,
		ApplyItems:         r.ApplyItems,
		ApplyRunes:         r.ApplyRunes,
		ApplySpells:        r.ApplySpells,
		KeepFlash:          r.KeepFlash,
		DryRun:             r.DryRun,
	}
}

func cloneInts(in []int) []int {
	if in == nil {
		return nil
	}
	out := make([]int, len(in))
	copy(out, in)
	return out
}

func resetWatchTimer(timer *time.Timer, delay time.Duration) (*time.Timer, <-chan time.Time) {
	if timer == nil {
		timer = time.NewTimer(delay)
		return timer, timer.C
	}

	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(delay)
	return timer, timer.C
}

func stopWatchTimer(timer *time.Timer) {
	if timer == nil {
		return
	}

	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}
