package coachless

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/controlado/lol-autobuild/internal/autobuild/domain"
)

func TestGetPatchesParsesResponse(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ChampionWinprob/GetPatches" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}

		if got := r.Header.Get("Authorization"); got == "" {
			t.Fatalf("missing authorization header")
		}

		_ = json.NewEncoder(w).Encode([]apiPatchInfo{{
			Label:      "16.7",
			Major:      16,
			Patch:      7,
			MatchCount: 123,
		}})
	}))
	defer srv.Close()

	client := NewClient(srv.URL, 2*time.Second)
	patches, err := client.GetPatches(context.Background(), "token")
	if err != nil {
		t.Fatalf("GetPatches() error = %v", err)
	}

	if len(patches) != 1 || patches[0].Label != "16.7" {
		t.Fatalf("unexpected patches: %#v", patches)
	}
}

func TestRefreshParsesTokens(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/Auth/refresh" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}

		_ = json.NewEncoder(w).Encode(map[string]string{
			"accessToken":  "access",
			"refreshToken": "refresh",
		})
	}))
	defer srv.Close()

	client := NewClient(srv.URL, 2*time.Second)
	pair, err := client.Refresh(context.Background(), "r1")
	if err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}

	if pair.AccessToken != "access" || pair.RefreshToken != "refresh" {
		t.Fatalf("unexpected pair: %#v", pair)
	}
}

func TestRefreshRejectsMissingTokens(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		response map[string]string
	}{
		{
			name: "missing access token",
			response: map[string]string{
				"refreshToken": "refresh",
			},
		},
		{
			name: "missing refresh token",
			response: map[string]string{
				"accessToken": "access",
			},
		},
		{
			name: "blank tokens",
			response: map[string]string{
				"accessToken":  " ",
				"refreshToken": "\t",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/Auth/refresh" {
					t.Fatalf("unexpected path: %s", r.URL.Path)
				}

				_ = json.NewEncoder(w).Encode(tt.response)
			}))
			defer srv.Close()

			client := NewClient(srv.URL, 2*time.Second)
			if _, err := client.Refresh(context.Background(), "r1"); err == nil {
				t.Fatal("expected Refresh() error")
			}
		})
	}
}

func TestGetRecommendedBuildsToleratesNullPerkAndSpellSlots(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{
			"role": 4,
			"builds": [{
				"keystone": 8437,
				"tier": 0,
				"winrate": 52.3,
				"runes": {
					"primaryTree": 8400,
					"secondaryTree": 8200,
					"selectedRunes": [8437, 8446, 8444, 8451, 8224, 8233],
					"selectedShards": [5008, null, 5011]
				},
				"itemBlocks": []
			}],
			"spellDuos": [{"spellIds": [4, null]}]
		}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL, 2*time.Second)
	builds, err := client.GetRecommendedBuilds(context.Background(), "token", domain.RecommendedBuildsRequest{})
	if err != nil {
		t.Fatalf("GetRecommendedBuilds() error = %v", err)
	}

	build := builds.Builds[0]
	if !slices.Equal(build.Runes.SelectedRunes, []int{8437, 8446, 8444, 8451, 8224, 8233}) {
		t.Fatalf("unexpected selected runes: %#v", build.Runes.SelectedRunes)
	}
	if !slices.Equal(build.Runes.SelectedShards, []int{5008, 5011}) {
		t.Fatalf("unexpected selected shards: %#v", build.Runes.SelectedShards)
	}
	if !slices.Equal(builds.SpellDuos[0].SpellIDs, []int{4}) {
		t.Fatalf("unexpected spell duo ids: %#v", builds.SpellDuos[0].SpellIDs)
	}
}

func TestMatchupStatisticsRequests(t *testing.T) {
	t.Parallel()

	const fakeToken = "fake-token-do-not-log"

	commonFilters := domain.CommonFilters{
		ChampionIDs:        []int{145},
		MatchupChampionIDs: []int{51},
		Role:               3,
	}

	assertCommonFilters := func(t *testing.T, body map[string]any) {
		t.Helper()

		filters, ok := body["commonFilters"].(map[string]any)
		if !ok {
			t.Fatalf("missing commonFilters: %#v", body)
		}
		championIDs, _ := filters["championIds"].([]any)
		matchupIDs, _ := filters["matchupChampionIds"].([]any)
		if len(championIDs) != 1 || championIDs[0] != float64(145) {
			t.Errorf("championIds = %#v", championIDs)
		}
		if len(matchupIDs) != 1 || matchupIDs[0] != float64(51) {
			t.Errorf("matchupChampionIds = %#v", matchupIDs)
		}
		if filters["role"] != float64(3) {
			t.Errorf("role = %#v", filters["role"])
		}
	}

	newServer := func(t *testing.T, wantPath string, verify func(*testing.T, map[string]any), response string) *httptest.Server {
		t.Helper()
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != wantPath {
				t.Errorf("path = %s, want %s", r.URL.Path, wantPath)
			}
			if r.Method != http.MethodPost {
				t.Errorf("method = %s, want POST", r.Method)
			}
			if got := r.Header.Get("Authorization"); got != "Bearer "+fakeToken {
				t.Errorf("authorization = %q, want bearer token", got)
			}

			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode body: %v", err)
				return
			}
			assertCommonFilters(t, body)
			if verify != nil {
				verify(t, body)
			}

			_, _ = w.Write([]byte(response))
		}))
	}

	t.Run("keystone", func(t *testing.T) {
		t.Parallel()

		srv := newServer(t, "/api/Rune/GetKeystoneData", nil,
			`[{"rune":8226,"wpaOverall":0.75,"occurrence":1500}]`)
		defer srv.Close()

		stats, err := NewClient(srv.URL, 2*time.Second).GetKeystoneData(context.Background(), fakeToken, domain.KeystoneRequest{CommonFilters: commonFilters})
		if err != nil {
			t.Fatalf("GetKeystoneData() error = %v", err)
		}
		if len(stats) != 1 || stats[0].Rune != 8226 || stats[0].WPAOverall != 0.75 || stats[0].Occurrence != 1500 {
			t.Fatalf("unexpected keystone stats: %#v", stats)
		}
	})

	t.Run("secondary tree", func(t *testing.T) {
		t.Parallel()

		srv := newServer(t, "/api/Rune/GetSecondaryTreePlaycount", func(t *testing.T, body map[string]any) {
			if body["tree"] != float64(8400) || body["keystone"] != float64(8226) {
				t.Errorf("unexpected tree/keystone: %#v", body)
			}
		}, `[{"tree":8000,"occurrence":1500.5}]`)
		defer srv.Close()

		stats, err := NewClient(srv.URL, 2*time.Second).GetSecondaryTreePlaycount(context.Background(), fakeToken, domain.SecondaryTreePlaycountRequest{
			CommonFilters: commonFilters,
			Tree:          8400,
			Keystone:      8226,
		})
		if err != nil {
			t.Fatalf("GetSecondaryTreePlaycount() error = %v", err)
		}
		if len(stats) != 1 || stats[0].Tree != 8000 || stats[0].Occurrence != 1500.5 {
			t.Fatalf("unexpected tree playcounts: %#v", stats)
		}
	})

	t.Run("runes", func(t *testing.T) {
		t.Parallel()

		srv := newServer(t, "/api/Rune/GetRunesForKeystoneAndTree", func(t *testing.T, body map[string]any) {
			if body["keystone"] != float64(8226) || body["mainTree"] != float64(8400) || body["treeToLoad"] != float64(8400) {
				t.Errorf("unexpected rune request: %#v", body)
			}
		}, `{"rowOnes":[{"rune":8446,"wpaOverall":0.52,"occurrence":900}],"rowTwos":[],"rowThrees":[]}`)
		defer srv.Close()

		stats, err := NewClient(srv.URL, 2*time.Second).GetRuneStatsForKeystoneAndTree(context.Background(), fakeToken, domain.RuneStatsRequest{
			CommonFilters: commonFilters,
			Keystone:      8226,
			MainTree:      8400,
			TreeToLoad:    8400,
		})
		if err != nil {
			t.Fatalf("GetRuneStatsForKeystoneAndTree() error = %v", err)
		}
		if len(stats.RowOnes) != 1 || stats.RowOnes[0].Rune != 8446 || stats.RowOnes[0].Occurrence != 900 {
			t.Fatalf("unexpected row stats: %#v", stats)
		}
	})

	t.Run("shards", func(t *testing.T) {
		t.Parallel()

		srv := newServer(t, "/api/Rune/GetShardsForKeystoneAndTree", func(t *testing.T, body map[string]any) {
			if body["keystone"] != float64(8226) {
				t.Errorf("unexpected shard request: %#v", body)
			}
		}, `{"offense":[{"rune":5008,"wpaOverall":0.51,"occurrence":1200}],"flex":[],"defense":[]}`)
		defer srv.Close()

		stats, err := NewClient(srv.URL, 2*time.Second).GetShardStatsForKeystoneAndTree(context.Background(), fakeToken, domain.ShardStatsRequest{
			CommonFilters: commonFilters,
			Keystone:      8226,
		})
		if err != nil {
			t.Fatalf("GetShardStatsForKeystoneAndTree() error = %v", err)
		}
		if len(stats.Offense) != 1 || stats.Offense[0].Rune != 5008 || stats.Offense[0].Occurrence != 1200 {
			t.Fatalf("unexpected shard stats: %#v", stats)
		}
	})

	t.Run("summoner spells", func(t *testing.T) {
		t.Parallel()

		srv := newServer(t, "/api/ChampionWinprob/GetGlobalSummonerSpellStatistics", func(t *testing.T, body map[string]any) {
			value, present := body["pairedSpell"]
			if !present || value != nil {
				t.Errorf("pairedSpell = %#v (present=%v), want explicit null", value, present)
			}
		}, `[{"summonerSpell":4,"wpaOverall":0.53,"occurrence":5000}]`)
		defer srv.Close()

		stats, err := NewClient(srv.URL, 2*time.Second).GetSummonerSpellStats(context.Background(), fakeToken, domain.SummonerSpellStatsRequest{
			CommonFilters: commonFilters,
		})
		if err != nil {
			t.Fatalf("GetSummonerSpellStats() error = %v", err)
		}
		if len(stats) != 1 || stats[0].SummonerSpell != 4 || stats[0].WPAOverall != 0.53 || stats[0].Occurrence != 5000 {
			t.Fatalf("unexpected spell stats: %#v", stats)
		}
	})

	t.Run("items", func(t *testing.T) {
		t.Parallel()

		srv := newServer(t, "/api/ChampionWinprob/GetGlobalItemStatistics", func(t *testing.T, body map[string]any) {
			if _, present := body["itemSlots"]; present {
				t.Errorf("itemSlots should be omitted when nil: %#v", body)
			}
			for _, key := range []string{"keystone", "starterId", "firstPurchaseId", "firstLegendaryId", "secondLegendaryId"} {
				value, present := body[key]
				if !present || value != nil {
					t.Errorf("%s = %#v (present=%v), want explicit null", key, value, present)
				}
			}
			if body["itemType"] != float64(1) || body["loadFirstEpicPurchase"] != false || body["includeSupportItems"] != false {
				t.Errorf("unexpected item request: %#v", body)
			}
		}, `[{"itemId":3153,"wpaOverall":0.54,"occurrence":800}]`)
		defer srv.Close()

		stats, err := NewClient(srv.URL, 2*time.Second).GetItemStats(context.Background(), fakeToken, domain.ItemStatsRequest{
			CommonFilters: commonFilters,
			ItemType:      1,
		})
		if err != nil {
			t.Fatalf("GetItemStats() error = %v", err)
		}
		if len(stats) != 1 || stats[0].ItemID != 3153 || stats[0].WPAOverall != 0.54 || stats[0].Occurrence != 800 {
			t.Fatalf("unexpected item stats: %#v", stats)
		}
	})

	t.Run("forbidden", func(t *testing.T) {
		t.Parallel()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("premium required"))
		}))
		defer srv.Close()

		_, err := NewClient(srv.URL, 2*time.Second).GetKeystoneData(context.Background(), fakeToken, domain.KeystoneRequest{CommonFilters: commonFilters})
		if err == nil {
			t.Fatal("expected forbidden error")
		}
		if strings.Contains(err.Error(), fakeToken) {
			t.Fatalf("error leaked token: %v", err)
		}
	})

	t.Run("invalid json", func(t *testing.T) {
		t.Parallel()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"rune":`))
		}))
		defer srv.Close()

		_, err := NewClient(srv.URL, 2*time.Second).GetKeystoneData(context.Background(), fakeToken, domain.KeystoneRequest{CommonFilters: commonFilters})
		if err == nil {
			t.Fatal("expected decode error")
		}
		if strings.Contains(err.Error(), fakeToken) {
			t.Fatalf("error leaked token: %v", err)
		}
	})

	t.Run("cancelled", func(t *testing.T) {
		t.Parallel()

		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			_, _ = w.Write([]byte(`[]`))
		}))
		defer srv.Close()

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := NewClient(srv.URL, 2*time.Second).GetKeystoneData(ctx, fakeToken, domain.KeystoneRequest{CommonFilters: commonFilters})
		if err == nil {
			t.Fatal("expected cancellation error")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
		if calls.Load() != 0 {
			t.Fatalf("server received %d calls after cancellation", calls.Load())
		}
		if strings.Contains(err.Error(), fakeToken) {
			t.Fatalf("error leaked token: %v", err)
		}
	})
}

func TestGetRecommendedBuildsSendsBodyAndParsesResponse(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ChampionWinprob/GetRecommendedBuilds" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		if r.Method != http.MethodPost {
			t.Fatalf("expected POST, got %s", r.Method)
		}

		var body apiRecommendedBuildsRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if len(body.CommonFilters.ChampionIDs) != 1 || body.CommonFilters.ChampionIDs[0] != 240 {
			t.Fatalf("unexpected body: %#v", body)
		}

		_ = json.NewEncoder(w).Encode(apiRecommendedBuildsResponse{
			Role: 4,
			Builds: []apiRecommendedBuild{{
				Tier:    0,
				Winrate: 52.3,
				Runes: &apiBuildRunes{
					PrimaryTree:    8000,
					SecondaryTree:  8100,
					SelectedRunes:  []int{8010, 8112},
					SelectedShards: []int{5008, 5008, 5011},
				},
				ItemBlocks: []apiBuildBlock{
					{Type: 0, Items: []apiBuildBlockItem{{ItemID: 1055}}},
					{Type: 2, Items: []apiBuildBlockItem{
						{ItemID: 1056},
						{ItemID: 3158, ChooseOne: true},
					}},
				},
			}},
			SpellDuos: []apiSpellDuo{{
				SpellIDs: []int{4, 12},
			}},
		})
	}))
	defer srv.Close()

	client := NewClient(srv.URL, 2*time.Second)
	builds, err := client.GetRecommendedBuilds(context.Background(), "token", domain.RecommendedBuildsRequest{
		CommonFilters: domain.CommonFilters{
			ChampionIDs: []int{240},
			Role:        4,
		},
	})
	if err != nil {
		t.Fatalf("GetRecommendedBuilds() error = %v", err)
	}

	if builds.Role != 4 || len(builds.Builds) != 1 {
		t.Fatalf("unexpected builds: %#v", builds)
	}
	build := builds.Builds[0]
	if build.Tier != 0 || build.Winrate != 52.3 {
		t.Fatalf("unexpected build: %#v", build)
	}
	if build.Runes == nil || build.Runes.PrimaryTree != 8000 || build.Runes.SecondaryTree != 8100 ||
		len(build.Runes.SelectedRunes) != 2 || len(build.Runes.SelectedShards) != 3 {
		t.Fatalf("unexpected runes: %#v", build.Runes)
	}
	if len(build.ItemBlocks) != 2 || build.ItemBlocks[1].Items[1].ItemID != 3158 || !build.ItemBlocks[1].Items[1].ChooseOne {
		t.Fatalf("unexpected item blocks: %#v", build.ItemBlocks)
	}
	if len(builds.SpellDuos) != 1 || builds.SpellDuos[0].SpellIDs[0] != 4 || builds.SpellDuos[0].SpellIDs[1] != 12 {
		t.Fatalf("unexpected spell duos: %#v", builds.SpellDuos)
	}
}
