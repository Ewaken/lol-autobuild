package autobuild

import (
	"context"
	"errors"
	"time"

	"github.com/controlado/lol-autobuild/internal/autobuild/domain"
)

const (
	RecommendationSourceGeneral         = "general"
	RecommendationSourceMatchup         = "matchup"
	RecommendationSourceGeneralFallback = "general_fallback"
)

const MatchupFallbackWarning = "matchup recommendation unavailable; falling back to general build"

const MatchupLowSampleWarning = "matchup build includes low-sample Coachless data"

var ErrSelectionChanged = errors.New("champ select changed during sync")

type Service interface {
	EnsureCoachlessAuth(ctx context.Context) error
	Sync(ctx context.Context, req SyncRequest) (SyncResult, error)
	Watch(ctx context.Context, req WatchRequest) error
}

const (
	PatchAdditionsModeAuto   = "auto"
	PatchAdditionsModeManual = "manual"
	PatchAdditionsDefault    = 2
	PatchAdditionsMax        = 4
)

const (
	LeagueTierPresetGoldPlus     = "gold_plus"
	LeagueTierPresetPlatinumPlus = "platinum_plus"
	LeagueTierPresetEmeraldPlus  = "emerald_plus"
	LeagueTierPresetDiamondPlus  = "diamond_plus"
	LeagueTierPresetMasterPlus   = "master_plus"
	LeagueTierPresetDefault      = LeagueTierPresetEmeraldPlus
)

type SyncRequest struct {
	Patch              string
	PatchAdditionsMode string
	PatchAdditions     int
	LeagueTierPreset   string
	Regions            []int
	MatchupChampionIDs []int

	ApplyItems  bool
	ApplyRunes  bool
	ApplySpells bool
	KeepFlash   bool

	DryRun bool

	BeforeApply func(context.Context, domain.DetectedSelection) error
}

type SyncResult struct {
	DetectedChampionID     int
	DetectedChampionName   string
	DetectedPosition       string
	DetectedQueueID        int
	RecommendationSource   string
	MatchupChampionID      int
	ItemSetApplied         bool
	RunePageApplied        bool
	SpellsApplied          bool
	Warnings               []string
}

type WatchRequest struct {
	Patch                      string
	PatchAdditionsMode         string
	PatchAdditions             int
	LeagueTierPreset           string
	Regions                    []int
	SelectedMatchupChampionIDs func() []int
	SelectionChanges           <-chan uint64
	RunSync                    func(context.Context, WatchSyncRequest) (SyncResult, uint64, error)
	OnSessionChange            func(domain.ChampSelectIdentity, uint64)

	ApplyItems  bool
	ApplyRunes  bool
	ApplySpells bool
	KeepFlash   bool

	DryRun bool

	Debounce time.Duration
	OnCycle  func(WatchCycle)
	OnNotice func(WatchNotice)
}

type WatchSyncRequest struct {
	Trigger           WatchTrigger
	SelectionRevision uint64
	SessionGeneration uint64
}

type WatchTrigger string

const (
	WatchTriggerEvent     WatchTrigger = "event"
	WatchTriggerSnapshot  WatchTrigger = "snapshot"
	WatchTriggerSelection WatchTrigger = "selection"
)

type WatchCycle struct {
	Trigger   WatchTrigger
	EventType string
	EventURI  string
	Result    *SyncResult
	Err       error
}

type WatchNoticeKind string

const (
	WatchNoticeConnected            WatchNoticeKind = "connected"
	WatchNoticeReconnecting         WatchNoticeKind = "reconnecting"
	WatchNoticeSnapshotFinalization WatchNoticeKind = "snapshot_finalization"
	WatchNoticeSnapshotWaiting      WatchNoticeKind = "snapshot_waiting"
)

type WatchNotice struct {
	Kind         WatchNoticeKind
	Message      string
	Err          error
	Source       string
	URI          string
	Phase        string
	ConnectionID int
}
