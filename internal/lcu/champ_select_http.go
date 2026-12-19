package lcu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/controlado/lol-autobuild/internal/autobuild/domain"
)

func (c *Client) fetchChampSelectSession(ctx context.Context, info connectionInfo) (champSelectSession, error) {
	session, err := doJSON[champSelectSession](ctx, c, info, http.MethodGet, champSelectSessionPath, nil)
	if err != nil {
		if errors.Is(err, errHTTPNotFound) {
			return champSelectSession{}, ErrChampSelectUnavailable
		}
		return champSelectSession{}, fmt.Errorf("%w: %w", ErrLCURequestFailed, err)
	}
	return session, nil
}

func (c *Client) fetchChampSelectSnapshot(ctx context.Context, info connectionInfo) (json.RawMessage, domain.SnapshotState, error) {
	raw, err := doJSON[json.RawMessage](ctx, c, info, http.MethodGet, champSelectSessionPath, nil)
	if err != nil {
		if errors.Is(err, errHTTPNotFound) {
			return nil, domain.SnapshotAbsent, ErrChampSelectUnavailable
		}
		return nil, domain.SnapshotUnknown, fmt.Errorf("%w: %w", ErrLCURequestFailed, err)
	}
	return slices.Clone(raw), domain.SnapshotPresent, nil
}

func champSelectFetchBase(err error) error {
	switch {
	case errors.Is(err, ErrChampSelectUnavailable):
		return ErrChampSelectUnavailable
	case errors.Is(err, ErrLCURequestFailed):
		return ErrLCURequestFailed
	default:
		return nil
	}
}

func (c *Client) patchSelectionSpells(ctx context.Context, info connectionInfo, spell1ID int, spell2ID int) error {
	var (
		endpoint = champSelectMySelectionPath
		payload  = champSelectMySelectionPatch{Spell1ID: spell1ID, Spell2ID: spell2ID}
	)
	if err := doRequest(ctx, c, info, http.MethodPatch, endpoint, payload); err != nil {
		if errors.Is(err, errHTTPNotFound) {
			return ErrChampSelectUnavailable
		}
		return fmt.Errorf("%w: %w", ErrSummonerSpellsApplyFailed, err)
	}
	return nil
}
