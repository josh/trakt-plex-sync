package main

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestWatchedGUIDs(t *testing.T) {
	var movies []traktWatchedMovie
	if err := json.Unmarshal([]byte(`[
		{"movie": {"ids": {"trakt": 1, "imdb": "tt0111161", "tmdb": 278}}},
		{"movie": {"ids": {"trakt": 2, "imdb": null, "tmdb": 550, "tvdb": 99}}}
	]`), &movies); err != nil {
		t.Fatal(err)
	}
	var shows []traktWatchedShow
	if err := json.Unmarshal([]byte(`[
		{
			"show": {"ids": {"trakt": 3, "imdb": "tt0903747", "tmdb": 1396, "tvdb": 81189}},
			"seasons": [
				{"number": 0, "episodes": [{"number": 1}]},
				{"number": 1, "episodes": [{"number": 2, "completed": true}, {"number": 3, "completed": false}]}
			]
		}
	]`), &shows); err != nil {
		t.Fatal(err)
	}

	got := watchedGUIDs(movies, shows)
	want := []string{
		"imdb://tt0111161",
		"tmdb://278",
		"tmdb://550",
		"imdb://tt0903747/s00e01",
		"tmdb://1396/s00e01",
		"tvdb://81189/s00e01",
		"imdb://tt0903747/s01e02",
		"tmdb://1396/s01e02",
		"tvdb://81189/s01e02",
	}
	for _, guid := range want {
		if !got[guid] {
			t.Errorf("missing %s", guid)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %d guids, want %d: %v", len(got), len(want), got)
	}
}

func TestEpisodeGUID(t *testing.T) {
	if got := episodeGUID("tvdb://81189", 1, 2); got != "tvdb://81189/s01e02" {
		t.Errorf("got %s", got)
	}
	if got := episodeGUID("tvdb://81189", 10, 123); got != "tvdb://81189/s10e123" {
		t.Errorf("got %s", got)
	}
}

func TestPlanChanges(t *testing.T) {
	videos := []video{
		{key: "1", guids: []string{"imdb://tt1"}},
		{key: "2", guids: []string{"imdb://tt2"}, played: true},
		{key: "3", guids: []string{"imdb://tt3", "tmdb://3"}},
		{key: "4", guids: []string{"imdb://tt4"}, played: true},
		{key: "5", played: true},
	}
	watched := map[string]bool{"imdb://tt1": true, "imdb://tt2": true, "tmdb://3": true}
	var got []string
	for _, c := range planChanges(videos, watched) {
		got = append(got, c.key+":"+map[bool]string{true: "watch", false: "unwatch"}[c.played])
	}
	want := []string{"1:watch", "3:watch", "4:unwatch"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestSortConnections(t *testing.T) {
	conns := []plexConnection{
		{URI: "relay", Protocol: "https", Relay: true},
		{URI: "local", Protocol: "https", Local: true},
		{URI: "remote-http", Protocol: "http"},
		{URI: "remote-https", Protocol: "https"},
	}
	var got []string
	for _, c := range sortConnections(conns) {
		got = append(got, c.URI)
	}
	want := []string{"remote-https", "remote-http", "local", "relay"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name string
		cfg  config
		ok   bool
	}{
		{"tokens", config{traktURL: defaultTraktURL, traktClientID: "id", traktAccessToken: "tok", plexServerName: "srv", plexToken: "tok"}, true},
		{"plex username password", config{traktURL: defaultTraktURL, traktClientID: "id", traktAccessToken: "tok", plexServerName: "srv", plexUsername: "u", plexPassword: "p"}, true},
		{"proxies", config{traktURL: "http://trakt-proxy", plexServerURL: "http://plex-proxy"}, true},
		{"plex server url with token", config{traktURL: "http://trakt-proxy", plexServerURL: "http://plex:32400", plexToken: "tok"}, true},
		{"missing trakt token", config{traktURL: defaultTraktURL, traktClientID: "id", plexServerURL: "http://plex-proxy"}, false},
		{"default trakt url with slash", config{traktURL: defaultTraktURL + "/", plexServerURL: "http://plex-proxy"}, false},
		{"missing plex server", config{traktURL: "http://trakt-proxy", plexToken: "tok"}, false},
		{"missing plex credentials", config{traktURL: "http://trakt-proxy", plexServerName: "srv", plexUsername: "u"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.validate()
			if (err == nil) != tt.ok {
				t.Errorf("validate() = %v, want ok=%v", err, tt.ok)
			}
		})
	}
}

func testTrakt(t *testing.T) trakt {
	t.Helper()
	tr := trakt{
		baseURL:     envString("TRAKT_API_URL", defaultTraktURL),
		clientID:    os.Getenv("TRAKT_CLIENT_ID"),
		accessToken: os.Getenv("TRAKT_ACCESS_TOKEN"),
	}
	if tr.baseURL == defaultTraktURL && (tr.clientID == "" || tr.accessToken == "") {
		t.Skip("TRAKT_CLIENT_ID and TRAKT_ACCESS_TOKEN, or TRAKT_API_URL, not set")
	}
	return tr
}

func testPlex(t *testing.T) plexServer {
	t.Helper()
	cfg := config{
		plexServerURL:  os.Getenv("PLEX_SERVER_URL"),
		plexServerName: os.Getenv("PLEX_SERVER_NAME"),
		plexToken:      os.Getenv("PLEX_TOKEN"),
	}
	if cfg.plexServerURL == "" && (cfg.plexServerName == "" || cfg.plexToken == "") {
		t.Skip("PLEX_SERVER_URL, or PLEX_SERVER_NAME and PLEX_TOKEN, not set")
	}
	s, err := cfg.plexServer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestTraktWatched(t *testing.T) {
	tr := testTrakt(t)
	guids, err := tr.watchedGUIDs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(guids) == 0 {
		t.Fatal("got no watched guids")
	}
	for guid := range guids {
		if !strings.HasPrefix(guid, "imdb://") && !strings.HasPrefix(guid, "tmdb://") && !strings.HasPrefix(guid, "tvdb://") {
			t.Errorf("unexpected guid %q", guid)
		}
	}
}

func TestPlexVideos(t *testing.T) {
	s := testPlex(t)
	videos, err := s.videos(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(videos) == 0 {
		t.Fatal("got no videos")
	}
	withGUIDs := 0
	for _, v := range videos {
		if v.key == "" {
			t.Errorf("video without rating key: %+v", v)
		}
		if len(v.guids) > 0 {
			withGUIDs++
		}
	}
	if withGUIDs == 0 {
		t.Error("no videos have guids")
	}
	t.Logf("%d videos, %d with guids", len(videos), withGUIDs)
}
