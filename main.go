package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	Version                = "0.4.0"
	defaultTraktURL        = "https://api.trakt.tv"
	plexTVURL              = "https://plex.tv"
	plexClientIdentifier   = "trakt-plex-sync"
	maxAttempts            = 4
	traktPageLimit         = 250
	traktProgressPageLimit = 100
	plexPageSize           = 1000
)

var retryStatuses = map[int]bool{
	http.StatusRequestTimeout:      true,
	http.StatusTooEarly:            true,
	http.StatusTooManyRequests:     true,
	http.StatusInternalServerError: true,
	http.StatusBadGateway:          true,
	http.StatusServiceUnavailable:  true,
	http.StatusGatewayTimeout:      true,
}

type statusError struct {
	method     string
	url        string
	status     int
	retryAfter time.Duration
}

func (e *statusError) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d", e.method, e.url, e.status)
}

func since(start time.Time) time.Duration {
	return time.Since(start).Round(time.Millisecond)
}

func fetch(req *http.Request, timeout time.Duration) ([]byte, http.Header, error) {
	for attempt := 1; ; attempt++ {
		start := time.Now()
		body, header, status, err := fetchOnce(req, timeout)
		slog.Debug("http request",
			"method", req.Method,
			"url", req.URL.Redacted(),
			"attempt", attempt,
			"status", status,
			"bytes", len(body),
			"duration", since(start),
		)
		if err == nil {
			return body, header, nil
		}
		var se *statusError
		isStatus := errors.As(err, &se)
		if (isStatus && !retryStatuses[se.status]) || attempt == maxAttempts || req.Context().Err() != nil {
			return nil, nil, err
		}
		delay := time.Second << (attempt - 1)
		if isStatus && se.retryAfter > 0 {
			delay = se.retryAfter
		}
		slog.Warn("retrying http request",
			"method", req.Method,
			"url", req.URL.Redacted(),
			"attempt", attempt,
			"delay", delay,
			"err", err,
		)
		select {
		case <-time.After(delay):
		case <-req.Context().Done():
			return nil, nil, req.Context().Err()
		}
	}
}

func fetchOnce(req *http.Request, timeout time.Duration) ([]byte, http.Header, int, error) {
	ctx, cancel := context.WithTimeout(req.Context(), timeout)
	defer cancel()
	r := req.Clone(ctx)
	if req.GetBody != nil {
		body, err := req.GetBody()
		if err != nil {
			return nil, nil, 0, err
		}
		r.Body = body
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		return nil, nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, resp.StatusCode, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		se := &statusError{method: req.Method, url: req.URL.Redacted(), status: resp.StatusCode}
		if secs, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && secs > 0 {
			se.retryAfter = time.Duration(secs) * time.Second
		}
		return body, resp.Header, resp.StatusCode, se
	}
	return body, resp.Header, resp.StatusCode, nil
}

func buildURL(baseURL, path string, query url.Values) string {
	u := strings.TrimRight(baseURL, "/") + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	return u
}

type trakt struct {
	baseURL     string
	clientID    string
	accessToken string
}

type traktIDs struct {
	IMDb string `json:"imdb"`
	TMDb int    `json:"tmdb"`
	TVDb int    `json:"tvdb"`
}

type traktWatchedMovie struct {
	Movie struct {
		IDs traktIDs `json:"ids"`
	} `json:"movie"`
}

type traktWatchedShow struct {
	Show struct {
		IDs traktIDs `json:"ids"`
	} `json:"show"`
	Seasons []struct {
		Number   int `json:"number"`
		Episodes []struct {
			Number    int   `json:"number"`
			Completed *bool `json:"completed"`
		} `json:"episodes"`
	} `json:"seasons"`
}

func (t trakt) get(ctx context.Context, path string, query url.Values) ([]byte, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, buildURL(t.baseURL, path, query), nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "trakt-plex-sync/"+Version)
	req.Header.Set("trakt-api-version", "2")
	if t.clientID != "" {
		req.Header.Set("trakt-api-key", t.clientID)
	}
	if t.accessToken != "" {
		req.Header.Set("Authorization", "Bearer "+t.accessToken)
	}
	return fetch(req, 30*time.Second)
}

func traktPages[T any](ctx context.Context, t trakt, path string, query url.Values, limit int) ([]T, error) {
	start := time.Now()
	q := url.Values{}
	for k, v := range query {
		q[k] = v
	}
	q.Set("limit", strconv.Itoa(limit))
	var entries []T
	pageCount := 1
	for page := 1; page <= pageCount; page++ {
		q.Set("page", strconv.Itoa(page))
		body, header, err := t.get(ctx, path, q)
		if err != nil {
			return nil, err
		}
		var batch []T
		if err := json.Unmarshal(body, &batch); err != nil {
			return nil, fmt.Errorf("parse Trakt %s: %w", path, err)
		}
		entries = append(entries, batch...)
		if n, err := strconv.Atoi(header.Get("X-Pagination-Page-Count")); err == nil {
			pageCount = n
		}
	}
	slog.Info("fetched Trakt history", "path", path, "entries", len(entries), "pages", pageCount, "duration", since(start))
	return entries, nil
}

func (t trakt) watchedGUIDs(ctx context.Context) (map[string]bool, error) {
	movies, err := traktPages[traktWatchedMovie](ctx, t, "/users/me/watched/movies", nil, traktPageLimit)
	if err != nil {
		return nil, err
	}
	shows, err := traktPages[traktWatchedShow](ctx, t, "/users/me/watched/shows", url.Values{"extended": {"progress"}}, traktProgressPageLimit)
	if err != nil {
		return nil, err
	}
	return watchedGUIDs(movies, shows), nil
}

func watchedGUIDs(movies []traktWatchedMovie, shows []traktWatchedShow) map[string]bool {
	guids := make(map[string]bool)
	for _, m := range movies {
		ids := m.Movie.IDs
		if ids.TMDb != 0 {
			guids[fmt.Sprintf("tmdb://%d", ids.TMDb)] = true
		}
		if ids.IMDb != "" {
			guids["imdb://"+ids.IMDb] = true
		}
	}
	for _, s := range shows {
		ids := s.Show.IDs
		var showGUIDs []string
		if ids.IMDb != "" {
			showGUIDs = append(showGUIDs, "imdb://"+ids.IMDb)
		}
		if ids.TMDb != 0 {
			showGUIDs = append(showGUIDs, fmt.Sprintf("tmdb://%d", ids.TMDb))
		}
		if ids.TVDb != 0 {
			showGUIDs = append(showGUIDs, fmt.Sprintf("tvdb://%d", ids.TVDb))
		}
		for _, season := range s.Seasons {
			for _, episode := range season.Episodes {
				if episode.Completed != nil && !*episode.Completed {
					continue
				}
				for _, guid := range showGUIDs {
					guids[episodeGUID(guid, season.Number, episode.Number)] = true
				}
			}
		}
	}
	return guids
}

func episodeGUID(showGUID string, season, episode int) string {
	return fmt.Sprintf("%s/s%02de%02d", showGUID, season, episode)
}

func plexTVRequest(ctx context.Context, method, path string, body io.Reader, token string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, plexTVURL+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Client-Identifier", plexClientIdentifier)
	req.Header.Set("X-Plex-Product", "trakt-plex-sync")
	req.Header.Set("X-Plex-Version", Version)
	if token != "" {
		req.Header.Set("X-Plex-Token", token)
	}
	return req, nil
}

func plexSignIn(ctx context.Context, username, password string) (string, error) {
	form := url.Values{"login": {username}, "password": {password}, "rememberMe": {"true"}}
	req, err := plexTVRequest(ctx, http.MethodPost, "/api/v2/users/signin", strings.NewReader(form.Encode()), "")
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	slog.Info("signing in to Plex")
	body, _, err := fetch(req, 30*time.Second)
	if err != nil {
		return "", fmt.Errorf("Plex sign in: %w", err)
	}
	var resp struct {
		AuthToken string `json:"authToken"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return "", fmt.Errorf("parse Plex sign in: %w", err)
	}
	if resp.AuthToken == "" {
		return "", errors.New("Plex sign in returned no token")
	}
	return resp.AuthToken, nil
}

type plexConnection struct {
	URI      string `json:"uri"`
	Protocol string `json:"protocol"`
	Local    bool   `json:"local"`
	Relay    bool   `json:"relay"`
}

type plexResource struct {
	Name        string           `json:"name"`
	Provides    string           `json:"provides"`
	AccessToken string           `json:"accessToken"`
	Connections []plexConnection `json:"connections"`
}

func plexResources(ctx context.Context, token string) ([]plexResource, error) {
	req, err := plexTVRequest(ctx, http.MethodGet, "/api/v2/resources?includeHttps=1&includeRelay=1", nil, token)
	if err != nil {
		return nil, err
	}
	body, _, err := fetch(req, 30*time.Second)
	if err != nil {
		return nil, err
	}
	var resources []plexResource
	if err := json.Unmarshal(body, &resources); err != nil {
		return nil, fmt.Errorf("parse Plex resources: %w", err)
	}
	return resources, nil
}

// Prefer direct remote https connections, then local, then relay.
func sortConnections(conns []plexConnection) []plexConnection {
	conns = slices.Clone(conns)
	rank := func(c plexConnection) int {
		r := 0
		if c.Relay {
			r += 4
		}
		if c.Local {
			r += 2
		}
		if c.Protocol != "https" {
			r++
		}
		return r
	}
	slices.SortStableFunc(conns, func(a, b plexConnection) int { return cmp.Compare(rank(a), rank(b)) })
	return conns
}

func findPlexServer(ctx context.Context, name, accountToken string) (plexServer, error) {
	start := time.Now()
	resources, err := plexResources(ctx, accountToken)
	if err != nil {
		return plexServer{}, err
	}
	i := slices.IndexFunc(resources, func(r plexResource) bool {
		return r.Name == name && slices.Contains(strings.Split(r.Provides, ","), "server")
	})
	if i < 0 {
		return plexServer{}, fmt.Errorf("Plex server %q not found", name)
	}
	res := resources[i]
	token := cmp.Or(res.AccessToken, accountToken)
	for _, c := range sortConnections(res.Connections) {
		s := plexServer{baseURL: c.URI, token: token}
		attrs := []any{"name", name, "protocol", c.Protocol, "local", c.Local, "relay", c.Relay}
		req, err := s.request(ctx, "/identity", nil)
		if err != nil {
			return plexServer{}, err
		}
		if _, _, _, err := fetchOnce(req, 10*time.Second); err != nil {
			slog.Debug("Plex server connection failed", append(attrs, "err", err)...)
			continue
		}
		slog.Info("connected to Plex server", append(attrs, "duration", since(start))...)
		return s, nil
	}
	return plexServer{}, fmt.Errorf("no reachable connection to Plex server %q", name)
}

type plexServer struct {
	baseURL string
	token   string
}

type plexSection struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	Type  string `json:"type"`
}

type plexItem struct {
	RatingKey            string `json:"ratingKey"`
	Title                string `json:"title"`
	GrandparentRatingKey string `json:"grandparentRatingKey"`
	GrandparentTitle     string `json:"grandparentTitle"`
	ParentIndex          *int   `json:"parentIndex"`
	Index                *int   `json:"index"`
	ViewCount            int    `json:"viewCount"`
	// Exact-match field so encoding/json doesn't decode "guid" into Guid.
	PlexGUID string `json:"guid"`
	Guid     []struct {
		ID string `json:"id"`
	} `json:"Guid"`
}

func (item plexItem) guids() []string {
	guids := make([]string, 0, len(item.Guid))
	for _, g := range item.Guid {
		if g.ID != "" {
			guids = append(guids, g.ID)
		}
	}
	return guids
}

type plexResponse struct {
	MediaContainer struct {
		TotalSize int           `json:"totalSize"`
		Directory []plexSection `json:"Directory"`
		Metadata  []plexItem    `json:"Metadata"`
	} `json:"MediaContainer"`
}

func (s plexServer) request(ctx context.Context, path string, query url.Values) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, buildURL(s.baseURL, path, query), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Client-Identifier", plexClientIdentifier)
	req.Header.Set("X-Plex-Product", "trakt-plex-sync")
	req.Header.Set("X-Plex-Version", Version)
	if s.token != "" {
		req.Header.Set("X-Plex-Token", s.token)
	}
	return req, nil
}

func (s plexServer) get(ctx context.Context, path string, query url.Values, header http.Header) (plexResponse, error) {
	req, err := s.request(ctx, path, query)
	if err != nil {
		return plexResponse{}, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	body, _, err := fetch(req, 60*time.Second)
	if err != nil {
		return plexResponse{}, err
	}
	var resp plexResponse
	if len(body) == 0 {
		return resp, nil
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return plexResponse{}, fmt.Errorf("parse Plex %s: %w", path, err)
	}
	return resp, nil
}

func (s plexServer) sections(ctx context.Context) ([]plexSection, error) {
	resp, err := s.get(ctx, "/library/sections", nil, nil)
	if err != nil {
		return nil, err
	}
	return resp.MediaContainer.Directory, nil
}

func (s plexServer) all(ctx context.Context, section string, query url.Values) ([]plexItem, error) {
	var items []plexItem
	path := "/library/sections/" + url.PathEscape(section) + "/all"
	for {
		header := http.Header{}
		header.Set("X-Plex-Container-Start", strconv.Itoa(len(items)))
		header.Set("X-Plex-Container-Size", strconv.Itoa(plexPageSize))
		resp, err := s.get(ctx, path, query, header)
		if err != nil {
			return nil, err
		}
		page := resp.MediaContainer.Metadata
		items = append(items, page...)
		total := resp.MediaContainer.TotalSize
		if len(page) == 0 || (total > 0 && len(items) >= total) || (total == 0 && len(page) < plexPageSize) {
			return items, nil
		}
	}
}

func (s plexServer) scrobble(ctx context.Context, key string, played bool) error {
	path := "/:/unscrobble"
	if played {
		path = "/:/scrobble"
	}
	_, err := s.get(ctx, path, url.Values{"identifier": {"com.plexapp.plugins.library"}, "key": {key}}, nil)
	return err
}

type video struct {
	key    string
	title  string
	played bool
	guids  []string
}

func (s plexServer) videos(ctx context.Context) ([]video, error) {
	sections, err := s.sections(ctx)
	if err != nil {
		return nil, err
	}
	var videos []video
	for _, section := range sections {
		start := time.Now()
		var found []video
		switch section.Type {
		case "movie":
			items, err := s.all(ctx, section.Key, url.Values{"type": {"1"}, "includeGuids": {"1"}})
			if err != nil {
				return nil, err
			}
			for _, item := range items {
				found = append(found, video{key: item.RatingKey, title: item.Title, played: item.ViewCount > 0, guids: item.guids()})
			}
		case "show":
			shows, err := s.all(ctx, section.Key, url.Values{"type": {"2"}, "includeGuids": {"1"}})
			if err != nil {
				return nil, err
			}
			showGUIDs := make(map[string][]string, len(shows))
			for _, show := range shows {
				showGUIDs[show.RatingKey] = show.guids()
			}
			episodes, err := s.all(ctx, section.Key, url.Values{"type": {"4"}})
			if err != nil {
				return nil, err
			}
			for _, ep := range episodes {
				v := video{key: ep.RatingKey, played: ep.ViewCount > 0}
				if ep.ParentIndex != nil && ep.Index != nil {
					v.title = ep.GrandparentTitle + " " + fmt.Sprintf("s%02de%02d", *ep.ParentIndex, *ep.Index)
					for _, guid := range showGUIDs[ep.GrandparentRatingKey] {
						v.guids = append(v.guids, episodeGUID(guid, *ep.ParentIndex, *ep.Index))
					}
				}
				found = append(found, v)
			}
		default:
			slog.Debug("skipping Plex library section", "title", section.Title, "type", section.Type)
			continue
		}
		withGUIDs, played := 0, 0
		for _, v := range found {
			if len(v.guids) > 0 {
				withGUIDs++
			}
			if v.played {
				played++
			}
		}
		slog.Info("scanned Plex library section",
			"title", section.Title,
			"type", section.Type,
			"items", len(found),
			"with_guids", withGUIDs,
			"played", played,
			"duration", since(start),
		)
		videos = append(videos, found...)
	}
	return videos, nil
}

type change struct {
	video
	played bool
}

func planChanges(videos []video, watched map[string]bool) []change {
	var changes []change
	for _, v := range videos {
		if len(v.guids) == 0 {
			continue
		}
		isWatched := slices.ContainsFunc(v.guids, func(g string) bool { return watched[g] })
		if v.played != isWatched {
			changes = append(changes, change{video: v, played: isWatched})
		}
	}
	return changes
}

type config struct {
	traktURL         string
	traktClientID    string
	traktAccessToken string
	plexServerURL    string
	plexServerName   string
	plexToken        string
	plexUsername     string
	plexPassword     string
	dryRun           bool
	verbose          bool
	showVersion      bool
}

func (c config) validate() error {
	if strings.TrimRight(c.traktURL, "/") == defaultTraktURL {
		if c.traktClientID == "" || c.traktAccessToken == "" {
			return errors.New("TRAKT_CLIENT_ID and TRAKT_ACCESS_TOKEN (-trakt-client-id, -trakt-access-token) are required unless TRAKT_API_URL (-trakt-api-url) points at an authenticating proxy")
		}
	}
	if c.plexServerURL == "" {
		if c.plexServerName == "" {
			return errors.New("PLEX_SERVER_URL (-plex-server-url) or PLEX_SERVER_NAME (-plex-server-name) is required")
		}
		if c.plexToken == "" && (c.plexUsername == "" || c.plexPassword == "") {
			return errors.New("PLEX_TOKEN (-plex-token), or PLEX_USERNAME and PLEX_PASSWORD (-plex-username, -plex-password), are required to look up PLEX_SERVER_NAME")
		}
	}
	return nil
}

func (c config) plexServer(ctx context.Context) (plexServer, error) {
	if c.plexServerURL != "" {
		return plexServer{baseURL: c.plexServerURL, token: c.plexToken}, nil
	}
	token := c.plexToken
	if token == "" {
		var err error
		if token, err = plexSignIn(ctx, c.plexUsername, c.plexPassword); err != nil {
			return plexServer{}, err
		}
	}
	return findPlexServer(ctx, c.plexServerName, token)
}

// envFlags is a flag.FlagSet where every flag can also be set by an
// environment variable. Flags take precedence over the environment, and env
// values are applied after parsing so -h never prints them as defaults.
type envFlags struct {
	*flag.FlagSet
	env []envFlag
}

type envFlag struct {
	names []string
	env   string
}

func newEnvFlags(output io.Writer) *envFlags {
	fs := flag.NewFlagSet("trakt-plex-sync", flag.ContinueOnError)
	fs.SetOutput(output)
	return &envFlags{FlagSet: fs}
}

func (f *envFlags) string(p *string, name, env, value, usage string) {
	f.StringVar(p, name, value, fmt.Sprintf("%s (env %s)", usage, env))
	f.env = append(f.env, envFlag{names: []string{name}, env: env})
}

func (f *envFlags) bool(p *bool, name, short, env, usage string) {
	names := []string{name}
	if env != "" {
		usage = fmt.Sprintf("%s (env %s)", usage, env)
	}
	f.BoolVar(p, name, false, usage)
	if short != "" {
		f.BoolVar(p, short, false, "shorthand for -"+name)
		names = append(names, short)
	}
	if env != "" {
		f.env = append(f.env, envFlag{names: names, env: env})
	}
}

func (f *envFlags) parse(args []string, getenv func(string) string) error {
	if err := f.Parse(args); err != nil {
		return err
	}
	set := make(map[string]bool)
	f.Visit(func(fl *flag.Flag) { set[fl.Name] = true })
	for _, e := range f.env {
		v := getenv(e.env)
		if v == "" || slices.ContainsFunc(e.names, func(n string) bool { return set[n] }) {
			continue
		}
		if err := f.Set(e.names[0], v); err != nil {
			return fmt.Errorf("invalid %s %q: %w", e.env, v, err)
		}
	}
	if f.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(f.Args(), " "))
	}
	return nil
}

func parseConfig(args []string, getenv func(string) string, output io.Writer) (config, error) {
	var cfg config
	f := newEnvFlags(output)
	f.string(&cfg.traktURL, "trakt-api-url", "TRAKT_API_URL", defaultTraktURL, "Trakt API base URL")
	f.string(&cfg.traktClientID, "trakt-client-id", "TRAKT_CLIENT_ID", "", "Trakt OAuth client ID")
	f.string(&cfg.traktAccessToken, "trakt-access-token", "TRAKT_ACCESS_TOKEN", "", "Trakt API access token")
	f.string(&cfg.plexServerURL, "plex-server-url", "PLEX_SERVER_URL", "", "Plex Media Server base URL")
	f.string(&cfg.plexServerName, "plex-server-name", "PLEX_SERVER_NAME", "", "Plex Media Server name to look up on plex.tv")
	f.string(&cfg.plexToken, "plex-token", "PLEX_TOKEN", "", "Plex account token")
	f.string(&cfg.plexUsername, "plex-username", "PLEX_USERNAME", "", "Plex email or username")
	f.string(&cfg.plexPassword, "plex-password", "PLEX_PASSWORD", "", "Plex password")
	f.bool(&cfg.dryRun, "dry-run", "n", "DRY_RUN", "show what would be done without making changes")
	f.bool(&cfg.verbose, "verbose", "v", "VERBOSE", "enable verbose logging")
	f.bool(&cfg.showVersion, "version", "V", "", "print version information")
	if err := f.parse(args, getenv); err != nil {
		return config{}, err
	}
	if cfg.showVersion {
		return cfg, nil
	}
	return cfg, cfg.validate()
}

func run(ctx context.Context, level *slog.LevelVar) error {
	start := time.Now()
	cfg, err := parseConfig(os.Args[1:], os.Getenv, os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	if cfg.showVersion {
		fmt.Println(Version)
		return nil
	}
	if cfg.verbose {
		level.Set(slog.LevelDebug)
	}

	slog.Info("starting sync",
		"version", Version,
		"trakt_api_url", cfg.traktURL,
		"trakt_client_id", cfg.traktClientID != "",
		"trakt_access_token", cfg.traktAccessToken != "",
		"plex_server_url", cfg.plexServerURL != "",
		"plex_server_name", cfg.plexServerName,
		"plex_token", cfg.plexToken != "",
		"plex_username", cfg.plexUsername != "",
		"dry_run", cfg.dryRun,
	)

	tr := trakt{baseURL: cfg.traktURL, clientID: cfg.traktClientID, accessToken: cfg.traktAccessToken}
	watched, err := tr.watchedGUIDs(ctx)
	if err != nil {
		return err
	}
	slog.Info("collected Trakt watched guids", "guids", len(watched))

	plex, err := cfg.plexServer(ctx)
	if err != nil {
		return err
	}
	videos, err := plex.videos(ctx)
	if err != nil {
		return err
	}

	changes := planChanges(videos, watched)
	toWatch := 0
	for _, c := range changes {
		if c.played {
			toWatch++
		}
	}
	slog.Info("planned changes",
		"videos", len(videos),
		"watch", toWatch,
		"unwatch", len(changes)-toWatch,
		"dry_run", cfg.dryRun,
	)

	watchedCount, unwatchedCount, failures := 0, 0, 0
	for _, c := range changes {
		action := "unwatched"
		if c.played {
			action = "watched"
		}
		attrs := []any{"rating_key", c.key, "title", c.title}
		if cfg.dryRun {
			slog.Debug("would mark "+action, attrs...)
			continue
		}
		if err := plex.scrobble(ctx, c.key, c.played); err != nil {
			slog.Error("failed to mark "+action, append(attrs, "err", err)...)
			failures++
			continue
		}
		slog.Debug("marked "+action, attrs...)
		if c.played {
			watchedCount++
		} else {
			unwatchedCount++
		}
	}

	slog.Info("finished sync",
		"watched", watchedCount,
		"unwatched", unwatchedCount,
		"failed", failures,
		"dry_run", cfg.dryRun,
		"duration", since(start),
	)
	if failures > 0 {
		return fmt.Errorf("%d changes failed", failures)
	}
	return nil
}

func main() {
	level := new(slog.LevelVar)
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, level)
	stop()
	if err != nil {
		slog.Error("sync failed", "err", err)
		os.Exit(1)
	}
}
