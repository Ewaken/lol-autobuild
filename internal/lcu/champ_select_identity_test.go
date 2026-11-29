package lcu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/controlado/lol-autobuild/internal/autobuild/domain"
)

func TestLocalPickObservation(t *testing.T) {
	t.Parallel()

	base := champSelectSession{
		QueueID:           420,
		LocalPlayerCellID: 3,
		MyTeam:            []champSelectPlayerSelection{{CellID: 3, ChampionID: 240}},
	}
	withActions := func(session champSelectSession, actions string) champSelectSession {
		session.Actions = json.RawMessage(actions)
		return session
	}

	tests := []struct {
		name         string
		session      champSelectSession
		wantState    domain.LocalPickState
		wantChampion int
	}{
		{
			name: "cell and actor zero",
			session: withActions(champSelectSession{
				QueueID: 420,
				MyTeam:  []champSelectPlayerSelection{{CellID: 0, ChampionID: 240}},
			}, `[[{"actorCellId":0,"championId":240,"type":"pick","completed":true}]]`),
			wantState: domain.LocalPickUnknown,
		},
		{
			name: "missing action champion",
			session: withActions(base,
				`[[{"actorCellId":3,"championId":0,"type":"pick","completed":true}]]`),
			wantState: domain.LocalPickUnknown,
		},
		{
			name:      "missing actions",
			session:   base,
			wantState: domain.LocalPickUnknown,
		},
		{
			name: "ally action",
			session: withActions(base,
				`[[{"actorCellId":4,"championId":22,"type":"pick","completed":true,"isAllyAction":true}]]`),
			wantState: domain.LocalPickUnlocked,
		},
		{
			name: "ban",
			session: withActions(base,
				`[[{"actorCellId":3,"championId":22,"type":"ban","completed":true}]]`),
			wantState: domain.LocalPickUnlocked,
		},
		{
			name: "incomplete pick",
			session: withActions(base,
				`[[{"actorCellId":3,"championId":240,"type":"pick","completed":false}]]`),
			wantState:    domain.LocalPickUnlocked,
			wantChampion: 240,
		},
		{
			name: "complete matching pick",
			session: withActions(base,
				`[[{"actorCellId":3,"championId":240,"type":"pick","completed":true}]]`),
			wantState:    domain.LocalPickLocked,
			wantChampion: 240,
		},
		{
			name: "complete mismatched pick",
			session: withActions(base,
				`[[{"actorCellId":3,"championId":99,"type":"pick","completed":true}]]`),
			wantState: domain.LocalPickUnknown,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			state, champion := localPickObservation(tt.session)
			if state != tt.wantState || champion != tt.wantChampion {
				t.Fatalf("localPickObservation() = (%v, %d), want (%v, %d)", state, champion, tt.wantState, tt.wantChampion)
			}
		})
	}
}

func TestSnapshotPresence(t *testing.T) {
	t.Parallel()

	t.Run("confirmed absent", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.NotFound(w, nil)
		}))
		defer server.Close()

		client := NewClient(true, "")
		raw, state, err := client.fetchChampSelectSnapshot(context.Background(), connectionInfo{
			Port:     mustServerPort(t, server.URL),
			Password: "secret",
			Protocol: "http",
		})
		if state != domain.SnapshotAbsent || err == nil || raw != nil {
			t.Fatalf("snapshot = (%s, %v), want absent with error", raw, err)
		}
	})

	t.Run("network error is unknown", func(t *testing.T) {
		t.Parallel()

		client := NewClient(true, "")
		raw, state, err := client.fetchChampSelectSnapshot(context.Background(), connectionInfo{
			Port:     mustClosedTCPPort(t),
			Password: "secret",
			Protocol: "http",
		})
		if state != domain.SnapshotUnknown || err == nil || raw != nil {
			t.Fatalf("snapshot = (%s, %v), want unknown with error", raw, err)
		}
	})
}

func TestDetectedSelectionIdentityAndSpells(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/lol-champ-select/v1/session":
			_, _ = fmt.Fprint(w, `{
				"gameId":9876,
				"queueId":420,
				"localPlayerCellId":3,
				"myTeam":[{"cellId":3,"championId":240,"assignedPosition":"MIDDLE","spell1Id":4,"spell2Id":14}],
				"theirTeam":[{"cellId":6,"championId":22}]
			}`)
		case "/lol-game-data/assets/v1/champion-summary.json":
			_, _ = fmt.Fprint(w, `[{"id":22,"name":"Ashe"},{"id":240,"name":"Kled"}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	lockfilePath := filepath.Join(t.TempDir(), "lockfile")
	writeLockfile(t, lockfilePath, mustServerPort(t, server.URL))

	client := NewClient(true, lockfilePath)
	client.discoverProcessConnections = func(context.Context) []connectionCandidate { return nil }

	selection, err := client.DetectSelection(context.Background())
	if err != nil {
		t.Fatalf("DetectSelection() error = %v", err)
	}
	if selection.Identity.GameID != "9876" {
		t.Fatalf("Identity.GameID = %q, want 9876", selection.Identity.GameID)
	}
	if want := "queue:420:local:3:my:3,:their:6,"; selection.Identity.Fingerprint != want {
		t.Fatalf("Identity.Fingerprint = %q, want %q", selection.Identity.Fingerprint, want)
	}
	if selection.CurrentSpell1ID != 4 || selection.CurrentSpell2ID != 14 {
		t.Fatalf("spells = (%d, %d), want (4, 14)", selection.CurrentSpell1ID, selection.CurrentSpell2ID)
	}
}
