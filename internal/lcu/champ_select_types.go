package lcu

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/controlado/lol-autobuild/internal/autobuild/domain"
)

type champSelectMySelectionPatch struct {
	Spell1ID int `json:"spell1Id"`
	Spell2ID int `json:"spell2Id"`
}

type champSelectSession struct {
	LocalPlayerCellID int                          `json:"localPlayerCellId"`
	QueueID           int                          `json:"queueId"`
	MyTeam            []champSelectPlayerSelection `json:"myTeam"`
	TheirTeam         []champSelectPlayerSelection `json:"theirTeam"`
	GameID            json.RawMessage              `json:"gameId"`
	Actions           json.RawMessage              `json:"actions"`
}

type champSelectAction struct {
	ActorCellID  int    `json:"actorCellId"`
	ChampionID   int    `json:"championId"`
	Completed    bool   `json:"completed"`
	IsAllyAction bool   `json:"isAllyAction"`
	Type         string `json:"type"`
}

type champSelectPlayerSelection struct {
	CellID           int    `json:"cellId"`
	ChampionID       int    `json:"championId"`
	AssignedPosition string `json:"assignedPosition"`
	IsAutofilled     bool   `json:"isAutofilled"`
	Spell1ID         int    `json:"spell1Id"`
	Spell2ID         int    `json:"spell2Id"`
}

func localPlayerFromSession(session champSelectSession) (champSelectPlayerSelection, error) {
	for _, member := range session.MyTeam {
		if member.CellID == session.LocalPlayerCellID {
			return member, nil
		}
	}

	return champSelectPlayerSelection{}, fmt.Errorf("%w: local player cell %d not found in myTeam", ErrChampSelectUnavailable, session.LocalPlayerCellID)
}

func champSelectStateFromSession(session champSelectSession) domain.ChampSelectState {
	return domain.ChampSelectState{
		SessionKey:     champSelectSessionKey(session),
		Identity:       champSelectIdentity(session),
		EnemyChampions: enemyChampionsFromSession(session),
	}
}

func enemyChampionsFromSession(session champSelectSession) []domain.ChampionRef {
	enemies := make([]domain.ChampionRef, 0, len(session.TheirTeam))
	for _, member := range session.TheirTeam {
		if member.ChampionID <= 0 {
			continue
		}
		enemies = append(enemies, domain.ChampionRef{ID: member.ChampionID})
	}
	return enemies
}

func champSelectSessionKey(session champSelectSession) string {
	identity := champSelectIdentity(session)
	if identity.GameID != "" {
		return "game:" + identity.GameID
	}
	return identity.Fingerprint
}

func champSelectIdentity(session champSelectSession) domain.ChampSelectIdentity {
	identity := domain.ChampSelectIdentity{GameID: gameIDFromRaw(session.GameID)}
	if session.QueueID != 0 || session.LocalPlayerCellID != 0 || len(session.MyTeam) > 0 || len(session.TheirTeam) > 0 {
		identity.Fingerprint = champSelectFingerprint(session)
	}
	return identity
}

func champSelectFingerprint(session champSelectSession) string {
	var builder strings.Builder
	builder.WriteString("queue:")
	builder.WriteString(strconv.Itoa(session.QueueID))
	builder.WriteString(":local:")
	builder.WriteString(strconv.Itoa(session.LocalPlayerCellID))
	builder.WriteString(":my:")
	writeSortedCellIDs(&builder, session.MyTeam)
	builder.WriteString(":their:")
	writeSortedCellIDs(&builder, session.TheirTeam)
	return builder.String()
}

func parseChampSelectSession(raw json.RawMessage) (champSelectSession, bool) {
	if len(raw) == 0 {
		return champSelectSession{}, false
	}

	var session champSelectSession
	if err := json.Unmarshal(raw, &session); err != nil {
		return champSelectSession{}, false
	}
	if !champSelectSessionPresent(session) {
		return champSelectSession{}, false
	}
	return session, true
}

func champSelectSessionPresent(session champSelectSession) bool {
	return gameIDFromRaw(session.GameID) != "" ||
		session.QueueID != 0 ||
		session.LocalPlayerCellID != 0 ||
		len(session.MyTeam) > 0 ||
		len(session.TheirTeam) > 0
}

func localPickObservation(session champSelectSession) (domain.LocalPickState, int) {
	if session.LocalPlayerCellID <= 0 || len(session.Actions) == 0 {
		return domain.LocalPickUnknown, 0
	}

	var actions [][]champSelectAction
	if err := json.Unmarshal(session.Actions, &actions); err != nil || actions == nil {
		return domain.LocalPickUnknown, 0
	}

	member, err := localPlayerFromSession(session)
	if err != nil {
		return domain.LocalPickUnknown, 0
	}

	hoverChampion := 0
	for _, group := range actions {
		for _, action := range group {
			if action.ActorCellID != session.LocalPlayerCellID || action.Type != "pick" {
				continue
			}
			if action.ChampionID > 0 && hoverChampion == 0 {
				hoverChampion = action.ChampionID
			}
			if !action.Completed {
				continue
			}
			if action.ChampionID <= 0 || member.ChampionID <= 0 || action.ChampionID != member.ChampionID {
				return domain.LocalPickUnknown, 0
			}
			return domain.LocalPickLocked, action.ChampionID
		}
	}

	return domain.LocalPickUnlocked, hoverChampion
}

func writeSortedCellIDs(builder *strings.Builder, team []champSelectPlayerSelection) {
	cellIDs := make([]int, 0, len(team))
	for _, member := range team {
		cellIDs = append(cellIDs, member.CellID)
	}
	slices.Sort(cellIDs)
	for _, cellID := range cellIDs {
		builder.WriteString(strconv.Itoa(cellID))
		builder.WriteByte(',')
	}
}
