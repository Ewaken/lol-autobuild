package autobuild

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"

	"github.com/controlado/lol-autobuild/internal/autobuild/domain"
)

// matchupMinOccurrence prefers frequent Coachless samples; rankMatchupCandidates
// falls back to low-sample rows when none reaches it. It is a technical floor,
// not a Coachless-validated threshold.
const matchupMinOccurrence = 1000

const flashSummonerSpellID = 4

// Matchup stage ranks encode the order of the former sequential flow: when
// several stages fail, the lowest rank wins so warnings and fallbacks stay
// deterministic. Keep new stages in dependency order.
const (
	matchupRankKeystone = iota + 1
	matchupRankSecondaryTree
	matchupRankPrimaryRunes
	matchupRankSecondaryRunes
	matchupRankShards
	matchupRankPrimarySpell
	matchupRankPartnerSpell
	matchupRankStarterItem
	matchupRankFirstCoreItem
	matchupRankSecondCoreItem
	matchupRankBoots
	matchupRankThirdItem
	matchupRankLateGame
)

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

func (s *syncService) matchupRunePageRun(runner *matchupRunner, token string, filters domain.CommonFilters, lowSample *bool) (domain.RunePage, error) {
	var keystones []domain.RuneStat
	if err := runner.call(matchupRankKeystone, func(ctx context.Context) error {
		stats, err := s.deps.Coachless.GetKeystoneData(ctx, token, domain.KeystoneRequest{CommonFilters: filters})
		if err != nil {
			return fmt.Errorf("matchup keystone stats: %w", err)
		}
		keystones = stats
		return nil
	}); err != nil {
		return domain.RunePage{}, err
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
		return domain.RunePage{}, runner.fail(matchupRankKeystone, errors.New("matchup keystone stats: no reliable keystone available"))
	}
	noteLowSample(lowSample, keystone.Occurrence < matchupMinOccurrence)
	primaryStyle, _ := domain.RuneStyleForKeystone(keystone.ID)

	var (
		trees       []domain.RuneTreePlaycount
		treeErr     error
		primaryRows domain.RuneStatsByRow
		primaryErr  error
		shards      domain.ShardStats
		shardErr    error
	)

	var levelTwo sync.WaitGroup
	levelTwo.Add(3)
	go func() {
		defer levelTwo.Done()
		treeErr = runner.call(matchupRankSecondaryTree, func(ctx context.Context) error {
			stats, err := s.deps.Coachless.GetSecondaryTreePlaycount(ctx, token, domain.SecondaryTreePlaycountRequest{
				CommonFilters: filters,
				Tree:          primaryStyle,
				Keystone:      keystone.ID,
			})
			if err != nil {
				return fmt.Errorf("matchup secondary tree stats: %w", err)
			}
			trees = stats
			return nil
		})
	}()
	go func() {
		defer levelTwo.Done()
		primaryErr = runner.call(matchupRankPrimaryRunes, func(ctx context.Context) error {
			rows, err := s.deps.Coachless.GetRuneStatsForKeystoneAndTree(ctx, token, domain.RuneStatsRequest{
				CommonFilters: filters,
				Keystone:      keystone.ID,
				MainTree:      primaryStyle,
				TreeToLoad:    primaryStyle,
			})
			if err != nil {
				return fmt.Errorf("matchup primary rune stats: %w", err)
			}
			primaryRows = rows
			return nil
		})
	}()
	go func() {
		defer levelTwo.Done()
		shardErr = runner.call(matchupRankShards, func(ctx context.Context) error {
			stats, err := s.deps.Coachless.GetShardStatsForKeystoneAndTree(ctx, token, domain.ShardStatsRequest{
				CommonFilters: filters,
				Keystone:      keystone.ID,
			})
			if err != nil {
				return fmt.Errorf("matchup shard stats: %w", err)
			}
			shards = stats
			return nil
		})
	}()
	levelTwo.Wait()

	if treeErr != nil {
		return domain.RunePage{}, treeErr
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
		return domain.RunePage{}, runner.fail(matchupRankSecondaryTree, errors.New("matchup secondary tree stats: no reliable secondary tree available"))
	}
	slices.SortFunc(secondaryTrees, func(a, b domain.RuneTreePlaycount) int {
		if byOccurrence := cmp.Compare(b.Occurrence, a.Occurrence); byOccurrence != 0 {
			return byOccurrence
		}
		return cmp.Compare(a.Tree, b.Tree)
	})
	secondaryStyle := secondaryTrees[0].Tree

	if primaryErr != nil {
		return domain.RunePage{}, primaryErr
	}

	var secondaryRows domain.RuneStatsByRow
	secondaryErr := runner.call(matchupRankSecondaryRunes, func(ctx context.Context) error {
		rows, err := s.deps.Coachless.GetRuneStatsForKeystoneAndTree(ctx, token, domain.RuneStatsRequest{
			CommonFilters: filters,
			Keystone:      keystone.ID,
			MainTree:      primaryStyle,
			TreeToLoad:    secondaryStyle,
		})
		if err != nil {
			return fmt.Errorf("matchup secondary rune stats: %w", err)
		}
		secondaryRows = rows
		return nil
	})
	if secondaryErr != nil {
		return domain.RunePage{}, secondaryErr
	}
	if shardErr != nil {
		return domain.RunePage{}, shardErr
	}

	perkIDs := []int{keystone.ID}
	for rowIndex, row := range [][]domain.RuneStat{primaryRows.RowOnes, primaryRows.RowTwos, primaryRows.RowThrees} {
		ranked := rankMatchupCandidates(runeCandidates(row))
		id, ok := firstID(ranked)
		if !ok {
			return domain.RunePage{}, runner.fail(matchupRankPrimaryRunes, fmt.Errorf("matchup primary rune stats: row %d has no reliable rune", rowIndex+1))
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
		return domain.RunePage{}, runner.fail(matchupRankSecondaryRunes, errors.New("matchup secondary rune stats: fewer than two reliable rows available"))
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
			return domain.RunePage{}, runner.fail(matchupRankSecondaryRunes, fmt.Errorf("matchup rune stats: duplicate rune %d", id))
		}
		seenRunes[id] = struct{}{}
	}

	for _, row := range [][]domain.RuneStat{shards.Offense, shards.Flex, shards.Defense} {
		ranked := rankMatchupCandidates(runeCandidates(row))
		id, ok := firstID(ranked)
		if !ok {
			return domain.RunePage{}, runner.fail(matchupRankShards, errors.New("matchup shard stats: a shard category has no reliable shard"))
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

func (s *syncService) bestSpellIDRun(runner *matchupRunner, rank int, token string, filters domain.CommonFilters, pairedSpell *int, excluded int, lowSample *bool) (int, error) {
	var stats []domain.SummonerSpellStat
	if err := runner.call(rank, func(ctx context.Context) error {
		got, err := s.deps.Coachless.GetSummonerSpellStats(ctx, token, domain.SummonerSpellStatsRequest{
			CommonFilters: filters,
			PairedSpell:   pairedSpell,
		})
		if err != nil {
			return fmt.Errorf("matchup summoner spell stats: %w", err)
		}
		stats = got
		return nil
	}); err != nil {
		return 0, err
	}
	for _, candidate := range rankMatchupCandidates(spellCandidates(stats)) {
		if candidate.ID == excluded {
			continue
		}
		noteLowSample(lowSample, candidate.Occurrence < matchupMinOccurrence)
		return candidate.ID, nil
	}
	return 0, runner.fail(rank, errors.New("matchup summoner spell stats: no reliable summoner spell available"))
}

func (s *syncService) matchupSpellIDsRun(runner *matchupRunner, token string, filters domain.CommonFilters, selection domain.DetectedSelection, keepFlash bool, lowSample *bool) ([]int, error) {
	if keepFlash {
		spell1ID, spell2ID := selection.CurrentSpell1ID, selection.CurrentSpell2ID
		if spell1ID <= 0 || spell2ID <= 0 || spell1ID == spell2ID {
			return nil, runner.fail(matchupRankPrimarySpell, errors.New("matchup summoner spell stats: current summoner spells are unavailable while keepFlash is enabled"))
		}
		if spell1ID == flashSummonerSpellID || spell2ID == flashSummonerSpellID {
			paired := flashSummonerSpellID
			partnerID, err := s.bestSpellIDRun(runner, matchupRankPrimarySpell, token, filters, &paired, flashSummonerSpellID, lowSample)
			if err != nil {
				return nil, err
			}
			if spell1ID == flashSummonerSpellID {
				return []int{flashSummonerSpellID, partnerID}, nil
			}
			return []int{partnerID, flashSummonerSpellID}, nil
		}
	}

	firstSpellID, err := s.bestSpellIDRun(runner, matchupRankPrimarySpell, token, filters, nil, 0, lowSample)
	if err != nil {
		return nil, err
	}
	partnerID, err := s.bestSpellIDRun(runner, matchupRankPartnerSpell, token, filters, &firstSpellID, firstSpellID, lowSample)
	if err != nil {
		return nil, err
	}
	return []int{firstSpellID, partnerID}, nil
}

func (s *syncService) matchupItemBlocksRun(runner *matchupRunner, token string, filters domain.CommonFilters, position domain.Position, lowSample *bool) ([]domain.ApplyItemSetBlock, []string, error) {
	load := func(rank int, req domain.ItemStatsRequest) ([]domain.ItemStat, error) {
		var stats []domain.ItemStat
		err := runner.call(rank, func(ctx context.Context) error {
			req.CommonFilters = filters
			got, err := s.deps.Coachless.GetItemStats(ctx, token, req)
			if err != nil {
				return fmt.Errorf("matchup item stats: %w", err)
			}
			stats = got
			return nil
		})
		return stats, err
	}

	firstType := 1
	if position.IsSupport() {
		firstType = 3
	}

	var (
		starterStats []domain.ItemStat
		starterErr   error
		firstStats   []domain.ItemStat
		firstErr     error
		bootsStats   []domain.ItemStat
		bootsErr     error
	)

	var levelOne sync.WaitGroup
	levelOne.Add(3)
	go func() {
		defer levelOne.Done()
		starterStats, starterErr = load(matchupRankStarterItem, domain.ItemStatsRequest{ItemType: 6})
	}()
	go func() {
		defer levelOne.Done()
		firstStats, firstErr = load(matchupRankFirstCoreItem, domain.ItemStatsRequest{
			ItemType:            firstType,
			ItemSlots:           []int{1},
			IncludeSupportItems: true,
		})
	}()
	go func() {
		defer levelOne.Done()
		bootsStats, bootsErr = load(matchupRankBoots, domain.ItemStatsRequest{ItemType: 2})
	}()
	levelOne.Wait()

	used := map[int]struct{}{}
	if starterErr != nil {
		return nil, nil, starterErr
	}
	starterID, ok, low := bestItemID(starterStats, used)
	if !ok {
		return nil, nil, runner.fail(matchupRankStarterItem, errors.New("matchup item stats: no reliable starter item available"))
	}
	noteLowSample(lowSample, low)
	used[starterID] = struct{}{}

	if firstErr != nil {
		return nil, nil, firstErr
	}
	firstLegendaryID, ok, low := bestItemID(firstStats, used)
	if !ok {
		return nil, nil, runner.fail(matchupRankFirstCoreItem, errors.New("matchup item stats: no reliable first core item available"))
	}
	noteLowSample(lowSample, low)
	used[firstLegendaryID] = struct{}{}

	secondStats, secondErr := load(matchupRankSecondCoreItem, domain.ItemStatsRequest{
		ItemType:         1,
		ItemSlots:        []int{2},
		FirstLegendaryID: &firstLegendaryID,
	})
	if secondErr != nil {
		return nil, nil, secondErr
	}
	secondLegendaryID, ok, low := bestItemID(secondStats, used)
	if !ok {
		return nil, nil, runner.fail(matchupRankSecondCoreItem, errors.New("matchup item stats: no reliable second core item available"))
	}
	noteLowSample(lowSample, low)
	used[secondLegendaryID] = struct{}{}

	var warnings []string
	if bootsErr != nil {
		return nil, nil, bootsErr
	}
	bootsID, hasBoots, low := bestItemID(bootsStats, used)
	if hasBoots {
		noteLowSample(lowSample, low)
		used[bootsID] = struct{}{}
	} else {
		warnings = append(warnings, "matchup item stats: no reliable boots item was available")
	}

	var (
		thirdStats []domain.ItemStat
		thirdErr   error
		lateStats  []domain.ItemStat
		lateErr    error
	)

	var levelThree sync.WaitGroup
	levelThree.Add(2)
	go func() {
		defer levelThree.Done()
		thirdStats, thirdErr = load(matchupRankThirdItem, domain.ItemStatsRequest{
			ItemType:          1,
			ItemSlots:         []int{3},
			FirstLegendaryID:  &firstLegendaryID,
			SecondLegendaryID: &secondLegendaryID,
		})
	}()
	go func() {
		defer levelThree.Done()
		lateStats, lateErr = load(matchupRankLateGame, domain.ItemStatsRequest{
			ItemType:          1,
			ItemSlots:         []int{4, 5, 6},
			FirstLegendaryID:  &firstLegendaryID,
			SecondLegendaryID: &secondLegendaryID,
		})
	}()
	levelThree.Wait()

	if thirdErr != nil {
		return nil, nil, thirdErr
	}
	thirdID, ok, low := bestItemID(thirdStats, used)
	if !ok {
		return nil, nil, runner.fail(matchupRankThirdItem, errors.New("matchup item stats: no reliable third item available"))
	}
	noteLowSample(lowSample, low)
	used[thirdID] = struct{}{}

	if lateErr != nil {
		return nil, nil, lateErr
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

	runner := newMatchupRunner(ctx)
	var (
		wg             sync.WaitGroup
		runePage       domain.RunePage
		spellIDs       []int
		itemBlocks     []domain.ApplyItemSetBlock
		itemWarnings   []string
		runeLowSample  bool
		spellLowSample bool
		itemLowSample  bool
		runeErr        error
		spellErr       error
		itemErr        error
	)

	if req.ApplyRunes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runePage, runeErr = s.matchupRunePageRun(runner, token, filters, &runeLowSample)
		}()
	}
	if req.ApplySpells {
		wg.Add(1)
		go func() {
			defer wg.Done()
			spellIDs, spellErr = s.matchupSpellIDsRun(runner, token, filters, selection, req.KeepFlash, &spellLowSample)
		}()
	}
	if req.ApplyItems {
		wg.Add(1)
		go func() {
			defer wg.Done()
			itemBlocks, itemWarnings, itemErr = s.matchupItemBlocksRun(runner, token, filters, selection.Position, &itemLowSample)
		}()
	}
	wg.Wait()

	if err := runner.result(); err != nil {
		return matchupRecommendation{}, err
	}
	for _, err := range []error{runeErr, spellErr, itemErr} {
		if err != nil {
			return matchupRecommendation{}, err
		}
	}

	recommendation := matchupRecommendation{
		runePage:   runePage,
		spellIDs:   spellIDs,
		itemBlocks: itemBlocks,
		warnings:   itemWarnings,
	}
	if runeLowSample || spellLowSample || itemLowSample {
		recommendation.warnings = append(recommendation.warnings, MatchupLowSampleWarning)
	}
	return recommendation, nil
}
