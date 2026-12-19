package autobuild

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/controlado/lol-autobuild/internal/autobuild/domain"
)

func (s *syncService) Sync(ctx context.Context, req SyncRequest) (SyncResult, error) {
	started := time.Now()
	result, err := s.sync(ctx, req)

	event := log.Info().
		Dur("duration", time.Since(started)).
		Str("source", result.RecommendationSource).
		Strs("warnings", result.Warnings)
	if result.MatchupChampionID > 0 {
		event = event.Int("matchup_champion_id", result.MatchupChampionID)
	}
	if err != nil {
		event = event.Err(err)
	}
	event.Msg("sync finished")

	return result, err
}

func (s *syncService) sync(ctx context.Context, req SyncRequest) (SyncResult, error) {
	requestedMatchupIDs := distinctPositiveIDs(req.MatchupChampionIDs)
	if len(requestedMatchupIDs) > domain.MaxMatchupChampionIDs {
		return SyncResult{}, fmt.Errorf("too many matchup champions requested: %d (max %d)", len(requestedMatchupIDs), domain.MaxMatchupChampionIDs)
	}

	stage := time.Now()
	selection, err := s.deps.LCU.DetectSelection(ctx)
	logSyncStage("detect_selection", stage, err)
	if err != nil {
		return SyncResult{}, fmt.Errorf("detect local selection: %w", err)
	}

	accessToken, err := s.deps.Tokens.AccessToken(ctx)
	if err != nil {
		return SyncResult{}, fmt.Errorf("get access token: %w", err)
	}

	tokenClaims, err := s.deps.Tokens.Claims(ctx)
	if err != nil {
		return SyncResult{}, fmt.Errorf("get token claims: %w", err)
	}

	stage = time.Now()
	patches, err := s.deps.Coachless.GetPatches(ctx, accessToken)
	logSyncStage("get_patches", stage, err)
	if err != nil {
		return SyncResult{}, fmt.Errorf("get patches: %w", err)
	}

	patchFilter, patchLabel, patchWarnings, err := resolvePatch(
		req.Patch,
		req.PatchAdditionsMode,
		req.PatchAdditions,
		patches,
		tokenClaims.IsSubscribed(),
	)
	if err != nil {
		return SyncResult{}, err
	}

	leagueTiers, err := resolveLeagueTierPreset(req.LeagueTierPreset)
	if err != nil {
		return SyncResult{}, err
	}

	regions, err := NormalizeCoachlessRegions(req.Regions)
	if err != nil {
		return SyncResult{}, err
	}

	filters := domain.CommonFilters{
		Patch:       patchFilter,
		ChampionIDs: []int{selection.ChampionID},
		LeagueTiers: leagueTiers,
		Regions:     regions,
		Role:        selection.Position.Code(),
	}

	result := SyncResult{
		DetectedChampionID:   selection.ChampionID,
		DetectedChampionName: selection.ChampionName,
		DetectedPosition:     selection.Position.String(),
		DetectedQueueID:      selection.QueueID,
		RecommendationSource: RecommendationSourceGeneral,
		Warnings: slices.Concat(
			[]string{selectedPatchWarning(patchLabel, patchFilter.PatchAdditions)},
			patchWarnings,
		),
	}

	if selection.IsAutofilled {
		result.Warnings = append(result.Warnings, "autofill detected in current champ select")
	}

	matchupIDs := domain.MatchupChampionIDsForRoster(req.MatchupChampionIDs, selection.EnemyChampions, domain.MaxMatchupChampionIDs)
	if len(requestedMatchupIDs) > 0 && len(matchupIDs) == 0 {
		return result, fmt.Errorf("selected matchup champion %d is not visible in champ select", requestedMatchupIDs[0])
	}
	applyEnabled := req.ApplyRunes || req.ApplySpells || req.ApplyItems

	var rec preparedRecommendation
	prepared := false
	if len(matchupIDs) == 1 && applyEnabled {
		matchupID := matchupIDs[0]
		matchupFilters := filters
		matchupFilters.MatchupChampionIDs = matchupIDs

		stage = time.Now()
		matchup, err := s.recommendMatchup(ctx, accessToken, matchupFilters, selection, req)
		logSyncStage("recommend_matchup", stage, err)
		if err != nil {
			if ctx.Err() != nil {
				result.MatchupChampionID = matchupID
				result.RecommendationSource = RecommendationSourceMatchup
				return result, ctx.Err()
			}

			result.Warnings = append(result.Warnings, MatchupFallbackWarning+": "+err.Error())
			stage = time.Now()
			rec, prepared, err = s.generalRecommendation(ctx, accessToken, filters)
			logSyncStage("recommend_general_fallback", stage, err)
			rec.source = RecommendationSourceGeneralFallback
			rec.matchupChampionID = matchupID
			if err != nil {
				result.RecommendationSource = rec.source
				result.MatchupChampionID = matchupID
				return result, err
			}
		} else {
			rec = preparedRecommendation{
				source:            RecommendationSourceMatchup,
				matchupChampionID: matchupID,
				runePage:          matchup.runePage,
				hasRunePage:       req.ApplyRunes,
				spellIDs:          matchup.spellIDs,
				itemBlocks:        matchup.itemBlocks,
				warnings:          append([]string{selectedMatchupWarning(selection, matchupID)}, matchup.warnings...),
			}
			prepared = true
		}
	} else {
		stage = time.Now()
		rec, prepared, err = s.generalRecommendation(ctx, accessToken, filters)
		logSyncStage("recommend_general", stage, err)
		if err != nil {
			return result, err
		}
	}

	result.RecommendationSource = rec.source
	result.MatchupChampionID = rec.matchupChampionID
	result.Warnings = append(result.Warnings, rec.warnings...)

	if !prepared {
		result.Warnings = append(result.Warnings, "no build recommendation was available")
		return result, nil
	}

	if req.DryRun {
		result.Warnings = append(result.Warnings, "dry-run enabled: no LCU changes were applied")
		return result, nil
	}

	if req.ApplyRunes {
		if !rec.hasRunePage {
			result.Warnings = append(result.Warnings, "apply runes requested but no rune page recommendation was available")
		} else {
			fresh, err := s.confirmWrite(ctx, selection, rec.matchupChampionID, req, false)
			if err != nil {
				return handleWriteGuard(ctx, result, err)
			}
			if err := s.deps.LCU.ApplyRunePage(ctx, domain.ApplyRunePageRequest{
				ChampionID:   fresh.ChampionID,
				ChampionName: fresh.ChampionName,
				Position:     fresh.Position,
				Page:         rec.runePage,
				DryRun:       false,
			}); err != nil {
				result.Warnings = append(result.Warnings, runePageApplyWarning(err))
			} else {
				result.RunePageApplied = true
			}
		}
	}

	if req.ApplySpells {
		if len(rec.spellIDs) == 0 {
			result.Warnings = append(result.Warnings, "apply spells requested but no spell recommendation was available")
		} else {
			fresh, err := s.confirmWrite(ctx, selection, rec.matchupChampionID, req, rec.source == RecommendationSourceMatchup && req.KeepFlash)
			if err != nil {
				return handleWriteGuard(ctx, result, err)
			}
			if err := s.deps.LCU.ApplySummonerSpells(ctx, domain.ApplySummonerSpellsRequest{
				ChampionID: fresh.ChampionID,
				Position:   fresh.Position,
				SpellIDs:   rec.spellIDs,
				KeepFlash:  req.KeepFlash,
				DryRun:     false,
			}); err != nil {
				result.Warnings = append(result.Warnings, "failed to apply summoner spells: "+err.Error())
			} else {
				result.SpellsApplied = true
			}
		}
	}

	if req.ApplyItems {
		if len(rec.itemBlocks) == 0 {
			result.Warnings = append(result.Warnings, "apply items requested but no item recommendation was available")
		} else {
			fresh, err := s.confirmWrite(ctx, selection, rec.matchupChampionID, req, false)
			if err != nil {
				return handleWriteGuard(ctx, result, err)
			}
			if err := s.deps.LCU.ApplyItemSet(ctx, domain.ApplyItemSetRequest{
				ChampionID:   fresh.ChampionID,
				ChampionName: fresh.ChampionName,
				Position:     fresh.Position,
				Blocks:       rec.itemBlocks,
				DryRun:       false,
			}); err != nil {
				result.Warnings = append(result.Warnings, "failed to apply item set: "+err.Error())
			} else {
				result.ItemSetApplied = true
			}
		}
	}

	return result, nil
}

type preparedRecommendation struct {
	source            string
	matchupChampionID int
	runePage          domain.RunePage
	hasRunePage       bool
	spellIDs          []int
	itemBlocks        []domain.ApplyItemSetBlock
	warnings          []string
}

func (s *syncService) generalRecommendation(ctx context.Context, accessToken string, filters domain.CommonFilters) (preparedRecommendation, bool, error) {
	rec := preparedRecommendation{source: RecommendationSourceGeneral}

	builds, err := s.deps.Coachless.GetRecommendedBuilds(ctx, accessToken, domain.RecommendedBuildsRequest{CommonFilters: filters})
	if err != nil {
		return rec, false, fmt.Errorf("get recommended builds: %w", err)
	}
	if len(builds.Builds) == 0 {
		return rec, false, nil
	}

	build := builds.Builds[0]
	rec.warnings = append(rec.warnings, selectedBuildWarning(build))
	if page, ok := runePageFromBuild(build); ok {
		rec.runePage = page
		rec.hasRunePage = true
	}
	if len(builds.SpellDuos) > 0 {
		rec.spellIDs = slices.Clone(builds.SpellDuos[0].SpellIDs)
	}
	rec.itemBlocks = itemSetBlocksFromBuild(build)
	return rec, true, nil
}

func (s *syncService) confirmWrite(ctx context.Context, initial domain.DetectedSelection, matchupChampionID int, req SyncRequest, checkFlash bool) (domain.DetectedSelection, error) {
	if err := ctx.Err(); err != nil {
		return domain.DetectedSelection{}, err
	}

	stage := time.Now()
	fresh, err := s.deps.LCU.DetectSelection(ctx)
	logSyncStage("confirm_selection", stage, err)
	if err != nil {
		return domain.DetectedSelection{}, fmt.Errorf("refresh local selection: %w", err)
	}

	if fresh.ChampionID != initial.ChampionID || fresh.Position != initial.Position || fresh.Identity != initial.Identity {
		return fresh, ErrSelectionChanged
	}
	if matchupChampionID > 0 && !slices.ContainsFunc(fresh.EnemyChampions, func(enemy domain.ChampionRef) bool {
		return enemy.ID == matchupChampionID
	}) {
		return fresh, ErrSelectionChanged
	}
	if checkFlash && flashSlot(fresh) != flashSlot(initial) {
		return fresh, ErrSelectionChanged
	}
	if req.BeforeApply != nil {
		if err := req.BeforeApply(ctx, fresh); err != nil {
			return fresh, err
		}
	}
	return fresh, nil
}

func handleWriteGuard(ctx context.Context, result SyncResult, err error) (SyncResult, error) {
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return result, err
	}
	if errors.Is(err, ErrSelectionChanged) {
		result.Warnings = append(result.Warnings, "champ select changed during sync; remaining changes were skipped")
		return result, nil
	}
	return result, err
}

func flashSlot(selection domain.DetectedSelection) int {
	switch {
	case selection.CurrentSpell1ID == flashSummonerSpellID:
		return 1
	case selection.CurrentSpell2ID == flashSummonerSpellID:
		return 2
	default:
		return 0
	}
}

func distinctPositiveIDs(ids []int) []int {
	seen := make(map[int]struct{}, len(ids))
	out := make([]int, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

var buildTierLabels = []string{"S", "A", "B"}

func selectedBuildWarning(build domain.RecommendedBuild) string {
	label := "?"
	if build.Tier >= 0 && build.Tier < len(buildTierLabels) {
		label = buildTierLabels[build.Tier]
	}

	return fmt.Sprintf("selected build: tier %s, %.1f%% win rate", label, build.Winrate)
}

func selectedMatchupWarning(selection domain.DetectedSelection, matchupID int) string {
	label := fmt.Sprintf("champion %d", matchupID)
	for _, enemy := range selection.EnemyChampions {
		if enemy.ID == matchupID && enemy.Name != "" {
			label = enemy.Name
			break
		}
	}

	return fmt.Sprintf("selected matchup build: vs %s", label)
}

func resolvePatch(rawPatch string, rawPatchAdditionsMode string, requestedPatchAdditions int, patches []domain.PatchInfo, subscribed bool) (domain.PatchFilter, string, []string, error) {
	if len(patches) == 0 {
		return domain.PatchFilter{}, "", nil, errors.New("no patch data available")
	}

	patchAdditionsMode := strings.TrimSpace(rawPatchAdditionsMode)
	if patchAdditionsMode == "" {
		patchAdditionsMode = PatchAdditionsModeAuto
	}
	if patchAdditionsMode != PatchAdditionsModeAuto && patchAdditionsMode != PatchAdditionsModeManual {
		return domain.PatchFilter{}, "", nil, fmt.Errorf("patch additions mode %q is invalid", rawPatchAdditionsMode)
	}
	if requestedPatchAdditions < 0 || requestedPatchAdditions > PatchAdditionsMax {
		return domain.PatchFilter{}, "", nil, fmt.Errorf("patch additions %d must be between 0 and %d", requestedPatchAdditions, PatchAdditionsMax)
	}

	selectedIndex := len(patches) - 1
	if strings.TrimSpace(rawPatch) != "" {
		wanted := strings.TrimSpace(rawPatch)
		selectedIndex = slices.IndexFunc(patches, func(p domain.PatchInfo) bool {
			return p.Label == wanted
		})
		if selectedIndex < 0 {
			return domain.PatchFilter{}, "", nil, fmt.Errorf("requested patch %q not found", rawPatch)
		}
	} else if !subscribed && len(patches) > 1 {
		selectedIndex = len(patches) - 2
	}

	if !subscribed && selectedIndex == len(patches)-1 && len(patches) > 1 {
		return domain.PatchFilter{}, "", nil, fmt.Errorf("requested patch %q requires Coachless Premium", patches[selectedIndex].Label)
	}

	selected := patches[selectedIndex]
	patchAdditions, warnings, err := resolvePatchAdditions(patchAdditionsMode, requestedPatchAdditions, selectedIndex, subscribed)
	if err != nil {
		return domain.PatchFilter{}, "", nil, err
	}

	return domain.PatchFilter{
		Major:          selected.Major,
		Patch:          selected.Patch,
		PatchAdditions: patchAdditions,
	}, selected.Label, warnings, nil
}

func resolvePatchAdditions(mode string, requestedPatchAdditions int, selectedPatchIndex int, subscribed bool) (int, []string, error) {
	if mode == PatchAdditionsModeAuto {
		if !subscribed {
			return 0, nil, nil
		}
		return min(PatchAdditionsDefault, selectedPatchIndex), nil, nil
	}

	if requestedPatchAdditions > 0 && !subscribed {
		return 0, nil, errors.New("requested patch additions require Coachless Premium")
	}

	maxAvailable := min(PatchAdditionsMax, selectedPatchIndex)
	if requestedPatchAdditions <= maxAvailable {
		return requestedPatchAdditions, nil, nil
	}

	warnings := []string{
		fmt.Sprintf("patch additions reduced from %d to %d because only %d previous patches are available", requestedPatchAdditions, maxAvailable, maxAvailable),
	}
	return maxAvailable, warnings, nil
}

func logSyncStage(stage string, started time.Time, err error) {
	event := log.Debug().
		Str("stage", stage).
		Dur("duration", time.Since(started))
	if err != nil {
		event = event.Err(err)
	}
	event.Msg("sync stage")
}

func selectedPatchWarning(patchLabel string, patchAdditions int) string {
	switch {
	case patchAdditions <= 0:
		return fmt.Sprintf("selected patch: %s", patchLabel)
	case patchAdditions == 1:
		return fmt.Sprintf("selected patch: %s (+1 previous patch)", patchLabel)
	default:
		return fmt.Sprintf("selected patch: %s (+%d previous patches)", patchLabel, patchAdditions)
	}
}

func resolveLeagueTierPreset(rawPreset string) ([]int, error) {
	preset := strings.TrimSpace(rawPreset)
	if preset == "" {
		preset = LeagueTierPresetDefault
	}

	switch preset {
	case LeagueTierPresetGoldPlus:
		return []int{3, 4, 5, 6, 7}, nil
	case LeagueTierPresetPlatinumPlus:
		return []int{4, 5, 6, 7}, nil
	case LeagueTierPresetEmeraldPlus:
		return []int{5, 6, 7}, nil
	case LeagueTierPresetDiamondPlus:
		return []int{6, 7}, nil
	case LeagueTierPresetMasterPlus:
		return []int{7}, nil
	default:
		return nil, fmt.Errorf("league tier preset %q is invalid", rawPreset)
	}
}
