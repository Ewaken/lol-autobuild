package autobuild

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/controlado/lol-autobuild/internal/autobuild/domain"
)

// matchupMinOccurrence prefers frequent Coachless samples; rankMatchupCandidates
// falls back to low-sample rows when none reaches it. It is a technical floor,
// not a Coachless-validated threshold.
const matchupMinOccurrence = 1000

const flashSummonerSpellID = 4

type matchupCandidate struct {
	ID         int
	WPAOverall float64
	Occurrence int
}

func rankMatchupCandidates(candidates []matchupCandidate) []matchupCandidate {
	reliable := make([]matchupCandidate, 0, len(candidates))
	valid := make([]matchupCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.ID <= 0 || candidate.Occurrence <= 0 {
			continue
		}
		if math.IsNaN(candidate.WPAOverall) || math.IsInf(candidate.WPAOverall, 0) {
			continue
		}
		valid = append(valid, candidate)
		if candidate.Occurrence >= matchupMinOccurrence {
			reliable = append(reliable, candidate)
		}
	}
	// Coachless prefers >= matchupMinOccurrence but falls back to low-sample rows.
	ranked := reliable
	if len(ranked) == 0 {
		ranked = valid
	}

	slices.SortFunc(ranked, func(a, b matchupCandidate) int {
		if byWPA := cmp.Compare(b.WPAOverall, a.WPAOverall); byWPA != 0 {
			return byWPA
		}
		if byOccurrence := cmp.Compare(b.Occurrence, a.Occurrence); byOccurrence != 0 {
			return byOccurrence
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return ranked
}

func runeCandidates(stats []domain.RuneStat) []matchupCandidate {
	candidates := make([]matchupCandidate, 0, len(stats))
	for _, stat := range stats {
		candidates = append(candidates, matchupCandidate{ID: stat.Rune, WPAOverall: stat.WPAOverall, Occurrence: stat.Occurrence})
	}
	return candidates
}

func spellCandidates(stats []domain.SummonerSpellStat) []matchupCandidate {
	candidates := make([]matchupCandidate, 0, len(stats))
	for _, stat := range stats {
		candidates = append(candidates, matchupCandidate{ID: stat.SummonerSpell, WPAOverall: stat.WPAOverall, Occurrence: stat.Occurrence})
	}
	return candidates
}

func itemCandidates(stats []domain.ItemStat) []matchupCandidate {
	candidates := make([]matchupCandidate, 0, len(stats))
	for _, stat := range stats {
		candidates = append(candidates, matchupCandidate{ID: stat.ItemID, WPAOverall: stat.WPAOverall, Occurrence: stat.Occurrence})
	}
	return candidates
}

func bestItemID(stats []domain.ItemStat, used map[int]struct{}) (int, bool, bool) {
	for _, candidate := range rankMatchupCandidates(itemCandidates(stats)) {
		if _, taken := used[candidate.ID]; taken {
			continue
		}
		return candidate.ID, true, candidate.Occurrence < matchupMinOccurrence
	}
	return 0, false, false
}

func noteLowSample(lowSample *bool, isLow bool) {
	if lowSample != nil && isLow {
		*lowSample = true
	}
}

func firstID(candidates []matchupCandidate) (int, bool) {
	if len(candidates) == 0 {
		return 0, false
	}
	return candidates[0].ID, true
}

func (s *syncService) matchupRunePage(ctx context.Context, token string, filters domain.CommonFilters, lowSample *bool) (domain.RunePage, error) {
	keystones, err := s.deps.Coachless.GetKeystoneData(ctx, token, domain.KeystoneRequest{CommonFilters: filters})
	if err != nil {
		return domain.RunePage{}, fmt.Errorf("matchup keystone stats: %w", err)
	}

	var keystone matchupCandidate
	foundKeystone := false
	for _, candidate := range rankMatchupCandidates(runeCandidates(keystones)) {
		if _, ok := domain.RuneStyleForKeystone(candidate.ID); ok {
			keystone = candidate
			foundKeystone = true
			break
		}
	}
	if !foundKeystone {
		return domain.RunePage{}, errors.New("matchup keystone stats: no reliable keystone available")
	}
	noteLowSample(lowSample, keystone.Occurrence < matchupMinOccurrence)
	primaryStyle, _ := domain.RuneStyleForKeystone(keystone.ID)

	trees, err := s.deps.Coachless.GetSecondaryTreePlaycount(ctx, token, domain.SecondaryTreePlaycountRequest{
		CommonFilters: filters,
		Tree:          primaryStyle,
		Keystone:      keystone.ID,
	})
	if err != nil {
		return domain.RunePage{}, fmt.Errorf("matchup secondary tree stats: %w", err)
	}
	secondaryTrees := make([]domain.RuneTreePlaycount, 0, len(trees))
	for _, tree := range trees {
		if !domain.IsStyle(tree.Tree) || tree.Tree == primaryStyle {
			continue
		}
		// Coachless reports secondary tree occurrence as a percentage, not a match count.
		if math.IsNaN(tree.Occurrence) || math.IsInf(tree.Occurrence, 0) || tree.Occurrence <= 0 {
			continue
		}
		secondaryTrees = append(secondaryTrees, tree)
	}
	if len(secondaryTrees) == 0 {
		return domain.RunePage{}, errors.New("matchup secondary tree stats: no reliable secondary tree available")
	}
	slices.SortFunc(secondaryTrees, func(a, b domain.RuneTreePlaycount) int {
		if byOccurrence := cmp.Compare(b.Occurrence, a.Occurrence); byOccurrence != 0 {
			return byOccurrence
		}
		return cmp.Compare(a.Tree, b.Tree)
	})
	secondaryStyle := secondaryTrees[0].Tree

	primaryRows, err := s.deps.Coachless.GetRuneStatsForKeystoneAndTree(ctx, token, domain.RuneStatsRequest{
		CommonFilters: filters,
		Keystone:      keystone.ID,
		MainTree:      primaryStyle,
		TreeToLoad:    primaryStyle,
	})
	if err != nil {
		return domain.RunePage{}, fmt.Errorf("matchup primary rune stats: %w", err)
	}
	secondaryRows, err := s.deps.Coachless.GetRuneStatsForKeystoneAndTree(ctx, token, domain.RuneStatsRequest{
		CommonFilters: filters,
		Keystone:      keystone.ID,
		MainTree:      primaryStyle,
		TreeToLoad:    secondaryStyle,
	})
	if err != nil {
		return domain.RunePage{}, fmt.Errorf("matchup secondary rune stats: %w", err)
	}
	shards, err := s.deps.Coachless.GetShardStatsForKeystoneAndTree(ctx, token, domain.ShardStatsRequest{
		CommonFilters: filters,
		Keystone:      keystone.ID,
	})
	if err != nil {
		return domain.RunePage{}, fmt.Errorf("matchup shard stats: %w", err)
	}

	perkIDs := []int{keystone.ID}
	for rowIndex, row := range [][]domain.RuneStat{primaryRows.RowOnes, primaryRows.RowTwos, primaryRows.RowThrees} {
		ranked := rankMatchupCandidates(runeCandidates(row))
		id, ok := firstID(ranked)
		if !ok {
			return domain.RunePage{}, fmt.Errorf("matchup primary rune stats: row %d has no reliable rune", rowIndex+1)
		}
		noteLowSample(lowSample, ranked[0].Occurrence < matchupMinOccurrence)
		perkIDs = append(perkIDs, id)
	}

	type secondaryPick struct {
		row       int
		candidate matchupCandidate
	}
	picks := make([]secondaryPick, 0, 3)
	for rowIndex, row := range [][]domain.RuneStat{secondaryRows.RowOnes, secondaryRows.RowTwos, secondaryRows.RowThrees} {
		ranked := rankMatchupCandidates(runeCandidates(row))
		if len(ranked) == 0 {
			continue
		}
		noteLowSample(lowSample, ranked[0].Occurrence < matchupMinOccurrence)
		picks = append(picks, secondaryPick{row: rowIndex, candidate: ranked[0]})
	}
	if len(picks) < 2 {
		return domain.RunePage{}, errors.New("matchup secondary rune stats: fewer than two reliable rows available")
	}
	slices.SortFunc(picks, func(a, b secondaryPick) int {
		if byWPA := cmp.Compare(b.candidate.WPAOverall, a.candidate.WPAOverall); byWPA != 0 {
			return byWPA
		}
		if byOccurrence := cmp.Compare(b.candidate.Occurrence, a.candidate.Occurrence); byOccurrence != 0 {
			return byOccurrence
		}
		return cmp.Compare(a.candidate.ID, b.candidate.ID)
	})
	picks = picks[:2]
	slices.SortFunc(picks, func(a, b secondaryPick) int { return cmp.Compare(a.row, b.row) })
	for _, pick := range picks {
		perkIDs = append(perkIDs, pick.candidate.ID)
	}

	seenRunes := make(map[int]struct{}, len(perkIDs))
	for _, id := range perkIDs {
		if _, duplicated := seenRunes[id]; duplicated {
			return domain.RunePage{}, fmt.Errorf("matchup rune stats: duplicate rune %d", id)
		}
		seenRunes[id] = struct{}{}
	}

	for _, row := range [][]domain.RuneStat{shards.Offense, shards.Flex, shards.Defense} {
		ranked := rankMatchupCandidates(runeCandidates(row))
		id, ok := firstID(ranked)
		if !ok {
			return domain.RunePage{}, errors.New("matchup shard stats: a shard category has no reliable shard")
		}
		noteLowSample(lowSample, ranked[0].Occurrence < matchupMinOccurrence)
		perkIDs = append(perkIDs, id)
	}

	return domain.RunePage{
		PrimaryStyleID:  primaryStyle,
		SubStyleID:      secondaryStyle,
		SelectedPerkIDs: perkIDs,
	}, nil
}

func (s *syncService) bestSpellID(ctx context.Context, token string, filters domain.CommonFilters, pairedSpell *int, excluded int, lowSample *bool) (int, error) {
	stats, err := s.deps.Coachless.GetSummonerSpellStats(ctx, token, domain.SummonerSpellStatsRequest{
		CommonFilters: filters,
		PairedSpell:   pairedSpell,
	})
	if err != nil {
		return 0, fmt.Errorf("matchup summoner spell stats: %w", err)
	}
	for _, candidate := range rankMatchupCandidates(spellCandidates(stats)) {
		if candidate.ID == excluded {
			continue
		}
		noteLowSample(lowSample, candidate.Occurrence < matchupMinOccurrence)
		return candidate.ID, nil
	}
	return 0, errors.New("matchup summoner spell stats: no reliable summoner spell available")
}

func (s *syncService) matchupSpellIDs(ctx context.Context, token string, filters domain.CommonFilters, selection domain.DetectedSelection, keepFlash bool, lowSample *bool) ([]int, error) {
	if keepFlash {
		spell1ID, spell2ID := selection.CurrentSpell1ID, selection.CurrentSpell2ID
		if spell1ID <= 0 || spell2ID <= 0 || spell1ID == spell2ID {
			return nil, errors.New("matchup summoner spell stats: current summoner spells are unavailable while keepFlash is enabled")
		}
		if spell1ID == flashSummonerSpellID || spell2ID == flashSummonerSpellID {
			paired := flashSummonerSpellID
			partnerID, err := s.bestSpellID(ctx, token, filters, &paired, flashSummonerSpellID, lowSample)
			if err != nil {
				return nil, err
			}
			if spell1ID == flashSummonerSpellID {
				return []int{flashSummonerSpellID, partnerID}, nil
			}
			return []int{partnerID, flashSummonerSpellID}, nil
		}
	}

	firstSpellID, err := s.bestSpellID(ctx, token, filters, nil, 0, lowSample)
	if err != nil {
		return nil, err
	}
	partnerID, err := s.bestSpellID(ctx, token, filters, &firstSpellID, firstSpellID, lowSample)
	if err != nil {
		return nil, err
	}
	return []int{firstSpellID, partnerID}, nil
}

func (s *syncService) matchupItemBlocks(ctx context.Context, token string, filters domain.CommonFilters, position domain.Position, lowSample *bool) ([]domain.ApplyItemSetBlock, []string, error) {
	load := func(req domain.ItemStatsRequest) ([]domain.ItemStat, error) {
		req.CommonFilters = filters
		stats, err := s.deps.Coachless.GetItemStats(ctx, token, req)
		if err != nil {
			return nil, fmt.Errorf("matchup item stats: %w", err)
		}
		return stats, nil
	}

	used := map[int]struct{}{}
	starterStats, err := load(domain.ItemStatsRequest{ItemType: 6})
	if err != nil {
		return nil, nil, err
	}
	starterID, ok, low := bestItemID(starterStats, used)
	if !ok {
		return nil, nil, errors.New("matchup item stats: no reliable starter item available")
	}
	noteLowSample(lowSample, low)
	used[starterID] = struct{}{}

	firstType := 1
	if position.IsSupport() {
		firstType = 3
	}
	firstStats, err := load(domain.ItemStatsRequest{
		ItemType:            firstType,
		ItemSlots:           []int{1},
		IncludeSupportItems: true,
	})
	if err != nil {
		return nil, nil, err
	}
	firstLegendaryID, ok, low := bestItemID(firstStats, used)
	if !ok {
		return nil, nil, errors.New("matchup item stats: no reliable first core item available")
	}
	noteLowSample(lowSample, low)
	used[firstLegendaryID] = struct{}{}

	secondStats, err := load(domain.ItemStatsRequest{
		ItemType:         1,
		ItemSlots:        []int{2},
		FirstLegendaryID: &firstLegendaryID,
	})
	if err != nil {
		return nil, nil, err
	}
	secondLegendaryID, ok, low := bestItemID(secondStats, used)
	if !ok {
		return nil, nil, errors.New("matchup item stats: no reliable second core item available")
	}
	noteLowSample(lowSample, low)
	used[secondLegendaryID] = struct{}{}

	var warnings []string
	bootsStats, err := load(domain.ItemStatsRequest{ItemType: 2})
	if err != nil {
		return nil, nil, err
	}
	bootsID, hasBoots, low := bestItemID(bootsStats, used)
	if hasBoots {
		noteLowSample(lowSample, low)
		used[bootsID] = struct{}{}
	} else {
		warnings = append(warnings, "matchup item stats: no reliable boots item was available")
	}

	thirdStats, err := load(domain.ItemStatsRequest{
		ItemType:          1,
		ItemSlots:         []int{3},
		FirstLegendaryID:  &firstLegendaryID,
		SecondLegendaryID: &secondLegendaryID,
	})
	if err != nil {
		return nil, nil, err
	}
	thirdID, ok, low := bestItemID(thirdStats, used)
	if !ok {
		return nil, nil, errors.New("matchup item stats: no reliable third item available")
	}
	noteLowSample(lowSample, low)
	used[thirdID] = struct{}{}

	lateStats, err := load(domain.ItemStatsRequest{
		ItemType:          1,
		ItemSlots:         []int{4, 5, 6},
		FirstLegendaryID:  &firstLegendaryID,
		SecondLegendaryID: &secondLegendaryID,
	})
	if err != nil {
		return nil, nil, err
	}
	lateIDs := make([]int, 0, 3)
	for _, candidate := range rankMatchupCandidates(itemCandidates(lateStats)) {
		if _, taken := used[candidate.ID]; taken {
			continue
		}
		noteLowSample(lowSample, candidate.Occurrence < matchupMinOccurrence)
		used[candidate.ID] = struct{}{}
		lateIDs = append(lateIDs, candidate.ID)
		if len(lateIDs) == 3 {
			break
		}
	}
	if len(lateIDs) == 0 {
		warnings = append(warnings, "matchup item stats: no reliable late game item was available")
	}

	coreIDs := []int{firstLegendaryID, secondLegendaryID}
	if hasBoots {
		coreIDs = append(coreIDs, bootsID)
	}
	blocks := []domain.ApplyItemSetBlock{
		{Type: "Starter | Early Game", ItemIDs: []int{starterID}},
		{Type: "Core Build & Boots (In Order)", ItemIDs: coreIDs},
		{Type: "3rd Item", ItemIDs: []int{thirdID}},
	}
	if len(lateIDs) > 0 {
		blocks = append(blocks, domain.ApplyItemSetBlock{Type: "Late Game", ItemIDs: lateIDs})
	}
	return blocks, warnings, nil
}

type matchupRecommendation struct {
	runePage   domain.RunePage
	spellIDs   []int
	itemBlocks []domain.ApplyItemSetBlock
	warnings   []string
}

func (s *syncService) recommendMatchup(ctx context.Context, token string, filters domain.CommonFilters, selection domain.DetectedSelection, req SyncRequest) (matchupRecommendation, error) {
	if len(filters.MatchupChampionIDs) != 1 {
		return matchupRecommendation{}, errors.New("matchup recommendation requires exactly one enemy champion")
	}

	var recommendation matchupRecommendation
	var lowSample bool
	if req.ApplyRunes {
		page, err := s.matchupRunePage(ctx, token, filters, &lowSample)
		if err != nil {
			return matchupRecommendation{}, err
		}
		recommendation.runePage = page
	}
	if req.ApplySpells {
		spellIDs, err := s.matchupSpellIDs(ctx, token, filters, selection, req.KeepFlash, &lowSample)
		if err != nil {
			return matchupRecommendation{}, err
		}
		recommendation.spellIDs = spellIDs
	}
	if req.ApplyItems {
		blocks, warnings, err := s.matchupItemBlocks(ctx, token, filters, selection.Position, &lowSample)
		if err != nil {
			return matchupRecommendation{}, err
		}
		recommendation.itemBlocks = blocks
		recommendation.warnings = warnings
	}
	if lowSample {
		recommendation.warnings = append(recommendation.warnings, MatchupLowSampleWarning)
	}
	return recommendation, nil
}
