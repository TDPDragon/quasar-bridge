package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	directives "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/api/alicekit/directives"
	response "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/api/alicekit/events/alice_response"
	"google.golang.org/protobuf/types/known/structpb"

	"quasarbridge/internal/playback"
	"quasarbridge/internal/sound"
)

const (
	defaultFkCensorListURL      = "https://raw.githubusercontent.com/fcensor-data/FkCensorData/refs/heads/main/list_v2.json"
	defaultFkCensorCachePath    = "/data/quasar-bridge/fkcensor_cache.json"
	defaultFkCensorRefreshMins  = 20
	defaultFkCensorTimeoutMS    = 15000
	fkCensorMaxListBytes        = 32 << 20
	fkCensorFormatProbeBytes    = 32
	fkCensorAudioFormatMP3      = "MP3"
	fkCensorAudioFormatFLAC     = "FLAC"
	fkCensorAudioFormatAAC      = "AAC"
	fkCensorAudioPrefix         = "/fkc-audio/"
	fkCensorMinRefreshInterval  = 1 * time.Minute
	fkCensorMaxRefreshInterval  = 24 * time.Hour
)

// FkCensorConfig controls uncensored music catalog synchronization and local audio proxying.
type FkCensorConfig struct {
	Disabled         bool   `json:"disabled,omitempty"`
	ListURL          string `json:"list_url,omitempty"`
	CachePath        string `json:"cache_path,omitempty"`
	BaseURL          string `json:"base_url,omitempty"`
	RefreshMinutes   int    `json:"refresh_minutes,omitempty"`
	RequestTimeoutMS int    `json:"request_timeout_ms,omitempty"`
}

// Defaults fills zero-value fields without overriding explicit user settings.
func (c *FkCensorConfig) Defaults() {
	if strings.TrimSpace(c.ListURL) == "" {
		c.ListURL = defaultFkCensorListURL
	}
	if strings.TrimSpace(c.CachePath) == "" {
		c.CachePath = defaultFkCensorCachePath
	}
	if c.RefreshMinutes <= 0 {
		c.RefreshMinutes = defaultFkCensorRefreshMins
	}
	if c.RequestTimeoutMS <= 0 {
		c.RequestTimeoutMS = defaultFkCensorTimeoutMS
	}
}

// Validate verifies FkCensor configuration fields.
func (c FkCensorConfig) Validate() error {
	if c.Disabled {
		return nil
	}
	if c.ListURL != "" {
		u, err := url.Parse(c.ListURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return errors.New("fkcensor.list_url must be a valid HTTP/HTTPS URL")
		}
	}
	if c.BaseURL != "" {
		u, err := url.Parse(c.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return errors.New("fkcensor.base_url must be a valid HTTP/HTTPS URL")
		}
	}
	if c.RefreshMinutes < 0 || c.RefreshMinutes > 1440 {
		return errors.New("fkcensor.refresh_minutes must be between 0 and 1440")
	}
	if c.RequestTimeoutMS < 0 || c.RequestTimeoutMS > 120000 {
		return errors.New("fkcensor.request_timeout_ms must be between 0 and 120000")
	}
	return nil
}

// FkCensorTrack describes one track entry from FkCensorData.
type FkCensorTrack struct {
	ID          string
	RemoteURL   string
	Version     int64
	DurationMS  int64
	Title       string
	Artists     []string
	AlbumTitle  string
	CoverURL    string
	searchText  string
	titleNorm   string
	artistNorm  string
	searchWords []string
}

// DisplayTitle formats a human-readable track label for player UI metadata.
func (t FkCensorTrack) DisplayTitle() string {
	artists := strings.Join(t.Artists, ", ")
	switch {
	case artists != "" && t.Title != "":
		return artists + " — " + t.Title
	case t.Title != "":
		return t.Title
	case artists != "":
		return artists
	default:
		return "Track " + t.ID
	}
}

// FkCensorAlbum groups tracks of a deleted or censored album.
type FkCensorAlbum struct {
	ID          string
	Title       string
	Artists     []string
	Tracks      []FkCensorTrack
	searchText  string
	titleNorm   string
	artistNorm  string
	searchWords []string
}

// FkCensorMatch is the result of matching a refused music request against FkCensorData.
type FkCensorMatch struct {
	Track  FkCensorTrack
	Tracks []FkCensorTrack
	Album  *FkCensorAlbum
	Score  int
}

type fkcIndex struct {
	byID       map[string]FkCensorTrack
	tracks     []FkCensorTrack
	albums     []FkCensorAlbum
	etag       string
	loadedAt   time.Time
}

// FkCensorCatalog maintains an in-memory index of FkCensorData tracks/albums
// and proxies track audio over HTTP for Android TV / Yandex Station Max playback.
type FkCensorCatalog struct {
	cfg    FkCensorConfig
	meta   *http.Client
	stream *http.Client

	mu      sync.RWMutex
	index   *fkcIndex
	formats map[string]string
}

// NewFkCensorCatalog constructs an FkCensorCatalog using cfg defaults and loads any on-disk cache.
func NewFkCensorCatalog(cfg FkCensorConfig) *FkCensorCatalog {
	cfg.Defaults()
	timeout := time.Duration(cfg.RequestTimeoutMS) * time.Millisecond
	c := &FkCensorCatalog{
		cfg:     cfg,
		meta:    &http.Client{Timeout: timeout},
		stream:  &http.Client{Timeout: 0},
		index:   &fkcIndex{byID: map[string]FkCensorTrack{}},
		formats: map[string]string{},
	}
	_ = c.LoadCache()
	return c
}

// Disabled reports whether FkCensor integration is turned off.
func (c *FkCensorCatalog) Disabled() bool {
	return c == nil || c.cfg.Disabled
}

// TrackCount returns the number of indexed audio replacements.
func (c *FkCensorCatalog) TrackCount() int {
	if c == nil {
		return 0
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.index.byID)
}

// Start runs an immediate background sync and refreshes periodically until ctx is canceled.
func (c *FkCensorCatalog) Start(ctx context.Context) {
	if c.Disabled() {
		return
	}
	interval := time.Duration(c.cfg.RefreshMinutes) * time.Minute
	if interval < fkCensorMinRefreshInterval {
		interval = fkCensorMinRefreshInterval
	}
	if interval > fkCensorMaxRefreshInterval {
		interval = fkCensorMaxRefreshInterval
	}
	go func() {
		if err := c.Refresh(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("fkcensor_initial_sync_failed", "error", err, "cached_tracks", c.TrackCount())
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := c.Refresh(ctx); err != nil && ctx.Err() == nil {
					slog.Warn("fkcensor_refresh_failed", "error", err)
				}
			}
		}
	}()
}

// LoadCache loads list_v2.json from disk if present.
func (c *FkCensorCatalog) LoadCache() error {
	if c.Disabled() || c.cfg.CachePath == "" {
		return nil
	}
	data, err := os.ReadFile(c.cfg.CachePath)
	if err != nil {
		return err
	}
	idx, err := parseFkCensorListV2(data)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.index = idx
	c.mu.Unlock()
	slog.Info("fkcensor_cache_loaded", "tracks", len(idx.byID), "albums", len(idx.albums), "path", c.cfg.CachePath)
	return nil
}

// Refresh fetches list_v2.json from ListURL, rebuilds the lookup index, and updates the disk cache.
func (c *FkCensorCatalog) Refresh(ctx context.Context) error {
	if c.Disabled() {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.ListURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "QuasarBridge-FkCensor/1.0")
	c.mu.RLock()
	etag := c.index.etag
	c.mu.RUnlock()
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := c.meta.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fkcensor list HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, fkCensorMaxListBytes+1))
	if err != nil {
		return err
	}
	if len(data) > fkCensorMaxListBytes {
		return errors.New("fkcensor list exceeds max size")
	}
	idx, err := parseFkCensorListV2(data)
	if err != nil {
		return err
	}
	idx.etag = strings.TrimSpace(resp.Header.Get("ETag"))
	c.mu.Lock()
	c.index = idx
	c.mu.Unlock()
	c.saveCache(data)
	slog.Info("fkcensor_synced", "tracks", len(idx.byID), "searchable_tracks", len(idx.tracks), "albums", len(idx.albums))
	return nil
}

func (c *FkCensorCatalog) saveCache(data []byte) {
	path := strings.TrimSpace(c.cfg.CachePath)
	if path == "" {
		return
	}
	dir := filepath.Dir(path)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		slog.Warn("fkcensor_cache_write_failed", "path", path, "error", err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		slog.Warn("fkcensor_cache_rename_failed", "path", path, "error", err)
	}
}

// --- list_v2.json parsing ---

type rawListV2 struct {
	Sources []rawSourceV2 `json:"sources"`
}

type rawSourceV2 struct {
	Albums         map[string]rawAlbumV2   `json:"albums"`
	Tracks         map[string]rawTrackV2   `json:"tracks"`
	TracksStorages []rawTracksStorageV2    `json:"tracksStorages"`
}

type rawArtistRefV2 struct {
	ID   json.RawMessage `json:"id"`
	Name string          `json:"name"`
}

type rawTrackV2 struct {
	Title      string           `json:"title"`
	Artists    []rawArtistRefV2 `json:"artists"`
	CoverURI   string           `json:"coverUri"`
	DurationMS int64            `json:"durationMs"`
}

type rawAlbumV2 struct {
	Title    string             `json:"title"`
	Artists  []rawArtistRefV2   `json:"artists"`
	CoverURI string             `json:"coverUri"`
	Volumes  [][]rawVolumeItem  `json:"volumes"`
}

type rawVolumeItem struct {
	ID string `json:"-"`
}

func (v *rawVolumeItem) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '{' {
		var obj struct {
			ID json.RawMessage `json:"id"`
		}
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return err
		}
		v.ID = parseFlexibleID(obj.ID)
		return nil
	}
	v.ID = parseFlexibleID(trimmed)
	return nil
}

type rawTracksStorageV2 struct {
	URLTemplate string              `json:"urlTemplate"`
	TrackIDs    []rawStorageTrackID `json:"trackIds"`
}

type rawStorageTrackID struct {
	ID         string
	DurationMS int64
	Version    int64
}

func (s *rawStorageTrackID) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '{' {
		var obj struct {
			ID         json.RawMessage `json:"id"`
			DurationMS int64           `json:"durationMs"`
			V          int64           `json:"v"`
		}
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return err
		}
		s.ID = parseFlexibleID(obj.ID)
		s.DurationMS = obj.DurationMS
		s.Version = obj.V
		return nil
	}
	s.ID = parseFlexibleID(trimmed)
	return nil
}

func parseFlexibleID(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	if strings.HasPrefix(trimmed, `"`) {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return strings.TrimSpace(s)
		}
	}
	return trimmed
}

func normalizeURLTemplate(tmpl, trackID string, version int64) string {
	t := strings.TrimSpace(tmpl)
	if t == "" || trackID == "" {
		return ""
	}
	if !strings.HasPrefix(t, "http://") && !strings.HasPrefix(t, "https://") {
		t = "https://" + t
	}
	out := strings.ReplaceAll(t, "%%", url.PathEscape(trackID))
	if version > 0 && !strings.Contains(out, "?") {
		out += "?v=" + strconv.FormatInt(version, 10)
	}
	return out
}

func parseFkCensorListV2(data []byte) (*fkcIndex, error) {
	var parsed rawListV2
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, err
	}
	if len(parsed.Sources) == 0 {
		return nil, errors.New("fkcensor list has no sources")
	}
	idx := &fkcIndex{
		byID:     map[string]FkCensorTrack{},
		loadedAt: time.Now(),
	}

	for _, src := range parsed.Sources {
		for _, storage := range src.TracksStorages {
			for _, item := range storage.TrackIDs {
				if item.ID == "" {
					continue
				}
				remoteURL := normalizeURLTemplate(storage.URLTemplate, item.ID, item.Version)
				if remoteURL == "" {
					continue
				}
				track := FkCensorTrack{
					ID:         item.ID,
					RemoteURL:  remoteURL,
					Version:    item.Version,
					DurationMS: item.DurationMS,
				}
				if meta, ok := src.Tracks[item.ID]; ok {
					track.Title = strings.TrimSpace(meta.Title)
					if track.DurationMS == 0 {
						track.DurationMS = meta.DurationMS
					}
					track.CoverURL = normalizeCoverURL(meta.CoverURI)
					for _, a := range meta.Artists {
						if name := strings.TrimSpace(a.Name); name != "" {
							track.Artists = append(track.Artists, name)
						}
					}
				}
				idx.byID[item.ID] = track
			}
		}

		for albumID, albumMeta := range src.Albums {
			var artists []string
			for _, a := range albumMeta.Artists {
				if name := strings.TrimSpace(a.Name); name != "" {
					artists = append(artists, name)
				}
			}
			albumCover := normalizeCoverURL(albumMeta.CoverURI)
			var albumTracks []FkCensorTrack
			for _, vol := range albumMeta.Volumes {
				for _, item := range vol {
					if item.ID == "" {
						continue
					}
					tr, ok := idx.byID[item.ID]
					if !ok {
						continue
					}
					if tr.AlbumTitle == "" && strings.TrimSpace(albumMeta.Title) != "" {
						tr.AlbumTitle = strings.TrimSpace(albumMeta.Title)
					}
					if len(tr.Artists) == 0 && len(artists) > 0 {
						tr.Artists = slices.Clone(artists)
					}
					if tr.CoverURL == "" && albumCover != "" {
						tr.CoverURL = albumCover
					}
					idx.byID[item.ID] = tr
					albumTracks = append(albumTracks, tr)
				}
			}
			if len(albumTracks) > 0 && strings.TrimSpace(albumMeta.Title) != "" {
				al := FkCensorAlbum{
					ID:      albumID,
					Title:   strings.TrimSpace(albumMeta.Title),
					Artists: artists,
					Tracks:  albumTracks,
				}
				al.titleNorm = normFkCensorText(al.Title)
				al.artistNorm = normFkCensorText(strings.Join(al.Artists, " "))
				al.searchText = strings.TrimSpace(al.artistNorm + " " + al.titleNorm)
				al.searchWords = strings.Fields(al.searchText)
				idx.albums = append(idx.albums, al)
			}
		}
	}

	for id, tr := range idx.byID {
		if tr.Title != "" || len(tr.Artists) > 0 {
			tr.titleNorm = normFkCensorText(tr.Title)
			tr.artistNorm = normFkCensorText(strings.Join(tr.Artists, " "))
			albumNorm := normFkCensorText(tr.AlbumTitle)
			tr.searchText = strings.TrimSpace(strings.Join([]string{tr.artistNorm, tr.titleNorm, albumNorm}, " "))
			tr.searchWords = strings.Fields(tr.searchText)
			idx.byID[id] = tr
			idx.tracks = append(idx.tracks, tr)
		}
	}
	return idx, nil
}

func normalizeCoverURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
		s = "https://" + s
	}
	return strings.ReplaceAll(s, "%%", "400x400")
}

// --- Track lookup & audio_play rewriting ---

// Lookup finds an indexed track matching any of candidateIDs.
func (c *FkCensorCatalog) Lookup(candidateIDs ...string) (FkCensorTrack, bool) {
	if c.Disabled() {
		return FkCensorTrack{}, false
	}
	c.mu.RLock()
	idx := c.index
	c.mu.RUnlock()
	for _, raw := range candidateIDs {
		for _, id := range normalizeCandidateTrackIDs(raw) {
			if tr, ok := idx.byID[id]; ok {
				return tr, true
			}
		}
	}
	return FkCensorTrack{}, false
}

func normalizeCandidateTrackIDs(raw string) []string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	out := []string{s}
	if before, _, ok := strings.Cut(s, ":"); ok && before != "" {
		out = append(out, before)
	}
	for _, prefix := range []string{"track_", "music_"} {
		if trimmed, ok := strings.CutPrefix(s, prefix); ok && trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// HasMatchInResponse logs incoming audio_play metadata and checks whether r contains any directive matching FkCensorData.
func (c *FkCensorCatalog) HasMatchInResponse(r *response.TAliceResponseProto) bool {
	if c.Disabled() || r == nil || r.GetResponse() == nil {
		return false
	}
	matchedAny := false
	for _, d := range r.GetResponse().GetDirectives() {
		if d == nil {
			continue
		}
		if d.GetName() == "apply_player_playback_queue_directive" {
			slog.Info("native_queue_directive_seen",
				"has_payload", d.GetPayload() != nil,
				"raw_len", len(d.GetPayloadRaw()),
				"unknown_len", len(d.ProtoReflect().GetUnknown()),
			)
		}
		if !isAudioPlayDirective(d) {
			continue
		}
		payload, kind, ok := inspectDirectivePayloadMap(d)
		if !ok {
			rawPreview := ""
			if raw := d.GetPayloadRaw(); len(raw) > 0 {
				rawPreview = asciiPreview(raw, 96)
			} else if unk := d.ProtoReflect().GetUnknown(); len(unk) > 0 {
				rawPreview = asciiPreview(unk, 96)
			}
			slog.Info("native_audio_play_seen",
				"directive", d.GetName(),
				"payload_kind", kind,
				"raw_len", len(d.GetPayloadRaw()),
				"unknown_len", len(d.ProtoReflect().GetUnknown()),
				"preview", rawPreview,
				"matched", false,
			)
			continue
		}
		ids := extractDirectiveTrackIDs(payload)
		_, found := c.Lookup(ids...)
		if found {
			matchedAny = true
		} else {
			streamMap, _ := payload["stream"].(map[string]any)
			metaMap, _ := payload["metadata"].(map[string]any)
			origFormat, _ := streamMap["format"].(string)
			slog.Info("native_audio_play_seen",
				"directive", d.GetName(),
				"payload_kind", kind,
				"top_keys", mapKeysList(payload),
				"stream_keys", mapKeysList(streamMap),
				"meta_keys", mapKeysList(metaMap),
				"candidate_ids", ids,
				"matched", false,
				"orig_format", origFormat,
			)
		}
	}
	return matchedAny
}

// RewriteAliceResponse inspects all audio_play / audio_play_prefetch directives inside r
// and replaces stream URLs for tracks present in FkCensorData with local proxy URLs.
func (c *FkCensorCatalog) RewriteAliceResponse(ctx context.Context, r *response.TAliceResponseProto, baseURL string) ([]string, bool) {
	if c.Disabled() || r == nil || r.GetResponse() == nil || strings.TrimSpace(baseURL) == "" {
		return nil, false
	}
	var rewritten []string
	changed := false
	for _, d := range r.GetResponse().GetDirectives() {
		if !isAudioPlayDirective(d) {
			continue
		}
		payload, isRaw, ok := readDirectivePayloadMap(d)
		if !ok {
			continue
		}
		ids := extractDirectiveTrackIDs(payload)
		track, found := c.Lookup(ids...)
		streamMap, _ := payload["stream"].(map[string]any)
		origFormat, _ := streamMap["format"].(string)
		slog.Info("native_audio_play_seen", "directive", d.GetName(), "candidate_ids", ids, "matched", found, "orig_format", origFormat)
		if !found {
			continue
		}
		format := c.DetectFormat(ctx, track)
		localURL := c.LocalTrackURL(baseURL, track.ID, format)
		if streamMap == nil {
			streamMap = map[string]any{}
			payload["stream"] = streamMap
		}
		streamMap["url"] = localURL
		if _, hasURLs := streamMap["urls"]; hasURLs {
			streamMap["urls"] = []any{localURL}
		}
		for _, encKey := range []string{"decode_key", "decodeKey", "encryption", "encryption_type", "aes128crt_key", "alt_urls", "urls_reordered"} {
			delete(streamMap, encKey)
		}
		streamMap["format"] = format
		if _, hasCodec := streamMap["codec"]; hasCodec {
			streamMap["codec"] = strings.ToLower(format)
		}
		if _, hasType := streamMap["type"]; !hasType {
			streamMap["type"] = "Track"
		}
		if track.Title != "" {
			metaMap, _ := payload["metadata"].(map[string]any)
			if metaMap == nil {
				metaMap = map[string]any{}
				payload["metadata"] = metaMap
			}
			metaMap["title"] = track.Title
			if len(track.Artists) > 0 {
				metaMap["subtitle"] = strings.Join(track.Artists, ", ")
			}
		}
		if err := writeDirectivePayloadMap(d, payload, isRaw); err != nil {
			slog.Warn("fkcensor_directive_encode_failed", "track_id", track.ID, "error", err)
			continue
		}
		rewritten = append(rewritten, track.ID)
		changed = true
		slog.Info("fkcensor_track_replaced", "track_id", track.ID, "title", track.DisplayTitle(), "format", format, "local_url", localURL)
	}
	return rewritten, changed
}

// LocalTrackURL builds the station-reachable HTTP streaming URL for a track.
func (c *FkCensorCatalog) LocalTrackURL(baseURL, trackID, format string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	return base + fkCensorAudioPrefix + url.PathEscape(trackID) + extForAudioFormat(format)
}

func extForAudioFormat(format string) string {
	switch strings.ToUpper(format) {
	case fkCensorAudioFormatFLAC:
		return ".flac"
	case fkCensorAudioFormatAAC:
		return ".m4a"
	default:
		return ".mp3"
	}
}

func isAudioPlayDirective(d *directives.TDirective) bool {
	if d == nil {
		return false
	}
	name := d.GetName()
	return name == "audio_play" || name == "audio_play_prefetch"
}

func isAudioSessionStopDirective(d *directives.TDirective) bool {
	if d == nil {
		return false
	}
	name := strings.ToLower(strings.TrimSpace(d.GetName()))
	return name == "clear_queue" || name == "audio_stop"
}

func readDirectivePayloadMap(d *directives.TDirective) (map[string]any, bool, bool) {
	m, kind, ok := inspectDirectivePayloadMap(d)
	return m, kind == "raw_json", ok
}

func inspectDirectivePayloadMap(d *directives.TDirective) (map[string]any, string, bool) {
	if p := d.GetPayload(); p != nil {
		return p.AsMap(), "struct", true
	}
	if raw := d.GetPayloadRaw(); len(raw) > 0 {
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil && m != nil {
			return m, "raw_json", true
		}
		return nil, "raw_nonjson", false
	}
	return nil, "empty", false
}

func mapKeysList(m map[string]any) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func asciiPreview(b []byte, limit int) string {
	if len(b) > limit {
		b = b[:limit]
	}
	out := make([]byte, 0, len(b))
	for _, c := range b {
		if c >= 32 && c < 127 {
			out = append(out, c)
		} else {
			out = append(out, '.')
		}
	}
	return string(out)
}

func writeDirectivePayloadMap(d *directives.TDirective, payload map[string]any, asRaw bool) error {
	if asRaw {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		d.PayloadType = &directives.TDirective_PayloadRaw{PayloadRaw: raw}
		return nil
	}
	st, err := structpb.NewStruct(payload)
	if err != nil {
		return err
	}
	d.PayloadType = &directives.TDirective_Payload{Payload: st}
	return nil
}

func extractDirectiveTrackIDs(payload map[string]any) []string {
	var ids []string
	addAny := func(v any) {
		switch x := v.(type) {
		case string:
			if s := strings.TrimSpace(x); s != "" {
				ids = append(ids, s)
			}
		case float64:
			ids = append(ids, strconv.FormatInt(int64(x), 10))
		case int64:
			ids = append(ids, strconv.FormatInt(x, 10))
		}
	}
	if streamMap, ok := payload["stream"].(map[string]any); ok {
		addAny(streamMap["id"])
		addAny(streamMap["track_id"])
		addAny(streamMap["trackId"])
		addAny(streamMap["music_id"])
	}
	if metaMap, ok := payload["metadata"].(map[string]any); ok {
		if glagol, ok := metaMap["glagol_metadata"].(map[string]any); ok {
			if mm, ok := glagol["music_metadata"].(map[string]any); ok {
				addAny(mm["id"])
				addAny(mm["track_id"])
				addAny(mm["trackId"])
			}
			addAny(glagol["id"])
		}
		if mm, ok := metaMap["music_metadata"].(map[string]any); ok {
			addAny(mm["id"])
		}
		addAny(metaMap["id"])
		addAny(metaMap["track_id"])
		addAny(metaMap["trackId"])
	}
	addAny(payload["track_id"])
	addAny(payload["trackId"])
	return ids
}

// MakeAudioPlayDirective builds a standalone audio_play client_action directive for refused/deleted tracks.
func (c *FkCensorCatalog) MakeAudioPlayDirective(ctx context.Context, track FkCensorTrack, streamID, baseURL string) (*directives.TDirective, error) {
	return c.MakeAudioPlayDirectiveAtOffset(ctx, track, streamID, baseURL, 0)
}

// MakeAudioPlayDirectiveAtOffset builds an audio_play directive for an FkCensor track at offsetMS.
func (c *FkCensorCatalog) MakeAudioPlayDirectiveAtOffset(ctx context.Context, track FkCensorTrack, streamID, baseURL string, offsetMS int64) (*directives.TDirective, error) {
	if offsetMS < 0 {
		offsetMS = 0
	}
	format := c.DetectFormat(ctx, track)
	localURL := c.LocalTrackURL(baseURL, track.ID, format)
	if streamID == "" {
		streamID = newID()
	}
	meta := map[string]any{"title": track.DisplayTitle()}
	if len(track.Artists) > 0 {
		meta["subtitle"] = strings.Join(track.Artists, ", ")
	}
	if track.CoverURL != "" {
		meta["art_image_url"] = track.CoverURL
	}
	payload, err := structpb.NewStruct(map[string]any{
		"stream": map[string]any{
			"id":        streamID,
			"url":       localURL,
			"format":    format,
			"type":      "Track",
			"offset_ms": offsetMS,
		},
		"metadata":    meta,
		"screen_type": "Default",
		"set_pause":   false,
	})
	if err != nil {
		return nil, err
	}
	return &directives.TDirective{
		Type:          "client_action",
		Name:          "audio_play",
		AnalyticsType: "audio_play",
		IsLedSilent:   true,
		PayloadType:   &directives.TDirective_Payload{Payload: payload},
	}, nil
}

// --- Format detection & HTTP audio proxy (/fkc-audio/) ---

// DetectFormat inspects the first few bytes (cached) to identify MP3 vs FLAC vs AAC.
func (c *FkCensorCatalog) DetectFormat(ctx context.Context, track FkCensorTrack) string {
	if c == nil || track.ID == "" {
		return fkCensorAudioFormatMP3
	}
	c.mu.RLock()
	cached, ok := c.formats[track.ID]
	c.mu.RUnlock()
	if ok {
		return cached
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, track.RemoteURL, nil)
	if err != nil {
		return fkCensorAudioFormatMP3
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", fkCensorFormatProbeBytes-1))
	req.Header.Set("User-Agent", "QuasarBridge-FkCensor/1.0")
	resp, err := c.meta.Do(req)
	if err != nil {
		return fkCensorAudioFormatMP3
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return fkCensorAudioFormatMP3
	}
	buf := make([]byte, fkCensorFormatProbeBytes)
	n, _ := io.ReadFull(resp.Body, buf)
	format := sniffAudioFormat(buf[:n])
	c.mu.Lock()
	c.formats[track.ID] = format
	c.mu.Unlock()
	return format
}

func sniffAudioFormat(head []byte) string {
	if bytes.HasPrefix(head, []byte("fLaC")) {
		return fkCensorAudioFormatFLAC
	}
	if bytes.HasPrefix(head, []byte("ID3")) {
		return fkCensorAudioFormatMP3
	}
	if len(head) >= 2 && head[0] == 0xff && (head[1]&0xe0) == 0xe0 {
		return fkCensorAudioFormatMP3
	}
	if len(head) >= 8 && string(head[4:8]) == "ftyp" {
		return fkCensorAudioFormatAAC
	}
	return fkCensorAudioFormatMP3
}

func contentTypeForFormat(format string) string {
	switch format {
	case fkCensorAudioFormatFLAC:
		return "audio/flac"
	case fkCensorAudioFormatAAC:
		return "audio/mp4"
	default:
		return "audio/mpeg"
	}
}

// ServeHTTP streams matching FkCensorData tracks on GET/HEAD /fkc-audio/<trackID>[.ext].
func (c *FkCensorCatalog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if c.Disabled() {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rawID, ok := strings.CutPrefix(r.URL.Path, fkCensorAudioPrefix)
	if !ok || rawID == "" || strings.Contains(rawID, "/") {
		http.NotFound(w, r)
		return
	}
	trackID := stripAudioExtension(rawID)
	track, found := c.Lookup(trackID)
	if !found {
		http.NotFound(w, r)
		return
	}
	upReq, err := http.NewRequestWithContext(r.Context(), r.Method, track.RemoteURL, nil)
	if err != nil {
		http.Error(w, "invalid track url", http.StatusBadGateway)
		return
	}
	upReq.Header.Set("User-Agent", "QuasarBridge-FkCensor/1.0")
	if rng := r.Header.Get("Range"); rng != "" {
		upReq.Header.Set("Range", rng)
	}
	resp, err := c.stream.Do(upReq)
	if err != nil {
		http.Error(w, "upstream track fetch failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		http.Error(w, fmt.Sprintf("upstream returned %d", resp.StatusCode), http.StatusBadGateway)
		return
	}

	c.mu.RLock()
	format, hasFormat := c.formats[track.ID]
	c.mu.RUnlock()

	var headPrefix []byte
	var bodyReader io.Reader = resp.Body
	if !hasFormat && r.Method == http.MethodGet && (resp.StatusCode == http.StatusOK || strings.HasPrefix(resp.Header.Get("Content-Range"), "bytes 0-")) {
		buf := make([]byte, fkCensorFormatProbeBytes)
		n, readErr := io.ReadFull(resp.Body, buf)
		if n > 0 {
			headPrefix = buf[:n]
			format = sniffAudioFormat(headPrefix)
			c.mu.Lock()
			c.formats[track.ID] = format
			c.mu.Unlock()
		} else {
			format = fkCensorAudioFormatMP3
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			http.Error(w, "upstream read error", http.StatusBadGateway)
			return
		}
		bodyReader = io.MultiReader(bytes.NewReader(headPrefix), resp.Body)
	} else if !hasFormat {
		format = fkCensorAudioFormatMP3
	}

	for _, hdr := range []string{"Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Cache-Control"} {
		if val := resp.Header.Get(hdr); val != "" {
			w.Header().Set(hdr, val)
		}
	}
	if w.Header().Get("Accept-Ranges") == "" {
		w.Header().Set("Accept-Ranges", "bytes")
	}
	w.Header().Set("Content-Type", contentTypeForFormat(format))
	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, bodyReader)
}

func stripAudioExtension(s string) string {
	low := strings.ToLower(s)
	for _, ext := range []string{".mp3", ".flac", ".m4a", ".aac"} {
		if strings.HasSuffix(low, ext) {
			return s[:len(s)-len(ext)]
		}
	}
	return s
}

// --- Voice refusal fallback & offline/deleted track search ---

// MatchRefusedQuery checks whether userQuery is a music playback request whose cloud answer refused/failed,
// and resolves a matching track or album from FkCensorData.
func (c *FkCensorCatalog) MatchRefusedQuery(userQuery, aliceText string, cloudRefused bool) (FkCensorMatch, bool) {
	if c.Disabled() || !isMusicVoiceRequest(userQuery) {
		return FkCensorMatch{}, false
	}
	if !cloudRefused && !isMusicRefusalText(aliceText) {
		return FkCensorMatch{}, false
	}
	return c.Search(userQuery)
}

func isMusicVoiceRequest(query string) bool {
	low := normFkCensorText(query)
	if low == "" {
		return false
	}
	for _, excluded := range []string{"ютуб", "youtube", "smarttube", "смарттьюб", "зон", "zona", "лазимед", "lazymedia", "фильм", "сериал", "кино", "клип", "таймер", "будильник", "свет", "розетк", "погод", "новост", "громкост"} {
		if strings.Contains(low, excluded) {
			return false
		}
	}
	words := strings.Fields(low)
	for _, w := range words {
		switch w {
		case "включи", "включить", "поставь", "поставить", "сыграй", "сыграть", "найди", "найти", "поищи", "запусти", "проиграй", "воспроизведи", "послушать", "послушаем", "песню", "песня", "трек", "музыку", "музыка", "альбом":
			return true
		}
	}
	return false
}

func isMusicRefusalText(aliceText string) bool {
	s := normFkCensorText(aliceText)
	if s == "" {
		return false
	}
	for _, marker := range []string{
		"не нашл", "не найден", "не удалось найт", "ничего не нашл",
		"нет в яндекс", "этого трека нет", "такой песни нет", "такого трека нет",
		"песня недоступн", "трек недоступн", "недоступ", "удален", "правообладат",
		"огранич", "подписк", "не могу включ", "не могу найт", "не могу постав",
		"не могу воспроизвест", "не получилось", "к сожалению", "извините", "простите", "увы",
	} {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}

// Search matches a cleaned voice query against indexed FkCensorData tracks and albums.
func (c *FkCensorCatalog) Search(voiceQuery string) (FkCensorMatch, bool) {
	if c.Disabled() {
		return FkCensorMatch{}, false
	}
	cleanQuery, preferAlbum := stripMusicQueryPrefixes(voiceQuery)
	if cleanQuery == "" {
		return FkCensorMatch{}, false
	}
	qTokens := significantTokens(strings.Fields(cleanQuery))
	if len(qTokens) == 0 {
		return FkCensorMatch{}, false
	}

	c.mu.RLock()
	idx := c.index
	c.mu.RUnlock()

	var bestAlbum *FkCensorAlbum
	bestAlbumScore := 0
	for i := range idx.albums {
		al := &idx.albums[i]
		score := scoreCandidate(cleanQuery, qTokens, al.titleNorm, al.artistNorm, al.searchText, al.searchWords)
		if preferAlbum && score > 0 {
			score += 25
		}
		if score > bestAlbumScore {
			bestAlbumScore = score
			bestAlbum = al
		}
	}

	var bestTrack FkCensorTrack
	bestTrackScore := 0
	for _, tr := range idx.tracks {
		score := scoreCandidate(cleanQuery, qTokens, tr.titleNorm, tr.artistNorm, tr.searchText, tr.searchWords)
		if score > bestTrackScore {
			bestTrackScore = score
			bestTrack = tr
		}
	}

	// Also collect artist's tracks when user asked only for an artist name.
	if preferAlbum && bestAlbum != nil && bestAlbumScore >= 60 {
		return FkCensorMatch{Track: bestAlbum.Tracks[0], Tracks: bestAlbum.Tracks, Album: bestAlbum, Score: bestAlbumScore}, true
	}
	if bestTrackScore == 0 && bestAlbumScore == 0 {
		return FkCensorMatch{}, false
	}
	if bestAlbum != nil && bestAlbumScore >= bestTrackScore && bestAlbumScore >= 60 {
		return FkCensorMatch{Track: bestAlbum.Tracks[0], Tracks: bestAlbum.Tracks, Album: bestAlbum, Score: bestAlbumScore}, true
	}
	if bestTrackScore >= 60 {
		return FkCensorMatch{Track: bestTrack, Tracks: []FkCensorTrack{bestTrack}, Score: bestTrackScore}, true
	}
	return FkCensorMatch{}, false
}

func scoreCandidate(cleanQuery string, qTokens []string, titleNorm, artistNorm, fullNorm string, words []string) int {
	if len(qTokens) == 0 || fullNorm == "" {
		return 0
	}
	matched := 0
	for _, qt := range qTokens {
		if tokenMatchesAny(qt, words) {
			matched++
		}
	}
	if matched == 0 {
		return 0
	}
	// Require strong token coverage to prevent accidental matches on common Russian words.
	if len(qTokens) == 1 {
		if len([]rune(qTokens[0])) < 3 || matched != 1 {
			return 0
		}
	} else if matched*4 < len(qTokens)*3 {
		// Wait if artist + partial title both appear, still require at least 2 matches and >= 60%
		if matched < 2 || matched*5 < len(qTokens)*3 {
			return 0
		}
	}
	score := matched * 100 / len(qTokens)
	if titleNorm != "" && strings.Contains(cleanQuery, titleNorm) && len([]rune(titleNorm)) >= 3 {
		score += 40
	}
	if fullNorm == cleanQuery {
		score += 60
	}
	if artistNorm != "" && strings.Contains(cleanQuery, artistNorm) && len([]rune(artistNorm)) >= 3 {
		score += 20
	}
	return score
}

func tokenMatchesAny(qt string, words []string) bool {
	qRunes := []rune(qt)
	for _, w := range words {
		if w == qt {
			return true
		}
		if len(qRunes) >= 4 && len([]rune(w)) >= 4 {
			if strings.HasPrefix(w, qt) || strings.HasPrefix(qt, w) {
				return true
			}
		}
	}
	return false
}

func stripMusicQueryPrefixes(raw string) (string, bool) {
	norm := normFkCensorText(raw)
	words := strings.Fields(norm)
	preferAlbum := false
	stopWords := map[string]bool{
		"алиса": true, "пожалуйста": true, "будь": true, "добра": true,
		"включи": true, "включить": true, "поставь": true, "поставить": true,
		"сыграй": true, "сыграть": true, "найди": true, "найти": true,
		"поищи": true, "запусти": true, "проиграй": true, "воспроизведи": true,
		"хочу": true, "послушать": true, "песню": true, "песня": true,
		"песни": true, "трек": true, "треки": true, "музыку": true, "музыка": true,
		"исполнителя": true, "группу": true, "группы": true, "артиста": true,
		"альбом": true,
	}
	var kept []string
	for _, w := range words {
		if w == "альбом" {
			preferAlbum = true
		}
		if stopWords[w] {
			continue
		}
		kept = append(kept, w)
	}
	return strings.Join(kept, " "), preferAlbum
}

func significantTokens(tokens []string) []string {
	var out []string
	for _, t := range tokens {
		if len([]rune(t)) >= 2 || isAllDigits(t) {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return tokens
	}
	return out
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func normFkCensorText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := true
	for _, r := range strings.ToLower(s) {
		if r == 'ё' {
			r = 'е'
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastSpace = false
		} else if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

func (n *Native) fkcBaseURL() string {
	if n != nil && strings.TrimSpace(n.FkCensorBaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(n.FkCensorBaseURL), "/")
	}
	return "http://127.0.0.1:8443"
}

func (n *Native) prepareFkCensorPlayback(p *nativeRequest, track FkCensorTrack, streamID, baseURL string) error {
	return n.prepareFkCensorPlaybackAtOffset(p, track, streamID, baseURL, 0)
}

func (n *Native) prepareFkCensorPlaybackAtOffset(p *nativeRequest, track FkCensorTrack, streamID, baseURL string, offsetMS int64) error {
	if offsetMS < 0 {
		offsetMS = 0
	}
	dir, err := n.FkCensor.MakeAudioPlayDirectiveAtOffset(p.ctx, track, streamID, baseURL, offsetMS)
	if err != nil {
		return err
	}
	format := cExtractFormatFromDirective(dir)
	req := sound.Request{
		URL:      n.FkCensor.LocalTrackURL(baseURL, track.ID, format),
		StreamID: streamID,
		Title:    track.DisplayTitle(),
		OffsetMS: offsetMS,
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if p.canceled || p.ctx.Err() != nil || n.requests[p.id] != p || p.soundSealed {
		return errors.New("speaker request is no longer active")
	}
	p.soundRequest = &req
	p.soundDirective = dir
	p.soundExtraDirectives = nil
	n.audioQueueStreamID = ""
	n.scPreparedNext = scPreparedTransition{}
	n.scPausedStreamID = ""
	n.scPausedOffsetMS = 0
	n.scCloudCleared = false
	n.scSessionGen++
	return nil
}

func cExtractFormatFromDirective(d *directives.TDirective) string {
	if d == nil || d.GetPayload() == nil {
		return fkCensorAudioFormatMP3
	}
	m := d.GetPayload().AsMap()
	if s, ok := m["stream"].(map[string]any); ok {
		if f, ok := s["format"].(string); ok && f != "" {
			return f
		}
	}
	return fkCensorAudioFormatMP3
}

var (
	scTrackNumPrefixRegex = regexp.MustCompile(`^\d{1,3}\.\s+`)
	localTrackInfoPhrases = []string{
		"что играет", "что сейчас играет", "что играет сейчас", "что тут играет",
		"что звучит", "что сейчас звучит", "что за песня", "что это за песня",
		"кто что за песня играет", "кто что за песня играет сейчас", "что за трек",
		"что это за трек", "что за музыка", "что это за музыка", "что за композиция",
		"какая песня", "какая песня играет", "какая песня сейчас играет",
		"какая сейчас песня", "какая играет песня", "какой трек", "какой трек играет",
		"какой трек сейчас играет", "какой сейчас трек", "какой играет трек",
		"какая музыка играет", "какая композиция", "название песни", "название трека",
		"название", "какое название", "как называется песня", "как называется эта песня",
		"как называется трек", "как называется этот трек", "как называется композиция",
		"скажи название песни", "скажи название трека", "скажи какая песня",
		"подскажи что за песня", "подскажи что за трек", "подскажи какая песня",
	}
	localArtistInfoPhrases = []string{
		"исполнитель", "кто исполнитель", "какой исполнитель", "кто это исполнитель",
		"назови исполнителя", "скажи исполнителя", "подскажи исполнителя", "имя исполнителя",
		"кто поет", "кто сейчас поет", "кто это поет", "кто поет сейчас",
		"кто поет эту песню", "кто поет песню", "кто исполняет", "кто это исполняет",
		"кто исполняет эту песню", "кто играет", "кто сейчас играет", "кто это играет",
		"кто автор", "кто автор песни", "кто автор трека", "кто написал песню",
		"кто написал эту песню", "чья песня", "чья это песня", "чей трек",
		"чей это трек", "какая группа", "какая группа поет", "какая группа играет",
		"что за группа", "что за исполнитель", "что за артист", "какой артист",
		"кто артист", "кто певец", "кто певица",
	}
)

func parseLocalAudioCommand(text string) (string, string) {
	norm := cleanText(text)
	if norm == "" {
		return "", ""
	}
	for _, excluded := range []string{"ютуб", "youtube", "смарттьюб", "smarttube", "зон", "zona", "лазимед", "lazymedia", "airplay", "эйрплей", "видео", "ролик", "фильм", "сериал", "клип"} {
		if strings.Contains(norm, excluded) {
			return "", ""
		}
	}

	switch playback.Command(text) {
	case "next":
		return "next", ""
	case "previous":
		return "prev", ""
	case "restart":
		return "restart", ""
	case "pause":
		return "pause", ""
	case "resume":
		return "resume", ""
	case "stop":
		return "stop", ""
	}

	switch norm {
	case "пропусти", "пропусти трек", "пропусти песню", "пропусти это", "скип", "скипни",
		"не нравится", "не нравится трек", "не нравится песня", "не нравится этот трек", "не нравится эта песня",
		"дизлайк", "поставь дизлайк", "другой трек", "другую песню", "давай дальше":
		return "next", ""
	case "верни назад", "верни предыдущий трек", "верни предыдущую песню", "верни трек назад":
		return "prev", ""
	case "с самого начала", "заново", "включи сначала", "включи с самого начала",
		"повтори эту песню", "повтори этот трек", "повтори":
		return "restart", ""
	case "на паузу":
		return "pause", ""
	case "играй", "играй дальше", "включи обратно":
		return "resume", ""
	case "выключи песню", "выключи трек", "прекрати музыку", "прекрати воспроизведение":
		return "stop", ""
	}

	if slices.Contains(localTrackInfoPhrases, norm) {
		return "info_track", ""
	}
	if slices.Contains(localArtistInfoPhrases, norm) {
		return "info_artist", ""
	}
	// Handle compound questions like "что за песня и кто поет" or "кто поет эту песню сейчас".
	if !containsAnySubstring(norm, "включи", "поставь", "найди", "поищи", "запусти", "таймер", "будильник", "погод") {
		hasArtistWord := containsAnySubstring(norm, "исполнител", "кто поет", "кто исполняет", "кто автор", "чья песня", "чей трек", "чья это песня", "чей это трек", "что за группа", "какая группа", "что за артист", "какой артист")
		hasTrackWord := containsAnySubstring(norm, "что играет", "что сейчас играет", "что за песня", "что за трек", "какая песня", "какой трек", "название песни", "название трека", "как называется песня", "как называется трек", "что звучит")
		if hasArtistWord {
			return "info_artist", ""
		}
		if hasTrackWord {
			return "info_track", ""
		}
	}

	if strings.HasPrefix(norm, "перемота") || strings.HasPrefix(norm, "мотни") || strings.HasPrefix(norm, "прокрути") ||
		((strings.HasPrefix(norm, "на ") || strings.HasPrefix(norm, "с ")) &&
			containsAnySubstring(norm, "секунд", "сек", "минут", "мин", "час", ":")) {
		if seekSpec := parseSeek(norm); strings.HasPrefix(seekSpec, "seek:") {
			return "seek", seekSpec
		}
	}
	return "", ""
}

func containsAnySubstring(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

type playableQueueItem struct {
	URL        string
	Title      string
	Subtitle   string
	Artwork    string
	Format     string
	Source     string
	TrackID    string
	DurationMS int64
}

type localQueueSnapshot struct {
	kind       string
	streamID   string
	item       playableQueueItem
	fkcTrack   FkCensorTrack
	paused     bool
	durationMS int64
}

func (n *Native) resolveLocalQueueStateLocked(playerState sound.PlaybackState) (localQueueSnapshot, bool) {
	if playerState.StreamID != "" {
		if playerState.StreamID == n.scPreparedNext.NextStreamID && n.scPreparedNext.Gen == n.scSessionGen {
			n.promoteSCPreparedLocked()
		}
		if playerState.StreamID == n.audioQueueStreamID && len(n.audioQueue) > 0 && n.audioQueueIndex >= 0 && n.audioQueueIndex < len(n.audioQueue) {
			item := n.audioQueue[n.audioQueueIndex]
			return localQueueSnapshot{
				kind:       "sc",
				streamID:   n.audioQueueStreamID,
				item:       item,
				paused:     strings.EqualFold(playerState.PlayerState, "Paused"),
				durationMS: item.DurationMS,
			}, true
		}
		if playerState.StreamID == n.fkcStreamID && len(n.fkcQueue) > 0 && n.fkcIndex >= 0 && n.fkcIndex < len(n.fkcQueue) {
			tr := n.fkcQueue[n.fkcIndex]
			return localQueueSnapshot{
				kind:     "fkc",
				streamID: n.fkcStreamID,
				fkcTrack: tr,
				paused:   strings.EqualFold(playerState.PlayerState, "Paused"),
			}, true
		}
		return localQueueSnapshot{}, false
	}

	if n.scPausedStreamID != "" && !strings.EqualFold(playerState.PlayerState, "Playing") && !strings.EqualFold(playerState.PlayerState, "Buffering") {
		if n.scPausedStreamID == n.audioQueueStreamID && len(n.audioQueue) > 0 && n.audioQueueIndex >= 0 && n.audioQueueIndex < len(n.audioQueue) {
			item := n.audioQueue[n.audioQueueIndex]
			return localQueueSnapshot{
				kind:       "sc",
				streamID:   n.audioQueueStreamID,
				item:       item,
				paused:     true,
				durationMS: item.DurationMS,
			}, true
		}
		if n.scPausedStreamID == n.fkcStreamID && len(n.fkcQueue) > 0 && n.fkcIndex >= 0 && n.fkcIndex < len(n.fkcQueue) {
			tr := n.fkcQueue[n.fkcIndex]
			return localQueueSnapshot{
				kind:     "fkc",
				streamID: n.fkcStreamID,
				fkcTrack: tr,
				paused:   true,
			}, true
		}
	}
	return localQueueSnapshot{}, false
}

func splitArtistAndTitle(rawTitle, rawArtist string) (string, string) {
	title := strings.TrimSpace(rawTitle)
	artist := strings.TrimSpace(rawArtist)
	for _, sep := range []string{" — ", " – ", " - "} {
		if left, right, ok := strings.Cut(title, sep); ok {
			left = strings.TrimSpace(scTrackNumPrefixRegex.ReplaceAllString(strings.TrimSpace(left), ""))
			right = strings.TrimSpace(right)
			if left != "" && right != "" {
				return left, right
			}
		}
	}
	if strings.EqualFold(artist, title) {
		artist = ""
	}
	return artist, title
}

func formatLocalAudioInfoAnswer(cmd string, snap localQueueSnapshot) string {
	var artist, title string
	if snap.kind == "fkc" {
		artist = strings.TrimSpace(strings.Join(snap.fkcTrack.Artists, ", "))
		title = strings.TrimSpace(snap.fkcTrack.Title)
	} else {
		artist, title = splitArtistAndTitle(snap.item.Title, snap.item.Subtitle)
	}
	if cmd == "info_artist" {
		switch {
		case artist != "" && title != "":
			return fmt.Sprintf("Исполняет %s, трек «%s».", artist, title)
		case artist != "":
			return fmt.Sprintf("Исполнитель — %s.", artist)
		case title != "":
			return fmt.Sprintf("Сейчас играет «%s», но исполнитель не указан.", title)
		default:
			return "Сейчас играет трек с SoundCloud, но его название не указано."
		}
	}
	switch {
	case artist != "" && title != "":
		return fmt.Sprintf("Сейчас играет %s — «%s».", artist, title)
	case title != "":
		return fmt.Sprintf("Сейчас играет «%s».", title)
	case artist != "":
		return fmt.Sprintf("Сейчас играет трек исполнителя %s.", artist)
	default:
		return "Сейчас играет трек с SoundCloud."
	}
}

func computeSeekTargetMS(seekSpec string, currentMS, durationMS int64) int64 {
	parts := strings.Split(seekSpec, ":")
	if len(parts) != 3 {
		return max(0, currentMS)
	}
	sec, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || sec < 0 {
		return max(0, currentMS)
	}
	var target int64
	switch parts[1] {
	case "forward":
		target = currentMS + sec*1000
	case "rewind":
		target = currentMS - sec*1000
	case "to":
		target = sec * 1000
	default:
		target = currentMS
	}
	if target < 0 {
		target = 0
	}
	if durationMS > 2000 && target >= durationMS {
		target = durationMS - 2000
	}
	return target
}

func (n *Native) speakLocalPlaybackAnswer(p *nativeRequest, answer string) {
	n.mu.Lock()
	if p.canceled || p.ctx.Err() != nil || n.requests[p.id] != p {
		n.mu.Unlock()
		return
	}
	p.local = true
	p.route = "playback"
	p.ttsID = newID()
	n.tts[p.ttsID] = p
	gated := p.gated
	if n.OnRoute != nil {
		n.OnRoute(p.id, "playback")
	}
	n.mu.Unlock()
	if gated {
		_ = n.sendCancel(p.ctx, p.id)
	}
	if err := n.reply(p, answer); err != nil {
		slog.Warn("native_reply_failed", "request", requestTag(p.id), "error", err)
	}
}

func (n *Native) maybeStepFkCensor(p *nativeRequest, text string) bool {
	return n.maybeStepAudioQueue(p, text)
}

func (n *Native) maybeStepAudioQueue(p *nativeRequest, text string) bool {
	if n == nil {
		return false
	}
	cmd, seekSpec := parseLocalAudioCommand(text)
	if cmd == "" {
		return false
	}
	playerState := sound.CurrentPlayback(p.ctx)

	n.mu.Lock()
	snap, ok := n.resolveLocalQueueStateLocked(playerState)
	if !ok {
		n.mu.Unlock()
		return false
	}
	currentOffsetMS := playerState.OffsetMS
	if !playerState.OffsetKnown || currentOffsetMS < 0 {
		currentOffsetMS = n.scPausedOffsetMS
	}
	if currentOffsetMS < 0 {
		currentOffsetMS = 0
	}
	baseURL := n.fkcBaseURL()

	switch cmd {
	case "info_track", "info_artist":
		n.mu.Unlock()
		answer := formatLocalAudioInfoAnswer(cmd, snap)
		n.speakLocalPlaybackAnswer(p, answer)
		slog.Info("audio_queue_info", "request", requestTag(p.id), "kind", cmd, "answer", answer)
		return true

	case "pause":
		n.scPausedStreamID = snap.streamID
		n.scPausedOffsetMS = currentOffsetMS
		n.scPreparedNext = scPreparedTransition{}
		p.local = true
		p.route = "playback"
		gated := p.gated
		if n.OnRoute != nil {
			n.OnRoute(p.id, "playback")
		}
		n.mu.Unlock()
		if err := n.queueSound(p.ctx, p, sound.Request{Command: "pause"}); err != nil {
			slog.Warn("audio_queue_pause_failed", "request", requestTag(p.id), "error", err)
			return false
		}
		if gated {
			_ = n.sendCancel(p.ctx, p.id)
		}
		if err := n.reply(p, ""); err != nil {
			slog.Warn("native_reply_failed", "request", requestTag(p.id))
		}
		slog.Info("audio_queue_control", "request", requestTag(p.id), "action", "pause", "offset_ms", currentOffsetMS)
		return true

	case "stop":
		if snap.kind == "sc" {
			n.audioQueueStreamID = ""
		} else {
			n.fkcStreamID = ""
		}
		n.scPreparedNext = scPreparedTransition{}
		n.scPausedStreamID = ""
		n.scPausedOffsetMS = 0
		n.scCloudCleared = false
		n.scSessionGen++
		p.local = true
		p.route = "playback"
		gated := p.gated
		if n.OnRoute != nil {
			n.OnRoute(p.id, "playback")
		}
		n.mu.Unlock()
		if err := n.queueSound(p.ctx, p, sound.Request{Command: "stop"}); err != nil {
			slog.Warn("audio_queue_stop_failed", "request", requestTag(p.id), "error", err)
			return false
		}
		if gated {
			_ = n.sendCancel(p.ctx, p.id)
		}
		if err := n.reply(p, ""); err != nil {
			slog.Warn("native_reply_failed", "request", requestTag(p.id))
		}
		slog.Info("audio_queue_control", "request", requestTag(p.id), "action", "stop")
		return true

	case "resume", "restart", "seek":
		targetOffset := currentOffsetMS
		if cmd == "restart" {
			targetOffset = 0
		} else if cmd == "seek" {
			targetOffset = computeSeekTargetMS(seekSpec, currentOffsetMS, snap.durationMS)
		}
		newStreamID := newID()
		if snap.kind == "sc" {
			n.audioQueueStreamID = newStreamID
			n.scPreparedNext = scPreparedTransition{}
		} else {
			n.fkcStreamID = newStreamID
		}
		p.local = true
		p.route = "playback"
		gated := p.gated
		if n.OnRoute != nil {
			n.OnRoute(p.id, "playback")
		}
		n.mu.Unlock()
		var err error
		if snap.kind == "sc" {
			err = n.prepareQueueItemPlaybackAtOffset(p, snap.item, newStreamID, targetOffset)
		} else {
			err = n.prepareFkCensorPlaybackAtOffset(p, snap.fkcTrack, newStreamID, baseURL, targetOffset)
		}
		if err != nil {
			slog.Warn("audio_queue_control_failed", "request", requestTag(p.id), "action", cmd, "error", err)
			return false
		}
		if gated {
			_ = n.sendCancel(p.ctx, p.id)
		}
		if err := n.reply(p, ""); err != nil {
			slog.Warn("native_reply_failed", "request", requestTag(p.id))
		}
		slog.Info("audio_queue_control", "request", requestTag(p.id), "action", cmd, "offset_ms", targetOffset)
		return true
	}

	// "next" or "prev"
	if snap.kind == "sc" {
		n.scFailStreak = 0
		n.scPausedStreamID = ""
		n.scPausedOffsetMS = 0
		n.scCloudCleared = false
		if cmd == "next" {
			n.mu.Unlock()
			item, streamID, ok := n.nextSoundCloudOrQueueItem(p.ctx, snap.streamID)
			if !ok {
				return false
			}
			n.mu.Lock()
			p.local = true
			p.route = "playback"
			gated := p.gated
			if n.OnRoute != nil {
				n.OnRoute(p.id, "music")
			}
			n.mu.Unlock()
			if err := n.prepareQueueItemPlayback(p, item, streamID); err != nil {
				slog.Warn("audio_queue_step_failed", "request", requestTag(p.id), "error", err)
				return false
			}
			if gated {
				_ = n.sendCancel(p.ctx, p.id)
			}
			if err := n.reply(p, ""); err != nil {
				slog.Warn("native_reply_failed", "request", requestTag(p.id))
			}
			slog.Info("audio_queue_step", "request", requestTag(p.id), "direction", cmd, "track_id", item.TrackID, "title", item.Title, "url", item.URL)
			return true
		}
		if len(n.audioQueue) <= 1 {
			n.mu.Unlock()
			return false
		}
		n.audioQueueIndex = (n.audioQueueIndex - 1 + len(n.audioQueue)) % len(n.audioQueue)
		item := n.audioQueue[n.audioQueueIndex]
		streamID := newID()
		n.audioQueueStreamID = streamID
		n.scPreparedNext = scPreparedTransition{}
		p.local = true
		p.route = "playback"
		gated := p.gated
		if n.OnRoute != nil {
			n.OnRoute(p.id, "music")
		}
		n.mu.Unlock()

		if err := n.prepareQueueItemPlayback(p, item, streamID); err != nil {
			slog.Warn("audio_queue_step_failed", "request", requestTag(p.id), "error", err)
			return false
		}
		if gated {
			_ = n.sendCancel(p.ctx, p.id)
		}
		if err := n.reply(p, ""); err != nil {
			slog.Warn("native_reply_failed", "request", requestTag(p.id))
		}
		slog.Info("audio_queue_step", "request", requestTag(p.id), "direction", cmd, "track_id", item.TrackID, "title", item.Title, "url", item.URL)
		return true
	}

	// FkCensor queue next/prev
	if len(n.fkcQueue) <= 1 {
		n.mu.Unlock()
		return false
	}
	if cmd == "next" {
		n.fkcIndex = (n.fkcIndex + 1) % len(n.fkcQueue)
	} else {
		n.fkcIndex = (n.fkcIndex - 1 + len(n.fkcQueue)) % len(n.fkcQueue)
	}
	track := n.fkcQueue[n.fkcIndex]
	streamID := newID()
	n.fkcStreamID = streamID
	n.scPausedStreamID = ""
	n.scPausedOffsetMS = 0
	p.local = true
	p.route = "playback"
	gated := p.gated
	if n.OnRoute != nil {
		n.OnRoute(p.id, "music")
	}
	n.mu.Unlock()

	if err := n.prepareFkCensorPlayback(p, track, streamID, baseURL); err != nil {
		slog.Warn("fkcensor_step_failed", "request", requestTag(p.id), "error", err)
		return false
	}
	if gated {
		_ = n.sendCancel(p.ctx, p.id)
	}
	if err := n.reply(p, ""); err != nil {
		slog.Warn("native_reply_failed", "request", requestTag(p.id))
	}
	slog.Info("fkcensor_queue_step", "request", requestTag(p.id), "direction", cmd, "track_id", track.ID, "title", track.DisplayTitle())
	return true
}

func (n *Native) prepareQueueItemPlayback(p *nativeRequest, item playableQueueItem, streamID string) error {
	return n.prepareQueueItemPlaybackAtOffset(p, item, streamID, 0)
}

func (n *Native) prepareQueueItemPlaybackAtOffset(p *nativeRequest, item playableQueueItem, streamID string, offsetMS int64) error {
	if offsetMS < 0 {
		offsetMS = 0
	}
	dir, resolvedStreamID, err := buildAudioPlayDirectiveAtOffset(item, streamID, offsetMS)
	if err != nil {
		return err
	}
	var extra []*soundDirective
	if item.Source == queueSourceSoundCloud {
		extra = []*soundDirective{makeSoundCloudNextDirective(resolvedStreamID, item.TrackID)}
	}
	req := sound.Request{
		URL:      item.URL,
		StreamID: resolvedStreamID,
		Title:    item.Title,
		OffsetMS: offsetMS,
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if p.canceled || p.ctx.Err() != nil || n.requests[p.id] != p || p.soundSealed {
		return errors.New("speaker request is no longer active")
	}
	p.soundRequest = &req
	p.soundDirective = dir
	p.soundExtraDirectives = extra
	n.scPausedStreamID = ""
	n.scPausedOffsetMS = 0
	n.scCloudCleared = false
	return nil
}
