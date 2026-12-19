package lcu

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/controlado/lol-autobuild/internal/autobuild/domain"
)

type queueID int

const (
	queueDraftPick       queueID = 400
	queueSoloDuo         queueID = 420
	queueFlex            queueID = 440
	queueCustomDraftPick queueID = 3110
)

func (c *Client) DetectSelection(ctx context.Context) (detectedSelection domain.DetectedSelection, err error) {
	if !c.Enabled {
		return domain.DetectedSelection{}, ErrNotConfigured
	}

	var (
		attempt          = newConnectionAttempt()
		candidateHandler = func(info connectionInfo, candidateLabel string) (shouldTerminate bool) {
			session, err := c.fetchChampSelectSession(ctx, info)
			if err != nil {
				attempt.observe(candidateLabel, champSelectFetchBase(err), err)
				return false
			}

			detectedSelection, err = selectionFromSession(session)
			if err != nil {
				attempt.observe(candidateLabel, classifyDetectSelectionError(err), err)
				return false
			}
			detectedSelection.ChampionName = c.resolveChampionName(ctx, info, detectedSelection.ChampionID)
			detectedSelection.EnemyChampions = c.resolvedChampSelectState(ctx, info, session).EnemyChampions

			return true
		}
	)

	if success, err := c.forEachCandidate(ctx, attempt, candidateHandler); err != nil {
		return domain.DetectedSelection{}, err
	} else if success {
		return detectedSelection, nil
	}

	return domain.DetectedSelection{}, attempt.finish(
		ErrChampSelectUnavailable,
		ErrChampionNotSelected,
		domain.ErrPositionNotAssigned,
		domain.ErrPositionUnknown,
		ErrPositionDetectionUnsupportedQueue,
		ErrLCURequestFailed,
	)
}

func (c *Client) DetectEnemyChampions(ctx context.Context) (champSelectState domain.ChampSelectState, err error) {
	if !c.Enabled {
		return domain.ChampSelectState{}, ErrNotConfigured
	}

	var (
		attempt          = newConnectionAttempt()
		candidateHandler = func(info connectionInfo, candidateLabel string) (shouldTerminate bool) {
			session, err := c.fetchChampSelectSession(ctx, info)
			if err != nil {
				attempt.observe(candidateLabel, champSelectFetchBase(err), err)
				return false
			}

			champSelectState = c.resolvedChampSelectState(ctx, info, session)
			return true
		}
	)

	if success, err := c.forEachCandidate(ctx, attempt, candidateHandler); err != nil {
		return domain.ChampSelectState{}, err
	} else if success {
		return champSelectState, nil
	}

	return domain.ChampSelectState{}, attempt.finish(ErrChampSelectUnavailable, ErrLCURequestFailed)
}

func (c *Client) ChampSelectSnapshot(ctx context.Context) (domain.ChampSelectState, domain.SnapshotState, error) {
	if !c.Enabled {
		return domain.ChampSelectState{}, domain.SnapshotUnknown, ErrNotConfigured
	}

	var (
		state      domain.ChampSelectState
		snapshot   = domain.SnapshotUnknown
		attempt    = newConnectionAttempt()
		handleInfo = func(info connectionInfo, candidateLabel string) bool {
			raw, presence, err := c.fetchChampSelectSnapshot(ctx, info)
			snapshot = presence
			if err != nil {
				attempt.observe(candidateLabel, champSelectFetchBase(err), err)
				return false
			}
			if presence == domain.SnapshotAbsent {
				return true
			}

			session, ok := parseChampSelectSession(raw)
			if !ok {
				snapshot = domain.SnapshotUnknown
				attempt.observe(candidateLabel, nil, fmt.Errorf("%w: invalid champ select snapshot", ErrChampSelectUnavailable))
				return false
			}

			state = champSelectStateFromSession(session)
			return true
		}
	)

	if success, err := c.forEachCandidate(ctx, attempt, handleInfo); err != nil {
		return domain.ChampSelectState{}, domain.SnapshotUnknown, err
	} else if success {
		return state, snapshot, nil
	}

	return domain.ChampSelectState{}, domain.SnapshotUnknown, attempt.finish(ErrChampSelectUnavailable, ErrLCURequestFailed)
}

func classifyDetectSelectionError(err error) error {
	switch {
	case errors.Is(err, ErrChampionNotSelected):
		return ErrChampionNotSelected
	case errors.Is(err, domain.ErrPositionNotAssigned):
		return domain.ErrPositionNotAssigned
	case errors.Is(err, domain.ErrPositionUnknown):
		return domain.ErrPositionUnknown
	case errors.Is(err, ErrPositionDetectionUnsupportedQueue):
		return ErrPositionDetectionUnsupportedQueue
	default:
		return nil
	}
}

func selectionFromSession(session champSelectSession) (domain.DetectedSelection, error) {
	if !isPositionDetectionQueueSupported(session.QueueID) {
		return domain.DetectedSelection{}, fmt.Errorf("%w: queueId %d", ErrPositionDetectionUnsupportedQueue, session.QueueID)
	}

	member, err := localPlayerFromSession(session)
	if err != nil {
		return domain.DetectedSelection{}, err
	}

	if member.ChampionID <= 0 {
		return domain.DetectedSelection{}, ErrChampionNotSelected
	}

	position, err := domain.PositionFromRaw(member.AssignedPosition)
	if err != nil {
		return domain.DetectedSelection{}, err
	}

	return domain.DetectedSelection{
		ChampionID:      member.ChampionID,
		Position:        position,
		QueueID:         session.QueueID,
		IsAutofilled:    member.IsAutofilled,
		Identity:        champSelectIdentity(session),
		CurrentSpell1ID: member.Spell1ID,
		CurrentSpell2ID: member.Spell2ID,
	}, nil
}

func isPositionDetectionQueueSupported(queueIDValue int) bool {
	switch queueID(queueIDValue) {
	case queueDraftPick, queueSoloDuo, queueFlex, queueCustomDraftPick:
		return true
	default:
		return false
	}
}

func (c *Client) resolveChampionRefs(ctx context.Context, info connectionInfo, champions []domain.ChampionRef) []domain.ChampionRef {
	out := slices.Clone(champions)
	for idx := range out {
		out[idx].Name = c.resolveChampionName(ctx, info, out[idx].ID)
	}
	return out
}

func (c *Client) resolvedChampSelectState(ctx context.Context, info connectionInfo, session champSelectSession) domain.ChampSelectState {
	state := champSelectStateFromSession(session)
	state.EnemyChampions = c.resolveChampionRefs(ctx, info, state.EnemyChampions)
	return state
}
