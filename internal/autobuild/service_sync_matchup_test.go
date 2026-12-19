package autobuild

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/controlado/lol-autobuild/internal/autobuild/domain"
)

func matchupSelection() domain.DetectedSelection {
	return domain.DetectedSelection{
		ChampionID:      145,
		ChampionName:    "Kai'Sa",
		Position:        domain.ADC,
		QueueID:         420,
		CurrentSpell1ID: 4,
		CurrentSpell2ID: 14,
		EnemyChampions: []domain.ChampionRef{
			{ID: 51, Name: "Ahri"},
			{ID: 22, Name: "Ashe"},
		},
	}
}

func setValidMatchupStubs(stub *coachlessStub) {
	setValidRuneStubs(stub)
	stub.spellStatsFn = func(_ context.Context, _ string, req domain.SummonerSpellStatsRequest) ([]domain.SummonerSpellStat, error) {
		if req.PairedSpell == nil {
			return []domain.SummonerSpellStat{
				{SummonerSpell: 4, WPAOverall: 0.6, Occurrence: 5000},
				{SummonerSpell: 14, WPAOverall: 0.55, Occurrence: 4000},
			}, nil
		}
		return []domain.SummonerSpellStat{
			{SummonerSpell: 4, WPAOverall: 0.9, Occurrence: 9000},
			{SummonerSpell: 14, WPAOverall: 0.6, Occurrence: 4000},
		}, nil
	}
	stub.itemStatsFn = func(_ context.Context, _ string, req domain.ItemStatsRequest) ([]domain.ItemStat, error) {
		var id int
		switch {
		case req.ItemType == 6:
			id = 1055
		case req.ItemType == 3:
			id = 3853
		case req.ItemType == 2:
			id = 3006
		case slices.Equal(req.ItemSlots, []int{1}):
			id = 6672
		case slices.Equal(req.ItemSlots, []int{2}):
			id = 3031
		case slices.Equal(req.ItemSlots, []int{3}):
			id = 3036
		case slices.Equal(req.ItemSlots, []int{4, 5, 6}):
			id = 3116
		default:
			id = 1000
		}
		return []domain.ItemStat{{ItemID: id, WPAOverall: 0.5, Occurrence: 3000}}, nil
	}
}

func TestSyncRejectsMultipleMatchupChampions(t *testing.T) {
	t.Parallel()

	coachless := &coachlessStub{}
	lcu := &lcuStub{detectedSelection: matchupSelection()}
	svc, err := newTestService(coachless, lcu)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}

	_, err = svc.Sync(context.Background(), SyncRequest{
		MatchupChampionIDs: []int{51, 22},
		ApplyRunes:         true,
	})
	if err == nil {
		t.Fatal("expected multiple matchup champions to be rejected")
	}
	if lcu.detectCalls != 0 {
		t.Fatalf("detect calls = %d, want 0", lcu.detectCalls)
	}
	if coachless.getPatchesCalls != 0 || coachless.buildsReq != nil {
		t.Fatal("coachless should not be called")
	}
}

func TestSyncMatchupBuild(t *testing.T) {
	t.Parallel()

	coachless := &coachlessStub{}
	setValidMatchupStubs(coachless)
	lcu := &lcuStub{detectedSelection: matchupSelection()}
	svc, err := newTestService(coachless, lcu)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}

	var beforeApply []domain.DetectedSelection
	got, err := svc.Sync(context.Background(), SyncRequest{
		MatchupChampionIDs: []int{51},
		ApplyRunes:         true,
		ApplySpells:        true,
		ApplyItems:         true,
		KeepFlash:          true,
		BeforeApply: func(_ context.Context, selection domain.DetectedSelection) error {
			beforeApply = append(beforeApply, selection)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Sync() error = %v", err)
	}
	if got.RecommendationSource != RecommendationSourceMatchup || got.MatchupChampionID != 51 {
		t.Fatalf("recommendation = %q/%d, want matchup/51", got.RecommendationSource, got.MatchupChampionID)
	}
	if !got.RunePageApplied || !got.SpellsApplied || !got.ItemSetApplied {
		t.Fatalf("applied flags = %+v, want all true", got)
	}
	if coachless.buildsReq != nil {
		t.Fatal("general builds must not be requested for a matchup build")
	}
	if len(beforeApply) != 3 {
		t.Fatalf("BeforeApply calls = %d, want 3", len(beforeApply))
	}
	for _, selection := range beforeApply {
		if selection.ChampionID != 145 || !slices.ContainsFunc(selection.EnemyChampions, func(enemy domain.ChampionRef) bool {
			return enemy.ID == 51
		}) {
			t.Fatalf("BeforeApply selection = %+v, want fresh champion and matchup roster", selection)
		}
	}

	for _, call := range coachless.keystoneCalls {
		if !slices.Equal(call.CommonFilters.MatchupChampionIDs, []int{51}) {
			t.Fatalf("keystone matchup filters = %v, want [51]", call.CommonFilters.MatchupChampionIDs)
		}
	}
	for _, call := range coachless.treeCalls {
		if !slices.Equal(call.CommonFilters.MatchupChampionIDs, []int{51}) {
			t.Fatalf("tree matchup filters = %v, want [51]", call.CommonFilters.MatchupChampionIDs)
		}
	}
	for _, call := range coachless.runeStatsCalls {
		if !slices.Equal(call.CommonFilters.MatchupChampionIDs, []int{51}) {
			t.Fatalf("rune stats matchup filters = %v, want [51]", call.CommonFilters.MatchupChampionIDs)
		}
	}
	for _, call := range coachless.shardCalls {
		if !slices.Equal(call.CommonFilters.MatchupChampionIDs, []int{51}) {
			t.Fatalf("shard matchup filters = %v, want [51]", call.CommonFilters.MatchupChampionIDs)
		}
	}
	for _, call := range coachless.spellStatsCalls {
		if !slices.Equal(call.CommonFilters.MatchupChampionIDs, []int{51}) {
			t.Fatalf("spell matchup filters = %v, want [51]", call.CommonFilters.MatchupChampionIDs)
		}
	}
	for _, call := range coachless.itemStatsCalls {
		if !slices.Equal(call.CommonFilters.MatchupChampionIDs, []int{51}) {
			t.Fatalf("item matchup filters = %v, want [51]", call.CommonFilters.MatchupChampionIDs)
		}
	}

	if !slices.Equal(lcu.spellCalls[0].SpellIDs, []int{4, 14}) || !lcu.spellCalls[0].KeepFlash {
		t.Fatalf("spell apply = %+v, want [4 14] with keep flash", lcu.spellCalls[0])
	}
}

func TestSyncMatchupReportsSelectedMatchupBuild(t *testing.T) {
	t.Parallel()

	coachless := &coachlessStub{}
	setValidMatchupStubs(coachless)
	lcu := &lcuStub{detectedSelection: matchupSelection()}
	svc, err := newTestService(coachless, lcu)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}

	got, err := svc.Sync(context.Background(), SyncRequest{
		MatchupChampionIDs: []int{51},
		ApplyRunes:         true,
	})
	if err != nil {
		t.Fatalf("Sync() error = %v", err)
	}
	if !slices.Contains(got.Warnings, "selected matchup build: vs Ahri") {
		t.Fatalf("warnings = %v, want selected matchup build warning", got.Warnings)
	}
}

func TestSyncMatchupReportsMatchupChampionIDWithoutName(t *testing.T) {
	t.Parallel()

	selection := matchupSelection()
	selection.EnemyChampions = []domain.ChampionRef{{ID: 51}}

	coachless := &coachlessStub{}
	setValidMatchupStubs(coachless)
	lcu := &lcuStub{detectedSelection: selection}
	svc, err := newTestService(coachless, lcu)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}

	got, err := svc.Sync(context.Background(), SyncRequest{
		MatchupChampionIDs: []int{51},
		ApplyRunes:         true,
	})
	if err != nil {
		t.Fatalf("Sync() error = %v", err)
	}
	if !slices.Contains(got.Warnings, "selected matchup build: vs champion 51") {
		t.Fatalf("warnings = %v, want matchup champion id warning", got.Warnings)
	}
}

func TestSyncGeneralBuildUnchanged(t *testing.T) {
	t.Parallel()

	coachless := &coachlessStub{}
	lcu := &lcuStub{detectedSelection: matchupSelection()}
	svc, err := newTestService(coachless, lcu)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}

	got, err := svc.Sync(context.Background(), SyncRequest{
		ApplyRunes:  true,
		ApplySpells: true,
		ApplyItems:  true,
	})
	if err != nil {
		t.Fatalf("Sync() error = %v", err)
	}
	if got.RecommendationSource != RecommendationSourceGeneral || got.MatchupChampionID != 0 {
		t.Fatalf("recommendation = %q/%d, want general/0", got.RecommendationSource, got.MatchupChampionID)
	}
	if len(coachless.keystoneCalls)+len(coachless.treeCalls)+len(coachless.runeStatsCalls)+len(coachless.shardCalls)+len(coachless.spellStatsCalls)+len(coachless.itemStatsCalls) != 0 {
		t.Fatal("matchup statistics must not be requested for a general build")
	}
	if coachless.buildsReq == nil || len(coachless.buildsReq.CommonFilters.MatchupChampionIDs) != 0 {
		t.Fatalf("general builds request = %+v, want no matchup champions", coachless.buildsReq)
	}
}

func TestSyncMatchupFallback(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mutate  func(*coachlessStub)
		wantErr bool
	}{
		{
			name: "statistics error",
			mutate: func(stub *coachlessStub) {
				stub.keystoneFn = func(context.Context, string, domain.KeystoneRequest) ([]domain.RuneStat, error) {
					return nil, errors.New("stats unavailable")
				}
			},
		},
		{
			name: "empty statistics",
			mutate: func(stub *coachlessStub) {
				stub.keystoneFn = func(context.Context, string, domain.KeystoneRequest) ([]domain.RuneStat, error) {
					return nil, nil
				}
			},
		},
		{
			name: "fallback general error",
			mutate: func(stub *coachlessStub) {
				stub.keystoneFn = func(context.Context, string, domain.KeystoneRequest) ([]domain.RuneStat, error) {
					return nil, errors.New("stats unavailable")
				}
				stub.buildsErr = errors.New("general builds unavailable")
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			coachless := &coachlessStub{}
			setValidMatchupStubs(coachless)
			tt.mutate(coachless)
			lcu := &lcuStub{detectedSelection: matchupSelection()}
			svc, err := newTestService(coachless, lcu)
			if err != nil {
				t.Fatalf("NewService() error = %v", err)
			}

			got, err := svc.Sync(context.Background(), SyncRequest{
				MatchupChampionIDs: []int{51},
				ApplyRunes:         true,
			})
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected fallback general error")
				}
				if len(lcu.runePageCalls)+len(lcu.spellCalls)+len(lcu.itemSetCalls) != 0 {
					t.Fatal("expected no writes when the fallback fails")
				}
				return
			}
			if err != nil {
				t.Fatalf("Sync() error = %v", err)
			}
			if got.RecommendationSource != RecommendationSourceGeneralFallback || got.MatchupChampionID != 51 {
				t.Fatalf("recommendation = %q/%d, want general_fallback/51", got.RecommendationSource, got.MatchupChampionID)
			}
			if !got.RunePageApplied {
				t.Fatal("expected the general rune page to be applied")
			}
			if !slices.ContainsFunc(got.Warnings, func(w string) bool {
				return strings.HasPrefix(w, MatchupFallbackWarning)
			}) {
				t.Fatalf("warnings = %v, want matchup fallback warning", got.Warnings)
			}
			if coachless.buildsReq == nil || len(coachless.buildsReq.CommonFilters.MatchupChampionIDs) != 0 {
				t.Fatalf("general builds request = %+v, want no matchup champions", coachless.buildsReq)
			}
		})
	}
}

func TestSyncMatchupLowSampleUsesMatchupData(t *testing.T) {
	t.Parallel()

	coachless := &coachlessStub{}
	setValidMatchupStubs(coachless)
	coachless.keystoneFn = func(context.Context, string, domain.KeystoneRequest) ([]domain.RuneStat, error) {
		return []domain.RuneStat{{Rune: domain.RuneKeystoneConqueror, WPAOverall: 0.9, Occurrence: 999}}, nil
	}
	lcu := &lcuStub{detectedSelection: matchupSelection()}
	svc, err := newTestService(coachless, lcu)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}

	got, err := svc.Sync(context.Background(), SyncRequest{
		MatchupChampionIDs: []int{51},
		ApplyRunes:         true,
	})
	if err != nil {
		t.Fatalf("Sync() error = %v", err)
	}
	if got.RecommendationSource != RecommendationSourceMatchup {
		t.Fatalf("recommendation source = %q, want matchup", got.RecommendationSource)
	}
	if !got.RunePageApplied {
		t.Fatal("expected the matchup rune page to be applied")
	}
	if !slices.Contains(got.Warnings, MatchupLowSampleWarning) {
		t.Fatalf("warnings = %v, want low-sample warning", got.Warnings)
	}
}

func TestSyncMatchupDryRunComputesButDoesNotWrite(t *testing.T) {
	t.Parallel()

	coachless := &coachlessStub{}
	setValidMatchupStubs(coachless)
	lcu := &lcuStub{detectedSelection: matchupSelection()}
	svc, err := newTestService(coachless, lcu)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}

	got, err := svc.Sync(context.Background(), SyncRequest{
		MatchupChampionIDs: []int{51},
		ApplyRunes:         true,
		DryRun:             true,
	})
	if err != nil {
		t.Fatalf("Sync() error = %v", err)
	}
	if len(coachless.keystoneCalls) == 0 {
		t.Fatal("expected matchup statistics to be computed")
	}
	if len(lcu.runePageCalls)+len(lcu.spellCalls)+len(lcu.itemSetCalls) != 0 {
		t.Fatal("dry-run must not write to the LCU")
	}
	if got.RecommendationSource != RecommendationSourceMatchup || !slices.Contains(got.Warnings, "dry-run enabled: no LCU changes were applied") {
		t.Fatalf("result = %+v, want matchup source and dry-run warning", got)
	}
}

func TestSyncStopsOnCancellationOrStaleSelection(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		ctx        func() context.Context
		second     domain.DetectedSelection
		before     func(context.Context, domain.DetectedSelection) error
		wantErr    error
		wantWarn   bool
		wantCancel bool
	}{
		{
			name: "context canceled",
			ctx: func() context.Context {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx
			},
			wantCancel: true,
		},
		{
			name: "champion changed",
			second: func() domain.DetectedSelection {
				selection := matchupSelection()
				selection.ChampionID = 222
				return selection
			}(),
			wantWarn: true,
		},
		{
			name: "role changed",
			second: func() domain.DetectedSelection {
				selection := matchupSelection()
				selection.Position = domain.Jungle
				return selection
			}(),
			wantWarn: true,
		},
		{
			name: "session changed",
			second: func() domain.DetectedSelection {
				selection := matchupSelection()
				selection.Identity = domain.ChampSelectIdentity{GameID: "other"}
				return selection
			}(),
			wantWarn: true,
		},
		{
			name: "matchup enemy disappeared",
			second: func() domain.DetectedSelection {
				selection := matchupSelection()
				selection.EnemyChampions = []domain.ChampionRef{{ID: 22}}
				return selection
			}(),
			wantWarn: true,
		},
		{
			name:    "before apply error",
			second:  matchupSelection(),
			before:  func(context.Context, domain.DetectedSelection) error { return errors.New("callback failed") },
			wantErr: errors.New("callback failed"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			coachless := &coachlessStub{}
			setValidMatchupStubs(coachless)
			lcu := &lcuStub{detectedSelection: matchupSelection()}
			if tt.second.ChampionID != 0 {
				lcu.detectFn = func(call int) (domain.DetectedSelection, error) {
					if call == 1 {
						return matchupSelection(), nil
					}
					return tt.second, nil
				}
			}
			svc, err := newTestService(coachless, lcu)
			if err != nil {
				t.Fatalf("NewService() error = %v", err)
			}

			ctx := context.Background()
			if tt.ctx != nil {
				ctx = tt.ctx()
			}
			got, err := svc.Sync(ctx, SyncRequest{
				MatchupChampionIDs: []int{51},
				ApplyRunes:         true,
				BeforeApply:        tt.before,
			})
			if tt.wantCancel {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("Sync() error = %v, want context.Canceled", err)
				}
			} else if tt.wantErr != nil {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr.Error()) {
					t.Fatalf("Sync() error = %v, want %v", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("Sync() error = %v", err)
			}
			if got.RunePageApplied || got.SpellsApplied || got.ItemSetApplied {
				t.Fatalf("applied flags = %+v, want none", got)
			}
			if tt.wantWarn && !slices.Contains(got.Warnings, "champ select changed during sync; remaining changes were skipped") {
				t.Fatalf("warnings = %v, want stale selection warning", got.Warnings)
			}
			if len(lcu.runePageCalls)+len(lcu.spellCalls)+len(lcu.itemSetCalls) != 0 {
				t.Fatal("no LCU write should happen after the guard fails")
			}
		})
	}
}

func TestSyncKeepFlashSlotChangeStopsLaterWrites(t *testing.T) {
	t.Parallel()

	coachless := &coachlessStub{}
	setValidMatchupStubs(coachless)
	lcu := &lcuStub{detectedSelection: matchupSelection()}
	lcu.detectFn = func(call int) (domain.DetectedSelection, error) {
		selection := matchupSelection()
		if call >= 3 {
			selection.CurrentSpell1ID = 14
			selection.CurrentSpell2ID = 4
		}
		return selection, nil
	}
	svc, err := newTestService(coachless, lcu)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}

	got, err := svc.Sync(context.Background(), SyncRequest{
		MatchupChampionIDs: []int{51},
		ApplyRunes:         true,
		ApplySpells:        true,
		ApplyItems:         true,
		KeepFlash:          true,
	})
	if err != nil {
		t.Fatalf("Sync() error = %v", err)
	}
	if !got.RunePageApplied {
		t.Fatal("expected the rune write to complete before the flash change")
	}
	if got.SpellsApplied || got.ItemSetApplied {
		t.Fatalf("applied flags = %+v, want spells and items skipped", got)
	}
	if len(lcu.spellCalls)+len(lcu.itemSetCalls) != 0 {
		t.Fatal("expected no spell or item write")
	}
	if !slices.Contains(got.Warnings, "champ select changed during sync; remaining changes were skipped") {
		t.Fatalf("warnings = %v, want stale selection warning", got.Warnings)
	}
}
