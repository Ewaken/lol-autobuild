package autobuild

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"testing"

	"github.com/controlado/lol-autobuild/internal/autobuild/domain"
)

func newMatchupService(coachless *coachlessStub) *syncService {
	return &syncService{deps: ServiceDeps{
		Coachless: coachless,
		Tokens:    tokenProviderStub{token: "t"},
	}}
}

func ptrTo(value int) *int {
	return &value
}

func TestMatchupCandidateRanking(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		candidates []matchupCandidate
		want       []int
	}{
		{
			name: "filters rare, invalid and non-finite candidates",
			candidates: []matchupCandidate{
				{ID: 11, WPAOverall: 0.8, Occurrence: 999},
				{ID: 22, WPAOverall: 0.4, Occurrence: 1000},
				{ID: 33, WPAOverall: 0.4, Occurrence: 2000},
				{ID: 44, WPAOverall: 0.4, Occurrence: 2000},
				{ID: 55, WPAOverall: math.NaN(), Occurrence: 10000},
				{ID: 0, WPAOverall: 0.9, Occurrence: 5000},
				{ID: -1, WPAOverall: 0.9, Occurrence: 5000},
				{ID: 66, WPAOverall: math.Inf(1), Occurrence: 5000},
				{ID: 77, WPAOverall: 0.9, Occurrence: -1},
			},
			want: []int{33, 44, 22},
		},
		{
			name: "complete tie orders by id",
			candidates: []matchupCandidate{
				{ID: 7, WPAOverall: 0.5, Occurrence: 1000},
				{ID: 3, WPAOverall: 0.5, Occurrence: 1000},
			},
			want: []int{3, 7},
		},
		{
			name: "falls back to low occurrence when none meets the floor",
			candidates: []matchupCandidate{
				{ID: 11, WPAOverall: 0.8, Occurrence: 999},
				{ID: 22, WPAOverall: 0.4, Occurrence: 100},
				{ID: 33, WPAOverall: math.NaN(), Occurrence: 500},
				{ID: 44, WPAOverall: 0.9, Occurrence: 0},
			},
			want: []int{11, 22},
		},
		{
			name:       "empty input",
			candidates: nil,
			want:       nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ranked := rankMatchupCandidates(tt.candidates)
			got := make([]int, 0, len(ranked))
			for _, candidate := range ranked {
				got = append(got, candidate.ID)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("ranked ids = %v, want %v", got, tt.want)
			}
		})
	}
}

func setValidRuneStubs(stub *coachlessStub) {
	stub.keystoneFn = func(context.Context, string, domain.KeystoneRequest) ([]domain.RuneStat, error) {
		return []domain.RuneStat{
			{Rune: 8999, WPAOverall: 0.9, Occurrence: 9000},
			{Rune: domain.RuneKeystoneConqueror, WPAOverall: 0.5, Occurrence: 5000},
		}, nil
	}
	stub.treeFn = func(context.Context, string, domain.SecondaryTreePlaycountRequest) ([]domain.RuneTreePlaycount, error) {
		return []domain.RuneTreePlaycount{
			{Tree: domain.RuneStylePrecision, Occurrence: 10000},
			{Tree: 9999, Occurrence: 9000},
			{Tree: domain.RuneStyleDomination, Occurrence: 3000},
			{Tree: domain.RuneStyleResolve, Occurrence: 1500},
			{Tree: domain.RuneStyleInspiration, Occurrence: 1200},
		}, nil
	}
	stub.runeStatsFn = func(_ context.Context, _ string, req domain.RuneStatsRequest) (domain.RuneStatsByRow, error) {
		switch req.TreeToLoad {
		case domain.RuneStylePrecision:
			return domain.RuneStatsByRow{
				RowOnes:   []domain.RuneStat{{Rune: 8005, WPAOverall: 0.8, Occurrence: 2000}},
				RowTwos:   []domain.RuneStat{{Rune: 8014, WPAOverall: 0.6, Occurrence: 2000}},
				RowThrees: []domain.RuneStat{{Rune: 8017, WPAOverall: 0.6, Occurrence: 2000}},
			}, nil
		case domain.RuneStyleDomination:
			return domain.RuneStatsByRow{
				RowOnes: []domain.RuneStat{{Rune: 8139, WPAOverall: 0.6, Occurrence: 2000}},
				RowTwos: []domain.RuneStat{{Rune: 8143, WPAOverall: 0.6, Occurrence: 2000}},
			}, nil
		default:
			return domain.RuneStatsByRow{}, fmt.Errorf("unexpected tree %d", req.TreeToLoad)
		}
	}
	stub.shardFn = func(context.Context, string, domain.ShardStatsRequest) (domain.ShardStats, error) {
		return domain.ShardStats{
			Offense: []domain.RuneStat{{Rune: 5008, WPAOverall: 0.5, Occurrence: 2000}},
			Flex:    []domain.RuneStat{{Rune: 5008, WPAOverall: 0.5, Occurrence: 2000}},
			Defense: []domain.RuneStat{{Rune: 5002, WPAOverall: 0.5, Occurrence: 2000}},
		}, nil
	}
}

func TestMatchupRunePage(t *testing.T) {
	t.Parallel()

	stub := &coachlessStub{}
	setValidRuneStubs(stub)
	service := newMatchupService(stub)
	filters := domain.CommonFilters{ChampionIDs: []int{145}, MatchupChampionIDs: []int{51}, Role: 3}

	page, err := service.matchupRunePage(context.Background(), "t", filters, nil)
	if err != nil {
		t.Fatalf("matchupRunePage() error = %v", err)
	}

	if page.PrimaryStyleID != domain.RuneStylePrecision || page.SubStyleID != domain.RuneStyleDomination {
		t.Fatalf("styles = %d/%d, want %d/%d", page.PrimaryStyleID, page.SubStyleID, domain.RuneStylePrecision, domain.RuneStyleDomination)
	}
	wantPerks := []int{domain.RuneKeystoneConqueror, 8005, 8014, 8017, 8139, 8143, 5008, 5008, 5002}
	if !slices.Equal(page.SelectedPerkIDs, wantPerks) {
		t.Fatalf("SelectedPerkIDs = %v, want %v", page.SelectedPerkIDs, wantPerks)
	}

	if len(stub.keystoneCalls) != 1 {
		t.Fatalf("keystone calls = %d, want 1", len(stub.keystoneCalls))
	}
	if len(stub.treeCalls) != 1 {
		t.Fatalf("tree calls = %d, want 1", len(stub.treeCalls))
	}
	if got := stub.treeCalls[0]; got.Tree != domain.RuneStylePrecision || got.Keystone != domain.RuneKeystoneConqueror {
		t.Fatalf("tree request = %+v, want primary tree %d and keystone %d", got, domain.RuneStylePrecision, domain.RuneKeystoneConqueror)
	}
	if len(stub.runeStatsCalls) != 2 {
		t.Fatalf("rune stats calls = %d, want 2", len(stub.runeStatsCalls))
	}
	for _, call := range stub.runeStatsCalls {
		if call.Keystone != domain.RuneKeystoneConqueror || call.MainTree != domain.RuneStylePrecision {
			t.Fatalf("rune stats request = %+v, want keystone %d and main tree %d", call, domain.RuneKeystoneConqueror, domain.RuneStylePrecision)
		}
	}
	if len(stub.shardCalls) != 1 {
		t.Fatalf("shard calls = %d, want 1", len(stub.shardCalls))
	}
}

func TestMatchupRunePageAcceptsSecondaryTreePercentages(t *testing.T) {
	t.Parallel()

	stub := &coachlessStub{}
	setValidRuneStubs(stub)
	stub.treeFn = func(context.Context, string, domain.SecondaryTreePlaycountRequest) ([]domain.RuneTreePlaycount, error) {
		return []domain.RuneTreePlaycount{
			{Tree: domain.RuneStylePrecision, Occurrence: 2.3},
			{Tree: domain.RuneStyleDomination, Occurrence: 95},
			{Tree: domain.RuneStyleSorcery, Occurrence: 1.9},
			{Tree: domain.RuneStyleInspiration, Occurrence: 0.9},
		}, nil
	}
	service := newMatchupService(stub)

	page, err := service.matchupRunePage(context.Background(), "t", domain.CommonFilters{ChampionIDs: []int{145}, MatchupChampionIDs: []int{51}, Role: 3}, nil)
	if err != nil {
		t.Fatalf("matchupRunePage() error = %v", err)
	}
	if page.SubStyleID != domain.RuneStyleDomination {
		t.Fatalf("sub style = %d, want %d", page.SubStyleID, domain.RuneStyleDomination)
	}
}

func TestMatchupRunePageRejectsIncompleteStatistics(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*coachlessStub)
	}{
		{
			name: "only unknown keystones",
			mutate: func(stub *coachlessStub) {
				stub.keystoneFn = func(context.Context, string, domain.KeystoneRequest) ([]domain.RuneStat, error) {
					return []domain.RuneStat{{Rune: 8999, WPAOverall: 0.9, Occurrence: 9000}}, nil
				}
			},
		},
		{
			name: "unknown or primary secondary tree",
			mutate: func(stub *coachlessStub) {
				stub.treeFn = func(context.Context, string, domain.SecondaryTreePlaycountRequest) ([]domain.RuneTreePlaycount, error) {
					return []domain.RuneTreePlaycount{
						{Tree: domain.RuneStylePrecision, Occurrence: 10000},
						{Tree: 9999, Occurrence: 9000},
					}, nil
				}
			},
		},
		{
			name: "empty primary row",
			mutate: func(stub *coachlessStub) {
				previous := stub.runeStatsFn
				stub.runeStatsFn = func(ctx context.Context, token string, req domain.RuneStatsRequest) (domain.RuneStatsByRow, error) {
					rows, err := previous(ctx, token, req)
					if err != nil {
						return rows, err
					}
					rows.RowThrees = nil
					return rows, nil
				}
			},
		},
		{
			name: "fewer than two secondary rows",
			mutate: func(stub *coachlessStub) {
				previous := stub.runeStatsFn
				stub.runeStatsFn = func(ctx context.Context, token string, req domain.RuneStatsRequest) (domain.RuneStatsByRow, error) {
					rows, err := previous(ctx, token, req)
					if err != nil {
						return rows, err
					}
					if req.TreeToLoad == domain.RuneStyleDomination {
						rows.RowTwos = nil
					}
					return rows, nil
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			stub := &coachlessStub{}
			setValidRuneStubs(stub)
			tt.mutate(stub)
			service := newMatchupService(stub)
			filters := domain.CommonFilters{ChampionIDs: []int{145}, MatchupChampionIDs: []int{51}, Role: 3}

			if _, err := service.matchupRunePage(context.Background(), "t", filters, nil); err == nil {
				t.Fatal("expected matchupRunePage() error")
			}
		})
	}
}

func TestMatchupSpellsUsePairedStatistics(t *testing.T) {
	t.Parallel()

	stub := &coachlessStub{}
	stub.spellStatsFn = func(_ context.Context, _ string, req domain.SummonerSpellStatsRequest) ([]domain.SummonerSpellStat, error) {
		first := []domain.SummonerSpellStat{
			{SummonerSpell: 6, WPAOverall: 0.9, Occurrence: 999},
			{SummonerSpell: 4, WPAOverall: 0.6, Occurrence: 5000},
			{SummonerSpell: 14, WPAOverall: 0.55, Occurrence: 4000},
			{SummonerSpell: 12, WPAOverall: 0.5, Occurrence: 3000},
		}
		partner := []domain.SummonerSpellStat{
			{SummonerSpell: 4, WPAOverall: 0.9, Occurrence: 9000},
			{SummonerSpell: 14, WPAOverall: 0.6, Occurrence: 4000},
			{SummonerSpell: 12, WPAOverall: 0.5, Occurrence: 3000},
		}
		if req.PairedSpell == nil {
			return first, nil
		}
		if *req.PairedSpell != 4 {
			return partner, nil
		}
		return partner, nil
	}
	service := newMatchupService(stub)
	filters := domain.CommonFilters{ChampionIDs: []int{145}, MatchupChampionIDs: []int{51}, Role: 3}

	spellIDs, err := service.matchupSpellIDs(context.Background(), "t", filters, domain.DetectedSelection{}, false, nil)
	if err != nil {
		t.Fatalf("matchupSpellIDs() error = %v", err)
	}
	want := []int{4, 14}
	if !slices.Equal(spellIDs, want) {
		t.Fatalf("spell ids = %v, want %v", spellIDs, want)
	}
	if len(stub.spellStatsCalls) != 2 {
		t.Fatalf("spell stats calls = %d, want 2", len(stub.spellStatsCalls))
	}
	if paired := stub.spellStatsCalls[1].PairedSpell; paired == nil || *paired != 4 {
		t.Fatalf("second paired spell = %v, want 4", paired)
	}

	stub.spellStatsCalls = nil
	spellIDs, err = service.matchupSpellIDs(context.Background(), "t", filters, domain.DetectedSelection{CurrentSpell1ID: 4, CurrentSpell2ID: 14}, true, nil)
	if err != nil {
		t.Fatalf("matchupSpellIDs() keep flash error = %v", err)
	}
	if !slices.Equal(spellIDs, want) {
		t.Fatalf("keep flash spell ids = %v, want %v", spellIDs, want)
	}
	if len(stub.spellStatsCalls) != 1 {
		t.Fatalf("keep flash spell stats calls = %d, want 1", len(stub.spellStatsCalls))
	}
	if paired := stub.spellStatsCalls[0].PairedSpell; paired == nil || *paired != 4 {
		t.Fatalf("keep flash paired spell = %v, want 4", paired)
	}

	stub.spellStatsCalls = nil
	spellIDs, err = service.matchupSpellIDs(context.Background(), "t", filters, domain.DetectedSelection{CurrentSpell1ID: 14, CurrentSpell2ID: 4}, true, nil)
	if err != nil {
		t.Fatalf("matchupSpellIDs() flash second error = %v", err)
	}
	if !slices.Equal(spellIDs, []int{14, 4}) {
		t.Fatalf("flash-second spell ids = %v, want [14 4]", spellIDs)
	}

	if _, err := service.matchupSpellIDs(context.Background(), "t", filters, domain.DetectedSelection{CurrentSpell1ID: 0, CurrentSpell2ID: 14}, true, nil); err == nil {
		t.Fatal("expected keep flash error for incomplete current spells")
	}
	if _, err := service.matchupSpellIDs(context.Background(), "t", filters, domain.DetectedSelection{CurrentSpell1ID: 4, CurrentSpell2ID: 4}, true, nil); err == nil {
		t.Fatal("expected keep flash error for duplicate current spells")
	}
}

func TestMatchupItemStages(t *testing.T) {
	t.Parallel()

	t.Run("non-support build", func(t *testing.T) {
		t.Parallel()

		stub := &coachlessStub{}
		stub.itemStatsFn = func(_ context.Context, _ string, req domain.ItemStatsRequest) ([]domain.ItemStat, error) {
			switch {
			case req.ItemType == 6 && len(req.ItemSlots) == 0:
				return []domain.ItemStat{{ItemID: 1055, WPAOverall: 0.5, Occurrence: 3000}}, nil
			case req.ItemType == 1 && slices.Equal(req.ItemSlots, []int{1}):
				return []domain.ItemStat{
					{ItemID: 6672, WPAOverall: 0.6, Occurrence: 3000},
					{ItemID: 3153, WPAOverall: 0.5, Occurrence: 3000},
				}, nil
			case req.ItemType == 1 && slices.Equal(req.ItemSlots, []int{2}):
				return []domain.ItemStat{
					{ItemID: 6672, WPAOverall: 0.9, Occurrence: 9000},
					{ItemID: 3031, WPAOverall: 0.55, Occurrence: 3000},
				}, nil
			case req.ItemType == 2:
				return []domain.ItemStat{{ItemID: 3006, WPAOverall: 0.5, Occurrence: 3000}}, nil
			case req.ItemType == 1 && slices.Equal(req.ItemSlots, []int{3}):
				return []domain.ItemStat{
					{ItemID: 1055, WPAOverall: 0.9, Occurrence: 9000},
					{ItemID: 3036, WPAOverall: 0.5, Occurrence: 3000},
				}, nil
			case req.ItemType == 1 && slices.Equal(req.ItemSlots, []int{4, 5, 6}):
				return []domain.ItemStat{
					{ItemID: 3036, WPAOverall: 0.9, Occurrence: 9000},
					{ItemID: 3116, WPAOverall: 0.5, Occurrence: 4000},
					{ItemID: 3089, WPAOverall: 0.5, Occurrence: 4000},
					{ItemID: 3102, WPAOverall: 0.5, Occurrence: 4000},
					{ItemID: 3135, WPAOverall: 0.5, Occurrence: 4000},
				}, nil
			default:
				return nil, fmt.Errorf("unexpected item request: %+v", req)
			}
		}

		service := newMatchupService(stub)
		filters := domain.CommonFilters{ChampionIDs: []int{145}, MatchupChampionIDs: []int{51}, Role: 3}
		blocks, warnings, err := service.matchupItemBlocks(context.Background(), "t", filters, domain.ADC, nil)
		if err != nil {
			t.Fatalf("matchupItemBlocks() error = %v", err)
		}
		if len(warnings) != 0 {
			t.Fatalf("warnings = %v, want none", warnings)
		}

		wantBlocks := []domain.ApplyItemSetBlock{
			{Type: "Starter | Early Game", ItemIDs: []int{1055}},
			{Type: "Core Build & Boots (In Order)", ItemIDs: []int{6672, 3031, 3006}},
			{Type: "3rd Item", ItemIDs: []int{3036}},
			{Type: "Late Game", ItemIDs: []int{3089, 3102, 3116}},
		}
		if !reflect.DeepEqual(blocks, wantBlocks) {
			t.Fatalf("blocks = %+v, want %+v", blocks, wantBlocks)
		}

		if len(stub.itemStatsCalls) != 6 {
			t.Fatalf("item stats calls = %d, want 6", len(stub.itemStatsCalls))
		}
		for _, call := range stub.itemStatsCalls {
			if call.CommonFilters.ChampionIDs[0] != 145 ||
				call.CommonFilters.MatchupChampionIDs[0] != 51 ||
				call.Keystone != nil || call.StarterID != nil || call.FirstPurchaseID != nil ||
				call.LoadFirstEpicPurchase {
				t.Fatalf("unexpected item request: %+v", call)
			}
		}

		first := stub.itemStatsCalls[1]
		if first.ItemType != 1 || !slices.Equal(first.ItemSlots, []int{1}) || !first.IncludeSupportItems {
			t.Fatalf("first core request = %+v, want type 1 slot [1] with support items", first)
		}
		second := stub.itemStatsCalls[2]
		if second.ItemType != 1 || second.FirstLegendaryID == nil || *second.FirstLegendaryID != 6672 || second.IncludeSupportItems {
			t.Fatalf("second core request = %+v, want first legendary 6672 without support items", second)
		}
		boots := stub.itemStatsCalls[3]
		if boots.ItemType != 2 || len(boots.ItemSlots) != 0 || boots.IncludeSupportItems {
			t.Fatalf("boots request = %+v, want type 2 without slots or support items", boots)
		}
		third := stub.itemStatsCalls[4]
		if third.FirstLegendaryID == nil || *third.FirstLegendaryID != 6672 ||
			third.SecondLegendaryID == nil || *third.SecondLegendaryID != 3031 {
			t.Fatalf("third item request = %+v, want first 6672 and second 3031", third)
		}
		late := stub.itemStatsCalls[5]
		if !slices.Equal(late.ItemSlots, []int{4, 5, 6}) ||
			late.FirstLegendaryID == nil || *late.FirstLegendaryID != 6672 ||
			late.SecondLegendaryID == nil || *late.SecondLegendaryID != 3031 {
			t.Fatalf("late game request = %+v, want slots [4 5 6] with first 6672 and second 3031", late)
		}
	})

	t.Run("support build", func(t *testing.T) {
		t.Parallel()

		stub := &coachlessStub{}
		stub.itemStatsFn = func(_ context.Context, _ string, req domain.ItemStatsRequest) ([]domain.ItemStat, error) {
			switch {
			case req.ItemType == 6:
				return []domain.ItemStat{{ItemID: 1055, WPAOverall: 0.5, Occurrence: 3000}}, nil
			case req.ItemType == 3 && slices.Equal(req.ItemSlots, []int{1}):
				return []domain.ItemStat{{ItemID: 3853, WPAOverall: 0.5, Occurrence: 3000}}, nil
			case req.ItemType == 1 && slices.Equal(req.ItemSlots, []int{2}):
				return []domain.ItemStat{{ItemID: 3031, WPAOverall: 0.5, Occurrence: 3000}}, nil
			case req.ItemType == 2:
				return []domain.ItemStat{{ItemID: 3006, WPAOverall: 0.5, Occurrence: 3000}}, nil
			case req.ItemType == 1 && slices.Equal(req.ItemSlots, []int{3}):
				return []domain.ItemStat{{ItemID: 3036, WPAOverall: 0.5, Occurrence: 3000}}, nil
			case req.ItemType == 1 && slices.Equal(req.ItemSlots, []int{4, 5, 6}):
				return []domain.ItemStat{{ItemID: 3089, WPAOverall: 0.5, Occurrence: 3000}}, nil
			default:
				return nil, fmt.Errorf("unexpected item request: %+v", req)
			}
		}

		service := newMatchupService(stub)
		filters := domain.CommonFilters{ChampionIDs: []int{145}, MatchupChampionIDs: []int{51}, Role: 4}
		blocks, _, err := service.matchupItemBlocks(context.Background(), "t", filters, domain.Support, nil)
		if err != nil {
			t.Fatalf("matchupItemBlocks() error = %v", err)
		}
		if len(blocks) != 4 || !slices.Equal(blocks[1].ItemIDs, []int{3853, 3031, 3006}) {
			t.Fatalf("support blocks = %+v, want core build starting with 3853", blocks)
		}
		first := stub.itemStatsCalls[1]
		if first.ItemType != 3 || !first.IncludeSupportItems || !slices.Equal(first.ItemSlots, []int{1}) {
			t.Fatalf("support first request = %+v, want type 3 slot [1] with support items", first)
		}
	})

	t.Run("missing boots only warns", func(t *testing.T) {
		t.Parallel()

		stub := &coachlessStub{}
		stub.itemStatsFn = func(_ context.Context, _ string, req domain.ItemStatsRequest) ([]domain.ItemStat, error) {
			switch {
			case req.ItemType == 6:
				return []domain.ItemStat{{ItemID: 1055, WPAOverall: 0.5, Occurrence: 3000}}, nil
			case req.ItemType == 2:
				return nil, nil
			default:
				id := 1000 + req.ItemType
				if len(req.ItemSlots) > 0 {
					id = 2000 + req.ItemSlots[0]
				}
				return []domain.ItemStat{{ItemID: id, WPAOverall: 0.5, Occurrence: 3000}}, nil
			}
		}

		service := newMatchupService(stub)
		filters := domain.CommonFilters{ChampionIDs: []int{145}, MatchupChampionIDs: []int{51}, Role: 3}
		blocks, warnings, err := service.matchupItemBlocks(context.Background(), "t", filters, domain.ADC, nil)
		if err != nil {
			t.Fatalf("matchupItemBlocks() error = %v", err)
		}
		if len(blocks) < 2 || len(blocks[1].ItemIDs) != 2 {
			t.Fatalf("core block = %+v, want two items without boots", blocks)
		}
		if len(warnings) == 0 {
			t.Fatal("expected missing boots warning")
		}
	})

	t.Run("empty mandatory stage fails", func(t *testing.T) {
		t.Parallel()

		stub := &coachlessStub{}
		stub.itemStatsFn = func(_ context.Context, _ string, req domain.ItemStatsRequest) ([]domain.ItemStat, error) {
			if req.ItemType == 6 {
				return nil, nil
			}
			return []domain.ItemStat{{ItemID: 1000 + req.ItemType, WPAOverall: 0.5, Occurrence: 3000}}, nil
		}

		service := newMatchupService(stub)
		filters := domain.CommonFilters{ChampionIDs: []int{145}, MatchupChampionIDs: []int{51}, Role: 3}
		if _, _, err := service.matchupItemBlocks(context.Background(), "t", filters, domain.ADC, nil); err == nil {
			t.Fatal("expected empty mandatory stage error")
		}
	})

	t.Run("optional stage error propagates", func(t *testing.T) {
		t.Parallel()

		stub := &coachlessStub{}
		stub.itemStatsFn = func(_ context.Context, _ string, req domain.ItemStatsRequest) ([]domain.ItemStat, error) {
			if req.ItemType == 2 {
				return nil, errors.New("boots stats unavailable")
			}
			return []domain.ItemStat{{ItemID: 1000 + req.ItemType, WPAOverall: 0.5, Occurrence: 3000}}, nil
		}

		service := newMatchupService(stub)
		filters := domain.CommonFilters{ChampionIDs: []int{145}, MatchupChampionIDs: []int{51}, Role: 3}
		if _, _, err := service.matchupItemBlocks(context.Background(), "t", filters, domain.ADC, nil); err == nil {
			t.Fatal("expected optional stage error")
		}
	})
}

func TestMatchupItemLowSampleSignal(t *testing.T) {
	t.Parallel()

	stub := &coachlessStub{}
	stub.itemStatsFn = func(_ context.Context, _ string, req domain.ItemStatsRequest) ([]domain.ItemStat, error) {
		id := 1000 + req.ItemType
		if len(req.ItemSlots) > 0 {
			id = 2000 + req.ItemSlots[0]
		}
		return []domain.ItemStat{{ItemID: id, WPAOverall: 0.5, Occurrence: 999}}, nil
	}

	service := newMatchupService(stub)
	filters := domain.CommonFilters{ChampionIDs: []int{145}, MatchupChampionIDs: []int{51}, Role: 3}
	var lowSample bool
	if _, _, err := service.matchupItemBlocks(context.Background(), "t", filters, domain.ADC, &lowSample); err != nil {
		t.Fatalf("matchupItemBlocks() error = %v", err)
	}
	if !lowSample {
		t.Fatal("expected low-sample signal")
	}
}

func TestRecommendMatchupUsesOnlyEnabledComponents(t *testing.T) {
	t.Parallel()

	stub := &coachlessStub{}
	setValidRuneStubs(stub)
	stub.spellStatsFn = func(context.Context, string, domain.SummonerSpellStatsRequest) ([]domain.SummonerSpellStat, error) {
		return []domain.SummonerSpellStat{{SummonerSpell: 4, WPAOverall: 0.5, Occurrence: 3000}}, nil
	}
	stub.itemStatsFn = func(_ context.Context, _ string, req domain.ItemStatsRequest) ([]domain.ItemStat, error) {
		if req.ItemType == 2 {
			return nil, nil
		}
		id := 1000 + req.ItemType
		if len(req.ItemSlots) > 0 {
			id = 2000 + req.ItemSlots[0]
		}
		return []domain.ItemStat{{ItemID: id, WPAOverall: 0.5, Occurrence: 3000}}, nil
	}

	service := newMatchupService(stub)
	filters := domain.CommonFilters{ChampionIDs: []int{145}, MatchupChampionIDs: []int{51}, Role: 3}
	selection := domain.DetectedSelection{ChampionID: 145, Position: domain.ADC}
	recommendation, err := service.recommendMatchup(context.Background(), "t", filters, selection, SyncRequest{
		ApplyRunes: true,
		ApplyItems: true,
	})
	if err != nil {
		t.Fatalf("recommendMatchup() error = %v", err)
	}
	if len(recommendation.runePage.SelectedPerkIDs) != 9 {
		t.Fatalf("rune page = %+v, want nine perks", recommendation.runePage)
	}
	if len(recommendation.itemBlocks) == 0 {
		t.Fatal("expected item blocks")
	}
	if len(stub.spellStatsCalls) != 0 {
		t.Fatalf("spell stats calls = %d, want 0", len(stub.spellStatsCalls))
	}
	if len(recommendation.warnings) == 0 {
		t.Fatal("expected optional stage warnings")
	}

	if _, err := service.recommendMatchup(context.Background(), "t", filters, selection, SyncRequest{ApplyRunes: true, ApplyItems: true, ApplySpells: true}); err == nil {
		t.Fatal("expected spells error from stub with no partner")
	}
}
