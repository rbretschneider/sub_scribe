package library

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"sub_scribe/internal/descclean"
	"sub_scribe/internal/domain"
	"sub_scribe/internal/events"
	"sub_scribe/internal/jobs"
	"sub_scribe/internal/naming"
	"sub_scribe/internal/pacing"
	"sub_scribe/internal/ytdlp"
)

// scanNowPriority ranks a user-requested scan above routine scheduled work so it
// runs promptly.
const scanNowPriority = 10

// defaultIndexFrequency is applied when a source is created without an explicit
// re-scan cadence, so every source is polled on a sensible schedule.
const defaultIndexFrequency = 6 * time.Hour

// errURLRequired is returned by AddSource/UpdateSource when the URL is blank. The
// name may be blank: it is auto-filled from the channel name on first index.
var errURLRequired = errors.New("source url must not be empty")

// maxContentRatingLength bounds a source's content rating. Real ratings are
// short codes ("TV-MA", "FSK 18"); anything longer is a paste mistake that
// would end up rendered inside every sidecar.
const maxContentRatingLength = 20

// Deps bundles the collaborators the Service needs. Every field is an interface
// (or a stateless value type) so the core depends on abstractions and each
// collaborator can be replaced with a fake in tests.
type Deps struct {
	Sources      SourceRepo
	Media        MediaRepo
	Profiles     ProfileRepo
	Tasks        TaskEnqueuer
	Queue        QueueMaintain
	Runner       ytdlp.Runner
	Naming       *naming.Renderer
	Metadata     MetadataWriter
	Artwork      ArtworkWriter
	Feed         FeedWriter
	Notifier     Notifier
	SponsorBlock SponsorBlockBuilder
	Hook         PostDownloadHook
	Events       events.Publisher
	Clock        jobs.Clock
	// DownloadPace rations how often a download may start. Nil means unpaced,
	// which is what tests and a deliberately disabled configuration both want.
	DownloadPace DownloadPacer
	// Cooldown makes a provider's throttle backoff global: once a scan or
	// download is rate-limited, every task bound for that provider waits out the
	// window instead of hammering it in turn. Nil disables the global cooldown
	// (per-task backoff still applies).
	Cooldown *pacing.Cooldown
	MediaDir string
	// TempDir is handed to yt-dlp as its scratch space so partial downloads never
	// touch MediaDir. Empty leaves yt-dlp's default in place.
	TempDir     string
	CookiesPath string
	// JobRetention is how long finished queue entries are kept. Zero keeps them
	// forever.
	JobRetention time.Duration

	// Cleaner applies description cleanup. Nil means no cleanup anywhere, whatever
	// a source's setting says.
	Cleaner *descclean.Cleaner
	// History supplies a channel's stored descriptions to the repetition layer.
	// Nil switches that layer off; the other layers still run.
	History ChannelHistory
	// Duplicates answers whether any source already tracks an external id, which
	// is what keeps a video cross-listed in several VHX collections from being
	// downloaded once per collection. Nil switches the check off.
	Duplicates DuplicateIndex
	// BatchBudget and PreviewBudget bound cleaning time for one batch of writes
	// and for one detail-page preview. Zero uses the defaults.
	BatchBudget   time.Duration
	PreviewBudget time.Duration
}

// Service is sub_scribe's application core. It coordinates repositories, yt-dlp,
// naming, metadata, and feeds to satisfy the user-facing and background-task
// interfaces, blocking on no slow work in the request path.
type Service struct {
	deps Deps
}

// NewService constructs a Service from its dependencies.
func NewService(deps Deps) *Service {
	return &Service{deps: deps}
}

// Compile-time assertions that Service implements every client interface.
var (
	_ SourceService  = (*Service)(nil)
	_ ProfileService = (*Service)(nil)
	_ Indexer        = (*Service)(nil)
	_ Downloader     = (*Service)(nil)
	_ Retainer       = (*Service)(nil)
	_ Redownloader   = (*Service)(nil)
	_ LibraryReader  = (*Service)(nil)
)

// AddSource validates the input, persists a new enabled source, and enqueues a
// single index task for it. It returns immediately without invoking yt-dlp, so
// adding a source is instant regardless of how large its collection is.
func (s *Service) AddSource(ctx context.Context, input AddSourceInput) (domain.Source, error) {
	normalized, err := s.normalizeAndValidate(ctx, input)
	if err != nil {
		return domain.Source{}, err
	}

	now := s.deps.Clock.Now()
	source := sourceFromInput(normalized, now)
	source.Enabled = true
	source.FeedToken = domain.NewFeedToken()

	id, err := s.deps.Sources.Create(ctx, source)
	if err != nil {
		return domain.Source{}, fmt.Errorf("create source: %w", err)
	}
	source.ID = id

	task := jobs.NewTask(jobs.TaskIndexSource, now).ForSource(id)
	if _, err := s.deps.Tasks.Enqueue(ctx, task); err != nil {
		return domain.Source{}, fmt.Errorf("enqueue index task: %w", err)
	}
	return source, nil
}

// GetSource returns a single source by id.
func (s *Service) GetSource(ctx context.Context, id int64) (domain.Source, error) {
	return s.deps.Sources.Get(ctx, id)
}

// ListSources returns all tracked sources.
func (s *Service) ListSources(ctx context.Context) ([]domain.Source, error) {
	return s.deps.Sources.List(ctx)
}

// UpdateSource revalidates the input and persists the changes, preserving the
// source's identity, enabled state, and indexing history.
func (s *Service) UpdateSource(ctx context.Context, id int64, input AddSourceInput) (domain.Source, error) {
	existing, err := s.deps.Sources.Get(ctx, id)
	if err != nil {
		return domain.Source{}, fmt.Errorf("get source: %w", err)
	}

	normalized, err := s.normalizeAndValidate(ctx, input)
	if err != nil {
		return domain.Source{}, err
	}

	now := s.deps.Clock.Now()
	source := sourceFromInput(normalized, now)
	source.ID = existing.ID
	source.Enabled = existing.Enabled
	source.LastIndexedAt = existing.LastIndexedAt
	// The feed token survives edits: rotating it would silently break every
	// podcast app already subscribed to the tokenized feed URL.
	source.FeedToken = existing.FeedToken
	source.CreatedAt = existing.CreatedAt

	if err := s.deps.Sources.Update(ctx, source); err != nil {
		return domain.Source{}, fmt.Errorf("update source: %w", err)
	}
	if descriptionSettingsChanged(existing, source) || existing.ContentRating != source.ContentRating {
		s.requestSidecarRefresh(ctx, source.ID)
	}
	return source, nil
}

// SetSourceEnabled pauses or resumes a source. A paused source is skipped by the
// scheduler, so no new scans are started and nothing new is discovered — but its
// settings and everything already downloaded are left untouched, which is what
// makes pausing a safe alternative to deleting.
func (s *Service) SetSourceEnabled(ctx context.Context, id int64, enabled bool) error {
	source, err := s.deps.Sources.Get(ctx, id)
	if err != nil {
		return fmt.Errorf("get source: %w", err)
	}
	if source.Enabled == enabled {
		return nil
	}

	source.Enabled = enabled
	source.UpdatedAt = s.deps.Clock.Now()
	if err := s.deps.Sources.Update(ctx, source); err != nil {
		return fmt.Errorf("update source: %w", err)
	}
	slog.InfoContext(ctx, "source availability changed",
		"source_id", id, "name", source.Name, "enabled", enabled)
	return nil
}

// DeleteSource removes a source. By default only sub_scribe's records go: the
// downloaded videos stay on disk, so the decision is reversible and re-adding the
// source adopts the existing files. When opts.DeleteFiles is set the media files
// are deleted too, which is not reversible.
//
// Files are removed before the source, because deleting the source cascades its
// media rows away and those rows are the only record of where the files live.
func (s *Service) DeleteSource(ctx context.Context, id int64, opts DeleteSourceOptions) error {
	if opts.DeleteFiles {
		removed, err := s.deleteSourceFiles(ctx, id)
		if err != nil {
			return err
		}
		slog.WarnContext(ctx, "deleted downloaded files with source", "source_id", id, "files", removed)
	}
	return s.deps.Sources.Delete(ctx, id)
}

// RequestScan enqueues an immediate, high-priority index task for a source so a
// user can force a scan without waiting for the schedule. It confirms the source
// exists first so a bad id fails loudly instead of queuing dead work.
func (s *Service) RequestScan(ctx context.Context, id int64) error {
	source, err := s.deps.Sources.Get(ctx, id)
	if err != nil {
		return fmt.Errorf("get source: %w", err)
	}
	if source.CollectionType == domain.CollectionSingles {
		return nil // nothing to scan: the singles bucket tracks no remote collection
	}
	task := jobs.NewTask(jobs.TaskIndexSource, s.deps.Clock.Now()).ForSource(id)
	task.Priority = scanNowPriority
	if _, err := s.deps.Tasks.Enqueue(ctx, task); err != nil {
		return fmt.Errorf("enqueue scan: %w", err)
	}
	return nil
}

// sourceFromInput maps validated input onto a domain.Source with fresh
// timestamps. Callers set ID and lifecycle fields (Enabled, LastIndexedAt).
func sourceFromInput(input AddSourceInput, now time.Time) domain.Source {
	return domain.Source{
		Name:               input.Name,
		URL:                input.URL,
		CollectionType:     input.CollectionType,
		MediaProfileID:     input.MediaProfileID,
		IndexFrequency:     input.IndexFrequency,
		CookieBehavior:     input.CookieBehavior,
		DownloadCutoff:     input.DownloadCutoff,
		CutoffWindow:       input.CutoffWindow,
		TitleFilterPattern: input.TitleFilterPattern,
		ShortsRule:         input.ShortsRule,
		LivestreamsRule:    input.LivestreamsRule,
		RetentionAfter:     input.RetentionAfter,

		DescriptionCleanup:       input.DescriptionCleanup,
		DescriptionStripPatterns: input.DescriptionStripPatterns,

		ContentRating: input.ContentRating,

		CreatedAt: now,
		UpdatedAt: now,
	}
}

// normalizeAndValidate applies defaults and rejects malformed input. It returns
// a normalized copy leaving the caller's value untouched.
func (s *Service) normalizeAndValidate(ctx context.Context, input AddSourceInput) (AddSourceInput, error) {
	// A blank name is allowed: it is filled from the channel name on first index.
	input.Name = strings.TrimSpace(input.Name)
	if strings.TrimSpace(input.URL) == "" {
		return input, errURLRequired
	}
	input.URL = domain.NormalizeYouTubeURL(input.URL)
	if !input.CollectionType.IsValid() {
		return input, fmt.Errorf("invalid collection type %q", input.CollectionType)
	}
	if input.CollectionType == domain.CollectionVHX {
		input.URL = ensureHTTPSScheme(input.URL)
	}
	if !input.CookieBehavior.IsValid() {
		return input, fmt.Errorf("invalid cookie behavior %q", input.CookieBehavior)
	}

	if input.IndexFrequency == 0 {
		input.IndexFrequency = defaultIndexFrequency
	}
	if input.ShortsRule == "" {
		input.ShortsRule = domain.InclusionInclude
	}
	if input.LivestreamsRule == "" {
		input.LivestreamsRule = domain.InclusionInclude
	}
	if !input.ShortsRule.IsValid() {
		return input, fmt.Errorf("invalid shorts rule %q", input.ShortsRule)
	}
	if !input.LivestreamsRule.IsValid() {
		return input, fmt.Errorf("invalid livestreams rule %q", input.LivestreamsRule)
	}

	if input.TitleFilterPattern != "" {
		if _, err := regexp.Compile(input.TitleFilterPattern); err != nil {
			return input, fmt.Errorf("invalid title filter pattern: %w", err)
		}
	}
	input.ContentRating = strings.TrimSpace(input.ContentRating)
	if len(input.ContentRating) > maxContentRatingLength {
		return input, fmt.Errorf("content rating is too long (over %d characters)", maxContentRatingLength)
	}
	if input.DescriptionCleanup == "" {
		input.DescriptionCleanup = domain.DescriptionCleanupOff
	}
	if !input.DescriptionCleanup.IsValid() {
		return input, fmt.Errorf("invalid description cleanup %q", input.DescriptionCleanup)
	}
	// Re-checked here as well as in the form so every caller gets the same limits;
	// the stored list is the normalised one.
	patterns, err := descclean.ParsePatterns(input.DescriptionStripPatterns)
	if err != nil {
		return input, fmt.Errorf("description strip patterns: %w", err)
	}
	input.DescriptionStripPatterns = descclean.Sources(patterns)
	if len(input.DescriptionStripPatterns) == 0 {
		input.DescriptionStripPatterns = nil
	}
	if _, err := s.deps.Profiles.Get(ctx, input.MediaProfileID); err != nil {
		return input, fmt.Errorf("media profile: %w", err)
	}
	return input, nil
}

// CreateProfile validates the profile's naming template and persists it.
func (s *Service) CreateProfile(ctx context.Context, profile domain.MediaProfile) (domain.MediaProfile, error) {
	profile = withMetadataDefault(profile)
	if err := s.validateProfile(profile); err != nil {
		return domain.MediaProfile{}, err
	}
	now := s.deps.Clock.Now()
	profile.CreatedAt = now
	profile.UpdatedAt = now

	id, err := s.deps.Profiles.Create(ctx, profile)
	if err != nil {
		return domain.MediaProfile{}, fmt.Errorf("create profile: %w", err)
	}
	profile.ID = id
	return profile, nil
}

// dashboardListLimit caps how many items each dashboard panel shows.
const dashboardListLimit = 12

// retentionQueueLimit caps how many items the retention queue panel shows.
const retentionQueueLimit = 30

// Overview assembles the dashboard summary in one call: source count, per-status
// counts, storage used, and the in-flight, queued, and recently archived items.
func (s *Service) Overview(ctx context.Context) (Overview, error) {
	sources, err := s.deps.Sources.List(ctx)
	if err != nil {
		return Overview{}, fmt.Errorf("overview sources: %w", err)
	}
	counts, err := s.deps.Media.CountsByStatus(ctx)
	if err != nil {
		return Overview{}, fmt.Errorf("overview counts: %w", err)
	}
	storage, err := s.deps.Media.TotalDownloadedBytes(ctx)
	if err != nil {
		return Overview{}, fmt.Errorf("overview storage: %w", err)
	}
	downloading, err := s.deps.Media.ListWithSource(ctx, MediaQuery{Status: domain.MediaDownloading, Limit: dashboardListLimit})
	if err != nil {
		return Overview{}, fmt.Errorf("overview downloading: %w", err)
	}
	queued, err := s.deps.Media.ListWithSource(ctx, MediaQuery{Status: domain.MediaPending, Limit: dashboardListLimit})
	if err != nil {
		return Overview{}, fmt.Errorf("overview queued: %w", err)
	}
	recent, err := s.deps.Media.ListWithSource(ctx, MediaQuery{Status: domain.MediaDownloaded, Limit: dashboardListLimit})
	if err != nil {
		return Overview{}, fmt.Errorf("overview recent: %w", err)
	}
	retentionQueue, err := s.deps.Media.ListSlatedForDeletion(ctx, retentionQueueLimit)
	if err != nil {
		return Overview{}, fmt.Errorf("overview retention queue: %w", err)
	}

	total := 0
	for _, count := range counts {
		total += count
	}
	return Overview{
		SourceCount:    len(sources),
		Counts:         counts,
		TotalMedia:     total,
		StorageBytes:   storage,
		Downloading:    downloading,
		Queued:         queued,
		Recent:         recent,
		RetentionQueue: retentionQueue,
	}, nil
}

// ListMedia returns media newest-first, optionally filtered to a single status.
func (s *Service) ListMedia(ctx context.Context, query MediaQuery) ([]MediaListItem, error) {
	return s.deps.Media.ListWithSource(ctx, query)
}

// SourceStats returns what each source has downloaded, keyed by source id.
func (s *Service) SourceStats(ctx context.Context) (map[int64]SourceStats, error) {
	return s.deps.Media.StatsBySource(ctx)
}

// GetMedia returns a single archived item with its source name.
func (s *Service) GetMedia(ctx context.Context, id int64) (MediaListItem, error) {
	return s.deps.Media.GetWithSource(ctx, id)
}

// RetryMedia puts an item back in the download queue. It exists so a failed or
// unavailable video is never a dead end in the UI: whatever went wrong, the user
// has a way to ask for it again once they have addressed the cause.
func (s *Service) RetryMedia(ctx context.Context, id int64) error {
	media, err := s.deps.Media.Get(ctx, id)
	if err != nil {
		return fmt.Errorf("get media: %w", err)
	}

	now := s.deps.Clock.Now()
	if err := s.deps.Media.SetStatus(ctx, id, domain.MediaPending, now); err != nil {
		return fmt.Errorf("reset media status: %w", err)
	}

	task := jobs.NewTask(jobs.TaskDownloadMedia, now).
		ForSource(media.SourceID).ForMedia(id)
	task.Priority = scanNowPriority
	if _, err := s.deps.Tasks.Enqueue(ctx, task); err != nil {
		return fmt.Errorf("enqueue retry download: %w", err)
	}
	return nil
}

// RetryAllFailed requeues every failed task for a source within its configured
// timeframe. It looks up the source, computes its effective cutoff, and delegates
// to the queue maintain layer. A nil cutoff (no window and no fixed date) refuses
// the action so the user cannot accidentally requeue an unbounded set.
func (s *Service) RetryAllFailed(ctx context.Context, sourceID int64) (int, error) {
	source, err := s.deps.Sources.Get(ctx, sourceID)
	if err != nil {
		return 0, fmt.Errorf("get source: %w", err)
	}

	cutoff := source.EffectiveCutoff(s.deps.Clock.Now())
	if cutoff == nil {
		return 0, fmt.Errorf("source %d has no configured timeframe — set CutoffWindow or DownloadCutoff", sourceID)
	}

	n, err := s.deps.Queue.RetryAllFailed(ctx, sourceID, *cutoff, s.deps.Clock.Now())
	if err != nil {
		return 0, fmt.Errorf("retry all failed: %w", err)
	}
	return n, nil
}

// GetProfile returns a single profile by id.
func (s *Service) GetProfile(ctx context.Context, id int64) (domain.MediaProfile, error) {
	return s.deps.Profiles.Get(ctx, id)
}

// ListProfiles returns all media profiles.
func (s *Service) ListProfiles(ctx context.Context) ([]domain.MediaProfile, error) {
	return s.deps.Profiles.List(ctx)
}

// UpdateProfile validates and persists changes to an existing profile.
func (s *Service) UpdateProfile(ctx context.Context, profile domain.MediaProfile) error {
	profile = withMetadataDefault(profile)
	if err := s.validateProfile(profile); err != nil {
		return err
	}
	profile.UpdatedAt = s.deps.Clock.Now()
	if err := s.deps.Profiles.Update(ctx, profile); err != nil {
		return fmt.Errorf("update profile: %w", err)
	}
	return nil
}

// DeleteProfile removes a profile by id.
func (s *Service) DeleteProfile(ctx context.Context, id int64) error {
	return s.deps.Profiles.Delete(ctx, id)
}

// validateProfile checks the fields that must be well-formed before a profile is
// saved: a valid kind, SponsorBlock mode, and naming template.
func (s *Service) validateProfile(profile domain.MediaProfile) error {
	if !profile.Kind.IsValid() {
		return fmt.Errorf("invalid media kind %q", profile.Kind)
	}
	if !profile.SponsorBlockMode.IsValid() {
		return fmt.Errorf("invalid sponsorblock mode %q", profile.SponsorBlockMode)
	}
	if !profile.MetadataFormat.IsValid() {
		return fmt.Errorf("invalid metadata format %q", profile.MetadataFormat)
	}
	if err := s.deps.Naming.Validate(profile.OutputPathTemplate); err != nil {
		return fmt.Errorf("output path template: %w", err)
	}
	return nil
}

// withMetadataDefault fills an unset metadata format with the episode layout,
// which matches the season-based output template, keeping older or
// programmatically-built profiles valid.
func withMetadataDefault(profile domain.MediaProfile) domain.MediaProfile {
	if profile.MetadataFormat == "" {
		profile.MetadataFormat = domain.MetadataEpisode
	}
	return profile
}

// IndexSource scans a source's remote collection, records newly discovered,
// rule-passing items as pending media, and enqueues a download task for each. It
// wraps and returns errors so the index task retries on transient failure.
func (s *Service) IndexSource(ctx context.Context, sourceID int64) error {
	source, err := s.deps.Sources.Get(ctx, sourceID)
	if err != nil {
		return fmt.Errorf("get source: %w", err)
	}
	if _, err := s.deps.Profiles.Get(ctx, source.MediaProfileID); err != nil {
		return fmt.Errorf("get profile: %w", err)
	}

	// Resolve the rolling cutoff window to a concrete date before scanning: it
	// both narrows the scan itself and is what the per-item filter compares
	// against, so the two can never disagree.
	now := s.deps.Clock.Now()
	source.DownloadCutoff = source.EffectiveCutoff(now)

	// If this provider is already cooling down from an earlier rate-limit, do not
	// scan it at all — hold the task until the window passes. Scanning anyway is
	// what keeps the provider's session limit from ever resetting.
	if until, cooling := s.cooldownUntil(now, source.URL); cooling {
		return jobs.Defer(until, throttledReason)
	}

	entries, err := s.deps.Runner.Index(ctx, source.URL, ytdlp.IndexOptions{
		CookiesPath: s.cookieArgFor(source),
		DateAfter:   cutoffDateArg(source.DownloadCutoff),
	})
	if errors.Is(err, ytdlp.ErrThrottled) {
		s.tripCooldown(now, source.URL)
		slog.WarnContext(ctx, "provider throttling detected during scan; cooling down the provider",
			"source_id", source.ID, "name", source.Name,
			"until", now.Add(globalThrottleCooldown), "cause", err)
		return jobs.Defer(now.Add(globalThrottleCooldown), throttledReason)
	}
	if err != nil {
		return fmt.Errorf("index %q: %w", source.URL, err)
	}

	matches, err := titleMatcher(source.TitleFilterPattern)
	if err != nil {
		return err
	}

	if err := s.autoNameSource(ctx, &source, entries, now); err != nil {
		return err
	}
	added, err := s.recordIndexedEntries(ctx, source, entries, matches, now)
	if err != nil {
		return err
	}

	if err := s.deps.Sources.MarkIndexed(ctx, source.ID, now); err != nil {
		return fmt.Errorf("mark indexed: %w", err)
	}
	log.Printf("index source %d (%s): %d entries, %d newly queued", source.ID, source.Name, len(entries), added)
	s.deps.Events.Publish(events.Event{
		Kind:     events.KindSourceIndexed,
		SourceID: source.ID,
		Message:  fmt.Sprintf("indexed %d new item(s)", added),
	})
	return nil
}

// autoNameSource fills a blank source name from the channel name discovered
// during indexing, persisting it. A source whose name the user set is never
// touched, because only a blank name triggers auto-naming.
func (s *Service) autoNameSource(ctx context.Context, source *domain.Source, entries []ytdlp.IndexEntry, now time.Time) error {
	if strings.TrimSpace(source.Name) != "" {
		return nil
	}
	name := deriveSourceName(source.URL, entries)
	if name == "" {
		return nil
	}
	source.Name = name
	source.UpdatedAt = now
	if err := s.deps.Sources.Update(ctx, *source); err != nil {
		return fmt.Errorf("auto-name source: %w", err)
	}
	return nil
}

// deriveSourceName picks a display name for a blank source: the uploader/channel
// name from the first entry that has one, falling back to a readable slug from
// the URL when the collection is empty.
func deriveSourceName(sourceURL string, entries []ytdlp.IndexEntry) string {
	for _, entry := range entries {
		if name := strings.TrimSpace(entry.Uploader); name != "" {
			return name
		}
	}
	return provisionalName(sourceURL)
}

// provisionalName extracts a human-readable name from a channel or playlist URL:
// the @handle, a playlist label, or the last path segment.
func provisionalName(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	for _, segment := range strings.Split(parsed.Path, "/") {
		if strings.HasPrefix(segment, "@") {
			return strings.TrimPrefix(segment, "@")
		}
	}
	if parsed.Query().Get("list") != "" {
		return "Playlist"
	}
	segments := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	last := segments[len(segments)-1]
	if last != "" && last != "videos" && last != "playlists" && last != "streams" {
		return last
	}
	return ""
}

// recordIndexedEntries turns a scan's entries into pending media and queued
// downloads, reporting how many it queued. Genuinely new items are written as
// one batch — one media transaction, one task transaction — because on a large
// channel per-row commits are the whole cost of the scan. Known items are
// checked against a single up-front listing rather than one query each, and
// only previously skipped ones are (rarely) requeued.
func (s *Service) recordIndexedEntries(ctx context.Context, source domain.Source, entries []ytdlp.IndexEntry, matches func(string) bool, now time.Time) (int, error) {
	existing, err := s.existingByExternalID(ctx, source.ID)
	if err != nil {
		return 0, err
	}

	requeued := 0
	var fresh []domain.Media
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		meta := metadataFromEntry(entry)
		if seen[entry.ExternalID] || !meta.PassesFilters(source, matches) {
			continue
		}
		seen[entry.ExternalID] = true

		if known, ok := existing[entry.ExternalID]; ok {
			queued, err := s.reconsiderSkipped(ctx, known, now)
			if err != nil {
				return requeued, err
			}
			if queued {
				requeued++
			}
			continue
		}
		if claimed, err := s.claimedByAnotherSource(ctx, source, entry.ExternalID); err != nil {
			return requeued, err
		} else if claimed {
			continue
		}
		fresh = append(fresh, domain.Media{
			SourceID:   source.ID,
			ExternalID: entry.ExternalID,
			Metadata:   meta,
			Status:     domain.MediaPending,
			CreatedAt:  now,
			UpdatedAt:  now,
		})
	}

	ids, err := s.deps.Media.UpsertBatch(ctx, fresh)
	if err != nil {
		return requeued, fmt.Errorf("record indexed media: %w", err)
	}
	for _, m := range fresh {
		s.invalidateChannel(m.Metadata.Uploader)
	}
	tasks := make([]jobs.Task, 0, len(ids))
	for _, id := range ids {
		tasks = append(tasks, jobs.NewTask(jobs.TaskDownloadMedia, now).ForMedia(id))
	}
	if err := s.deps.Tasks.EnqueueBatch(ctx, tasks); err != nil {
		return requeued, fmt.Errorf("enqueue download tasks: %w", err)
	}
	return requeued + len(ids), nil
}

// claimedByAnotherSource reports whether a VHX entry already belongs to a
// different source. VHX collections are curated and cross-list the same video
// — an "exclusive" also appears in its category collection — and because a VHX
// external id is the video's canonical watch-page URL, an id seen under any
// source is the same video. First source to index it keeps it, so the order
// sources are added in decides which show a cross-listed video lands under.
// The check is VHX-only: YouTube ids are only unique per provider namespace,
// and a channel plus a playlist of that channel deliberately archive the same
// video twice today.
func (s *Service) claimedByAnotherSource(ctx context.Context, source domain.Source, externalID string) (bool, error) {
	if s.deps.Duplicates == nil || source.CollectionType != domain.CollectionVHX {
		return false, nil
	}
	// The caller has already ruled out this source's own items, so any hit here
	// is another source's claim.
	claimed, err := s.deps.Duplicates.ExistsByExternalID(ctx, externalID)
	if err != nil {
		return false, fmt.Errorf("check cross-source duplicate: %w", err)
	}
	return claimed, nil
}

// existingByExternalID loads a source's known items keyed by external id, so a
// scan can tell new from known with one query instead of one per entry.
func (s *Service) existingByExternalID(ctx context.Context, sourceID int64) (map[string]domain.Media, error) {
	known, err := s.deps.Media.ListBySource(ctx, sourceID)
	if err != nil {
		return nil, fmt.Errorf("list existing media: %w", err)
	}
	existing := make(map[string]domain.Media, len(known))
	for _, item := range known {
		existing[item.ExternalID] = item
	}
	return existing, nil
}

// reconsiderSkipped re-queues an item that was previously passed over but which
// this scan has offered again, reporting whether it queued anything.
//
// An item is only ever skipped because it fell outside the source's date window.
// Reaching this point means the current scan surfaced it and it cleared the
// source's rules, so the window must have widened — and without this, widening it
// would appear to do nothing at all: the scan finds the videos, sees rows already
// exist, and queues none of them. Anything downloaded, failed, or already waiting
// is left alone.
func (s *Service) reconsiderSkipped(ctx context.Context, media domain.Media, now time.Time) (bool, error) {
	if media.Status != domain.MediaSkipped {
		return false, nil
	}

	if err := s.deps.Media.SetStatus(ctx, media.ID, domain.MediaPending, now); err != nil {
		return false, fmt.Errorf("requeue previously skipped media %d: %w", media.ID, err)
	}
	task := jobs.NewTask(jobs.TaskDownloadMedia, now).
		ForSource(media.SourceID).ForMedia(media.ID)
	if _, err := s.deps.Tasks.Enqueue(ctx, task); err != nil {
		return false, fmt.Errorf("enqueue previously skipped media %d: %w", media.ID, err)
	}
	slog.InfoContext(ctx, "re-queued a video the widened window now includes",
		"media_id", media.ID, "title", media.Metadata.Title)
	return true, nil
}

// metadataFromEntry maps a yt-dlp index entry onto domain metadata.
func metadataFromEntry(entry ytdlp.IndexEntry) domain.MediaMetadata {
	return domain.MediaMetadata{
		Title:        entry.Title,
		Description:  entry.Description,
		Uploader:     entry.Uploader,
		UploadDate:   entry.UploadDate,
		Duration:     entry.Duration,
		IsShort:      entry.IsShort,
		IsLivestream: entry.IsLivestream,
	}
}

// DownloadMedia fetches one pending item, records the result, writes its
// sidecar metadata, regenerates the source feed, and notifies the user. On
// download failure it marks the item failed and returns a wrapped error so the
// download task retries. The attempt says which try of the task's budget this
// is, so a 403 block can schedule its own longer-range retry and still give up
// when the budget runs out.
func (s *Service) DownloadMedia(ctx context.Context, mediaID int64, attempt jobs.Attempt) error {
	media, err := s.deps.Media.Get(ctx, mediaID)
	if err != nil {
		return fmt.Errorf("get media: %w", err)
	}
	source, err := s.deps.Sources.Get(ctx, media.SourceID)
	if err != nil {
		return fmt.Errorf("get source: %w", err)
	}
	profile, err := s.deps.Profiles.Get(ctx, source.MediaProfileID)
	if err != nil {
		return fmt.Errorf("get profile: %w", err)
	}

	now := s.deps.Clock.Now()
	// Hold off entirely while the provider is cooling down from a rate-limit,
	// before the item is even marked downloading, so a backlog of ready downloads
	// does not keep poking a provider that has told us to wait.
	if until, cooling := s.cooldownUntil(now, source.URL); cooling {
		return jobs.Defer(until, throttledReason)
	}
	if err := s.deps.Media.SetStatus(ctx, mediaID, domain.MediaDownloading, now); err != nil {
		return fmt.Errorf("set downloading: %w", err)
	}
	s.publishProgress(media, 0)

	media, err = s.ensureMetadata(ctx, source, media, now)
	if err != nil {
		return s.recordFailure(ctx, mediaID, media, err, attempt, now)
	}
	// Now that the real upload date is known, apply the source's window here
	// rather than paying for a download that yt-dlp would only refuse. Indexing a
	// channel is deliberately shallow and yields no dates, so a first scan queues
	// the entire back catalogue; this is where most of it is discarded, and doing
	// it in-process rather than by launching yt-dlp again halves the work.
	if isOutsideWindow(source, media, now) {
		return s.markSkipped(ctx, mediaID, media, now)
	}

	// Only now, once this item is known to be one we actually want, does it wait
	// its turn. Pacing the check itself would make discarding a back catalogue —
	// hundreds of items, each rejected without downloading anything — take days.
	if deferral := s.awaitDownloadSlot(ctx, mediaID, media, now); deferral != nil {
		return deferral
	}

	rel, err := s.renderOutputPath(ctx, profile, source, media)
	if err != nil {
		return fmt.Errorf("render output path: %w", err)
	}
	// The destination is handed to yt-dlp as a media root plus this relative
	// template, never as one absolute path: yt-dlp ignores the scratch-directory
	// setting whenever the output template is absolute, and that scratch
	// directory is what keeps partial downloads off the media volume.
	//
	// The directory is deliberately NOT created here. Most items a large channel
	// offers are never downloaded — they fall outside the source's date window —
	// and creating the folder up front left an empty "Season 2019" through
	// "Season 2025" tree for every year the channel has existed. yt-dlp creates
	// the directory itself when it actually has a file to write.
	relative := filepath.FromSlash(rel)

	opts := s.downloadOptions(profile, source, relative)
	opts.DateAfter = cutoffDateArg(source.EffectiveCutoff(now))
	res, err := s.deps.Runner.Download(ctx, mediaURLFor(source, media), opts, func(percent float64) {
		s.publishProgress(media, percent)
	})
	if errors.Is(err, ytdlp.ErrFilteredOut) {
		return s.markSkipped(ctx, mediaID, media, now)
	}
	if err != nil {
		return s.recordFailure(ctx, mediaID, media, err, attempt, now)
	}

	if err := s.deps.Media.MarkDownloaded(ctx, mediaID, res.FilePath, res.FileSize, now); err != nil {
		return fmt.Errorf("mark downloaded: %w", err)
	}
	if profile.IsDegradedDownload(res.Height) {
		s.flagDegradedQuality(ctx, mediaID, media, profile, res.Height, now)
	}
	s.finalizeDownload(ctx, source, media, res.FilePath, profile)
	s.deps.Events.Publish(events.Event{
		Kind:    events.KindMediaCompleted,
		MediaID: mediaID,
		Title:   media.Metadata.Title,
	})
	return nil
}

// flagDegradedQuality records that a finished download came in far below the
// quality its profile asks for. The download is accepted and flagged rather
// than failed: the file plays, and retrying in the middle of a provider outage
// would only stall the queue — but silently archiving 360p where 1080p was
// asked for is how a month of degraded downloads once went unnoticed, so the
// item is marked for the UI, the MCP tools, and an eventual re-fetch.
func (s *Service) flagDegradedQuality(ctx context.Context, mediaID int64, media domain.Media, profile domain.MediaProfile, height int, now time.Time) {
	note := degradedQualityNote(profile, height)
	slog.WarnContext(ctx, "download finished far below the profile's quality",
		"media_id", mediaID, "title", media.Metadata.Title,
		"height", height, "requested_cap", profile.RequestedHeightCap())
	if err := s.deps.Media.SetQualityNote(ctx, mediaID, note, now); err != nil {
		// The download itself succeeded; losing only the note is the lesser harm,
		// and this is where that failure is finally handled.
		log.Printf("library: record quality note for media %d: %v", mediaID, err)
	}
}

// degradedQualityNote words the stored warning. The requested cap may be 0 for
// an uncapped bestvideo selector, which reads better as the selector itself.
func degradedQualityNote(profile domain.MediaProfile, height int) string {
	if requested := profile.RequestedHeightCap(); requested > 0 {
		return fmt.Sprintf("degraded quality: downloaded at %dp but the profile asks for up to %dp", height, requested)
	}
	return fmt.Sprintf("degraded quality: downloaded at %dp but the profile asks for the best available", height)
}

// awaitDownloadSlot asks the pacer whether this download may start. When it may
// not, the item is returned to pending and a jobs.Deferral is returned for the
// worker to reschedule — the worker is then free for other work rather than
// asleep for what may be a long interval.
//
// Returning the item to pending matters for the UI as much as the data: an item
// left marked "downloading" while it waits its turn would show a dashboard full
// of downloads that are not happening.
func (s *Service) awaitDownloadSlot(ctx context.Context, mediaID int64, media domain.Media, now time.Time) error {
	if s.deps.DownloadPace == nil {
		return nil
	}
	slot, ok := s.deps.DownloadPace.TryClaim()
	if ok {
		return nil
	}
	if err := s.deps.Media.SetStatus(ctx, mediaID, domain.MediaPending, now); err != nil {
		return fmt.Errorf("return media to pending: %w", err)
	}
	s.deps.Events.Publish(events.Event{
		Kind:     events.KindMediaProgress,
		SourceID: media.SourceID,
		MediaID:  mediaID,
		Title:    media.Metadata.Title,
	})
	// Routine: with several downloads queued, every slot wakes all of them and
	// re-defers all but one, so this exact deferral is most of what the worker
	// does — it is the pacing design working, not news.
	return jobs.DeferRoutine(slot, waitingForSlotReason)
}

// waitingForSlotReason is shown on the job's detail view while it waits, so a
// deliberately delayed download reads as deliberate rather than stalled.
const waitingForSlotReason = "waiting for its turn: downloads are deliberately spaced out"

// ensureMetadata fills in details the collection index could not supply. Indexing
// uses yt-dlp's flat mode for speed, which omits the upload date — and the output
// path template is built from it, so without this every file would be named
// "0001-01-01" and filed under "Season 0001". One extra lookup per item, only
// when the date is actually missing.
func (s *Service) ensureMetadata(ctx context.Context, source domain.Source, media domain.Media, now time.Time) (domain.Media, error) {
	if !media.Metadata.UploadDate.IsZero() {
		return media, nil
	}

	entry, err := s.deps.Runner.Metadata(ctx, mediaURLFor(source, media), s.cookieArgFor(source))
	if err != nil {
		return media, fmt.Errorf("fetch metadata: %w", err)
	}

	media.Metadata = mergeMetadata(media.Metadata, metadataFromEntry(entry))
	media.UpdatedAt = now
	if _, err := s.deps.Media.Upsert(ctx, media); err != nil {
		return media, fmt.Errorf("persist refreshed metadata: %w", err)
	}
	s.invalidateChannel(media.Metadata.Uploader)
	return media, nil
}

// renderOutputPath renders a media item's destination path, relative to the media
// directory. It resolves the item's rank among same-day uploads so a season-based
// template can give each one a distinct episode number.
//
// Every caller that needs a path goes through here — downloading and adopting
// alike — because the two must agree exactly or an already-downloaded file looks
// missing.
func (s *Service) renderOutputPath(ctx context.Context, profile domain.MediaProfile, source domain.Source, media domain.Media) (string, error) {
	context := naming.NewContext(source.Name, media)
	if index, err := s.deps.Media.SameDayIndex(ctx, media.ID); err == nil {
		context = context.WithSameDayIndex(index)
	}
	return s.deps.Naming.Render(profile.OutputPathTemplate, context)
}

// isOutsideWindow reports whether an item was published before the source's
// rolling cutoff. An unknown upload date is never treated as too old, so a
// provider that withholds the date can never cause a silent mass skip.
func isOutsideWindow(source domain.Source, media domain.Media, now time.Time) bool {
	cutoff := source.EffectiveCutoff(now)
	if cutoff == nil || media.Metadata.UploadDate.IsZero() {
		return false
	}
	return media.Metadata.UploadDate.Before(*cutoff)
}

// mergeMetadata layers freshly fetched details over what indexing already knew,
// keeping existing values wherever the fetch came back blank so a partial
// response can never erase good data.
func mergeMetadata(existing, fetched domain.MediaMetadata) domain.MediaMetadata {
	merged := existing
	if !fetched.UploadDate.IsZero() {
		merged.UploadDate = fetched.UploadDate
	}
	if fetched.Title != "" {
		merged.Title = fetched.Title
	}
	if fetched.Description != "" {
		merged.Description = fetched.Description
	}
	if fetched.Uploader != "" {
		merged.Uploader = fetched.Uploader
	}
	if fetched.Duration > 0 {
		merged.Duration = fetched.Duration
	}
	return merged
}

// downloadOptions assembles yt-dlp download options from a profile and source.
// relativeOut is the destination path beneath the media directory, without an
// extension.
func (s *Service) downloadOptions(profile domain.MediaProfile, source domain.Source, relativeOut string) ytdlp.DownloadOptions {
	return ytdlp.DownloadOptions{
		Format:           profile.QualityFormat,
		OutputPath:       relativeOut,
		HomeDir:          s.mediaRootFor(profile),
		TempDir:          s.deps.TempDir,
		AudioOnly:        profile.Kind == domain.MediaAudio,
		EmbedMetadata:    profile.EmbedMetadata,
		EmbedThumbnail:   profile.EmbedThumbnail,
		WriteThumbnail:   profile.WriteThumbnail,
		EmbedSubtitles:   profile.EmbedSubtitles,
		WriteSubtitles:   profile.WriteSubtitles,
		SubtitleLangs:    profile.SubtitleLanguages,
		SponsorBlockArgs: s.deps.SponsorBlock.Args(profile.SponsorBlockMode, profile.SponsorBlockCategories),
		ExtraArgs:        profile.ExtraYtdlpArgs,
		CookiesPath:      s.cookieArgFor(source),
	}
}

// mediaRootFor returns the directory a profile's downloads land under: its own
// download folder when one is set, otherwise the main media directory. Every
// path rendered from a template must be joined to this root — joining to the
// main directory for a routed profile would download into one library and then
// look for the file in another.
func (s *Service) mediaRootFor(profile domain.MediaProfile) string {
	if profile.DownloadDir != "" {
		return profile.DownloadDir
	}
	return s.deps.MediaDir
}

// cutoffDateArg formats a cutoff time as yt-dlp's YYYYMMDD --dateafter value, or
// empty when there is no cutoff.
func cutoffDateArg(cutoff *time.Time) string {
	if cutoff == nil {
		return ""
	}
	return cutoff.Format("20060102")
}

// markSkipped records that yt-dlp declined to download an item (it fell outside
// the source's date cutoff). It is a settled, successful outcome, so no error is
// returned and the task is not retried.
func (s *Service) markSkipped(ctx context.Context, mediaID int64, media domain.Media, now time.Time) error {
	if err := s.deps.Media.SetStatus(ctx, mediaID, domain.MediaSkipped, now); err != nil {
		return fmt.Errorf("mark skipped: %w", err)
	}
	log.Printf("download media %d (%s): skipped (outside date cutoff)", mediaID, media.Metadata.Title)
	return nil
}

// recordFailure settles a failed download attempt. It is the single place that
// decides retryable from permanent, so every step of the download — the metadata
// lookup as much as the transfer itself — treats a members-only or removed video
// the same way. Routing around it is how such a video ends up burning three
// attempts and reporting a generic failure.
func (s *Service) recordFailure(ctx context.Context, mediaID int64, media domain.Media, cause error, attempt jobs.Attempt, now time.Time) error {
	if errors.Is(cause, ytdlp.ErrUnavailable) || errors.Is(cause, ytdlp.ErrDRMProtected) {
		// DRM is settled the same way as an unavailable item: the provider is
		// serving it but the bytes cannot be turned into a file, so retrying only
		// burns the budget. The stored cause keeps yt-dlp's "DRM protected" wording
		// so the item reads as DRM-protected rather than merely missing.
		return s.markUnavailable(ctx, mediaID, media, cause, now)
	}
	if errors.Is(cause, ytdlp.ErrThrottled) {
		return s.deferThrottled(ctx, mediaID, media, cause, now)
	}
	if errors.Is(cause, ytdlp.ErrAccessDenied) {
		return s.markBlocked(ctx, mediaID, media, cause, attempt, now)
	}
	return s.recordDownloadFailure(ctx, mediaID, media, cause, now)
}

// throttleBackoff is how long to stand down after the provider rate-limits or
// bot-checks us. Long enough to look like a person walking away, short enough
// that the queue recovers the same day.
const throttleBackoff = 45 * time.Minute

// globalThrottleCooldown is how long all work for a provider is held off after it
// rate-limits us. YouTube's own message says a throttled session is limited "for
// up to an hour", so the whole-provider pause matches that: a shorter window just
// walks back into the limit, and the per-task backoff above cannot help because
// the next of hundreds of queued tasks would hit the provider seconds later.
const globalThrottleCooldown = time.Hour

// providerKey reduces a URL to the provider it addresses — its host without a
// leading "www." — so every source and item on the same provider shares one
// cooldown. An unparseable URL yields an empty key, which the Cooldown ignores.
func providerKey(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(parsed.Hostname()), "www.")
}

// cooldownUntil reports whether the provider addressed by rawURL is cooling down,
// and until when. It is a no-op (never cooling) when no Cooldown is configured.
func (s *Service) cooldownUntil(now time.Time, rawURL string) (time.Time, bool) {
	if s.deps.Cooldown == nil {
		return time.Time{}, false
	}
	return s.deps.Cooldown.Until(providerKey(rawURL), now)
}

// tripCooldown starts the global cooldown for the provider addressed by rawURL,
// so every other task bound for it holds off too. A no-op without a Cooldown.
func (s *Service) tripCooldown(now time.Time, rawURL string) {
	if s.deps.Cooldown == nil {
		return
	}
	s.deps.Cooldown.Trip(providerKey(rawURL), now.Add(globalThrottleCooldown))
}

// throttledReason explains the pause on the job's detail view, so a backed-off
// task reads as deliberate caution rather than a stall.
const throttledReason = "provider is rate-limiting us; backing off before trying again"

// deferThrottled stands the task down instead of failing it. A 429 or bot-check
// is the provider telling us to slow down, and the worst response is spending
// the retry budget proving it right — the deferral consumes no attempt, and the
// item returns to pending so the dashboard does not show a download that is not
// happening.
func (s *Service) deferThrottled(ctx context.Context, mediaID int64, media domain.Media, cause error, now time.Time) error {
	// Cool the whole provider down, not just this one item: the watch URL carries
	// the provider's host, so every other queued download for it waits out the
	// same window instead of taking its turn at the rate-limit.
	s.tripCooldown(now, media.WatchURL())
	if err := s.deps.Media.SetStatus(ctx, mediaID, domain.MediaPending, now); err != nil {
		return fmt.Errorf("return throttled media to pending: %w", err)
	}
	until := now.Add(globalThrottleCooldown)
	slog.WarnContext(ctx, "provider throttling detected; cooling down the provider",
		"media_id", mediaID, "title", media.Metadata.Title,
		"until", until, "cause", cause)
	return jobs.Defer(until, throttledReason)
}

// markUnavailable records that the provider refuses to serve this item at all.
// The outcome is settled — no error is returned, so the task does not spend its
// retry budget re-asking a question already answered — but the reason is stored
// and shown, because "unavailable" is something the user may want to act on
// (sign in, add cookies, join the channel).
func (s *Service) markUnavailable(ctx context.Context, mediaID int64, media domain.Media, cause error, now time.Time) error {
	if err := s.deps.Media.SetError(ctx, mediaID, domain.MediaUnavailable, cause.Error(), now); err != nil {
		return fmt.Errorf("mark unavailable: %w", err)
	}
	s.deps.Events.Publish(events.Event{
		Kind:    events.KindMediaFailed,
		MediaID: mediaID,
		Title:   media.Metadata.Title,
		Message: cause.Error(),
	})
	slog.WarnContext(ctx, "media unavailable from provider",
		"media_id", mediaID, "title", media.Metadata.Title, "reason", cause.Error())
	return nil
}

// blockedNotificationTitle heads the push notification for a 403-blocked
// download whose automatic retries are exhausted, so the user learns the
// block outlasted the self-healing window rather than finding a queue of
// stale failures a week later.
const blockedNotificationTitle = "Download blocked (HTTP 403)"

// blockedRetryDelays spaces the automatic retries of a 403-blocked download.
// A client block usually clears within hours, so the first comeback is quick
// and the later ones patient; the task's attempt budget is what bounds the
// loop, so a block that never clears settles as failed instead of circling.
// An attempt past the end of the schedule reuses the last delay.
var blockedRetryDelays = []time.Duration{time.Hour, 6 * time.Hour}

// blockedRetryDelay returns how long to stand down after the given (1-based)
// blocked attempt before trying again.
func blockedRetryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if attempt > len(blockedRetryDelays) {
		attempt = len(blockedRetryDelays)
	}
	return blockedRetryDelays[attempt-1]
}

// markBlocked handles a download the provider refused with HTTP 403 under
// every player client tried. The item is marked failed with the reason either
// way; while the task has budget left the next try is scheduled hours out —
// a client block usually passes on its own, and retrying behind the standard
// seconds-to-minutes backoff only collects the same refusal — and once the
// budget is spent the failure is escalated to the notifier and the task
// settles, leaving the user to re-queue it from the UI if the block ever
// clears. Self-healing, but bounded.
func (s *Service) markBlocked(ctx context.Context, mediaID int64, media domain.Media, cause error, attempt jobs.Attempt, now time.Time) error {
	if err := s.deps.Media.SetError(ctx, mediaID, domain.MediaFailed, cause.Error(), now); err != nil {
		return fmt.Errorf("mark blocked: %w", err)
	}
	if !attempt.Final() {
		retryAt := now.Add(blockedRetryDelay(attempt.Number))
		slog.WarnContext(ctx, "provider denied access; scheduling a longer-range retry",
			"media_id", mediaID, "title", media.Metadata.Title,
			"attempt", attempt.Number, "of", attempt.Budget,
			"retry_after", retryAt, "reason", cause.Error())
		return jobs.RetryAfter(retryAt, cause)
	}
	s.deps.Events.Publish(events.Event{
		Kind:    events.KindMediaFailed,
		MediaID: mediaID,
		Title:   media.Metadata.Title,
		Message: cause.Error(),
	})
	slog.ErrorContext(ctx, "provider denied access to a download; retries exhausted",
		"media_id", mediaID, "title", media.Metadata.Title, "reason", cause.Error())
	if err := s.deps.Notifier.Notify(ctx, blockedNotificationTitle, media.Metadata.Title); err != nil {
		log.Printf("library: notify blocked download %q: %v", media.Metadata.Title, err)
	}
	return nil
}

// recordDownloadFailure marks the item failed, publishes a failure event, and
// returns a wrapped error so the task will be retried.
func (s *Service) recordDownloadFailure(ctx context.Context, mediaID int64, media domain.Media, cause error, now time.Time) error {
	if err := s.deps.Media.SetError(ctx, mediaID, domain.MediaFailed, cause.Error(), now); err != nil {
		return fmt.Errorf("set error after download failure (%v): %w", cause, err)
	}
	s.deps.Events.Publish(events.Event{
		Kind:    events.KindMediaFailed,
		MediaID: mediaID,
		Title:   media.Metadata.Title,
		Message: cause.Error(),
	})
	return fmt.Errorf("download media %d: %w", mediaID, cause)
}

// finalizeDownload performs the best-effort side effects that follow a
// successful download: sidecar metadata, feed regeneration, and notification.
// Failures here are logged but do not fail the download, which already succeeded.
func (s *Service) finalizeDownload(ctx context.Context, source domain.Source, media domain.Media, filePath string, profile domain.MediaProfile) {
	// forOutput hands the writers a copy; the stored description is never changed.
	if _, err := s.deps.Metadata.WriteFor(ctx, filePath, s.forOutput(ctx, source, media, nil), source.ShowInfo(), profile.MetadataFormat); err != nil {
		log.Printf("library: write metadata for %q: %v", filePath, err)
	}
	s.writeShowSidecars(ctx, source, filePath, profile)

	items, err := s.deps.Media.ListBySource(ctx, source.ID)
	if err != nil {
		log.Printf("library: list media for feed regen (source %d): %v", source.ID, err)
	} else if err := s.deps.Feed.WriteFeed(ctx, source, s.forOutputBatch(ctx, source, items, nil)); err != nil {
		log.Printf("library: write feed for source %d: %v", source.ID, err)
	}

	if err := s.deps.Hook.Run(ctx, profile.PostDownloadCommand, filePath); err != nil {
		log.Printf("library: post-download hook for %q: %v", filePath, err)
	}

	if err := s.deps.Notifier.Notify(ctx, "Downloaded", media.Metadata.Title); err != nil {
		log.Printf("library: notify for %q: %v", media.Metadata.Title, err)
	}
}

// writeShowSidecars keeps everything that describes the series as a whole up to
// date at the channel folder's root: the metadata file and the artwork.
//
// Left to the folder name alone, a server matches it against an online database
// and takes whatever comes back: "Channel 5 with Andrew Callaghan" came back as
// the anime "A-Channel". Only a series library has any use for this, and only a
// layout with a channel folder has anywhere to put it.
func (s *Service) writeShowSidecars(ctx context.Context, source domain.Source, filePath string, profile domain.MediaProfile) {
	if profile.MetadataFormat == domain.MetadataMovie {
		return
	}
	showDir, ok := showDirFor(s.mediaRootFor(profile), filePath)
	if !ok {
		return
	}
	if _, err := s.deps.Metadata.WriteShow(ctx, showDir, source.ShowInfo(), source.URL); err != nil {
		log.Printf("library: write show metadata in %q: %v", showDir, err)
	}
	s.writeShowArtwork(ctx, source, showDir)
}

// writeShowArtwork gives the show folder its poster, backdrop, and season
// posters, fetching them from the provider only when they are not already there.
//
// Naming the series locally stops a media server from inventing one, but it also
// stops it from fetching pictures: an agent reading local metadata does no online
// lookup, so nothing supplies channel art unless sub_scribe puts it on disk. The
// per-video thumbnails yt-dlp already writes cover the episodes; this covers the
// show and its seasons, which would otherwise stay blank placeholders.
func (s *Service) writeShowArtwork(ctx context.Context, source domain.Source, showDir string) {
	// The singles bucket tracks no remote collection, so there is no channel
	// URL to fetch imagery from — asking yt-dlp for "" just logged an error
	// after every one-off download.
	if source.URL == "" {
		return
	}
	if !s.deps.Artwork.NeedsArt(showDir) {
		return
	}
	art, err := s.deps.Runner.Artwork(ctx, source.URL, s.cookieArgFor(source))
	if err != nil {
		log.Printf("library: fetch artwork for source %d: %v", source.ID, err)
		return
	}
	if _, err := s.deps.Artwork.WriteArt(ctx, showDir, art); err != nil {
		log.Printf("library: write artwork in %q: %v", showDir, err)
	}
}

// showDirFor returns the folder a media server treats as the series root: the
// first directory beneath the given media root. It reports false for a flat
// layout, where the file sits directly in the root and there is no series
// folder to describe.
func showDirFor(root, filePath string) (string, bool) {
	rel, err := filepath.Rel(root, filePath)
	if err != nil {
		return "", false
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) < 2 || parts[0] == "" || parts[0] == ".." {
		return "", false
	}
	return filepath.Join(root, parts[0]), true
}

// publishProgress emits a media-progress event with the given percentage.
//
// Both ids travel with it: the item being downloaded is identified by its media
// id, while the source id lets a listener that groups by channel react too.
func (s *Service) publishProgress(media domain.Media, percent float64) {
	s.deps.Events.Publish(events.Event{
		Kind:     events.KindMediaProgress,
		MediaID:  media.ID,
		SourceID: media.SourceID,
		Percent:  percent,
	})
}

// EnforceRetention deletes downloaded media older than the source's retention
// window and marks the items skipped. It is a no-op when retention is disabled.
// EnforceRedownload re-queues downloaded media older than the source profile's
// redownload age. It deletes the stale file and moves the item back to pending so
// the normal download flow fetches a fresh copy. A zero redownload age is a no-op.
func (s *Service) EnforceRedownload(ctx context.Context, sourceID int64) error {
	source, err := s.deps.Sources.Get(ctx, sourceID)
	if err != nil {
		return fmt.Errorf("get source: %w", err)
	}
	profile, err := s.deps.Profiles.Get(ctx, source.MediaProfileID)
	if err != nil {
		return fmt.Errorf("get profile: %w", err)
	}
	if profile.RedownloadAfter == 0 {
		return nil
	}

	items, err := s.deps.Media.ListBySource(ctx, source.ID)
	if err != nil {
		return fmt.Errorf("list media: %w", err)
	}

	now := s.deps.Clock.Now()
	cutoff := now.Add(-profile.RedownloadAfter)
	for _, item := range items {
		if !isDueForRedownload(item, cutoff) {
			continue
		}
		if err := removeFile(item.FilePath); err != nil {
			log.Printf("library: remove for redownload %q: %v", item.FilePath, err)
		}
		if err := s.deps.Media.SetStatus(ctx, item.ID, domain.MediaPending, now); err != nil {
			return fmt.Errorf("requeue for redownload: %w", err)
		}
		task := jobs.NewTask(jobs.TaskDownloadMedia, now).ForMedia(item.ID)
		if _, err := s.deps.Tasks.Enqueue(ctx, task); err != nil {
			return fmt.Errorf("enqueue redownload: %w", err)
		}
	}
	return nil
}

// isDueForRedownload reports whether a downloaded item is older than the cutoff
// and therefore eligible to be fetched again.
func isDueForRedownload(item domain.Media, cutoff time.Time) bool {
	return item.Status == domain.MediaDownloaded &&
		item.DownloadedAt != nil && item.DownloadedAt.Before(cutoff)
}

func (s *Service) EnforceRetention(ctx context.Context, sourceID int64) error {
	source, err := s.deps.Sources.Get(ctx, sourceID)
	if err != nil {
		return fmt.Errorf("get source: %w", err)
	}
	if source.RetentionAfter == 0 {
		return nil
	}

	items, err := s.deps.Media.ListBySource(ctx, source.ID)
	if err != nil {
		return fmt.Errorf("list media: %w", err)
	}

	now := s.deps.Clock.Now()
	cutoff := now.Add(-source.RetentionAfter)
	for _, item := range items {
		if !isExpired(item, cutoff) {
			continue
		}
		if err := removeFile(item.FilePath); err != nil {
			log.Printf("library: remove expired media %q: %v", item.FilePath, err)
			continue
		}
		if err := s.deps.Media.SetStatus(ctx, item.ID, domain.MediaSkipped, now); err != nil {
			return fmt.Errorf("mark skipped: %w", err)
		}
	}
	return nil
}

// isExpired reports whether a downloaded item is older than the retention cutoff.
func isExpired(item domain.Media, cutoff time.Time) bool {
	if item.Status != domain.MediaDownloaded || item.DownloadedAt == nil {
		return false
	}
	return item.DownloadedAt.Before(cutoff)
}

// removeFile deletes a file, treating an already-absent file as success.
func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// cookieArgFor returns the cookies file to pass to yt-dlp for a source, or empty
// when cookies are disabled, unconfigured, or the file is missing on disk.
func (s *Service) cookieArgFor(source domain.Source) string {
	switch source.CookieBehavior {
	case domain.CookieAllOperations, domain.CookieWhenNeeded:
		if s.deps.CookiesPath == "" {
			return ""
		}
		if _, err := os.Stat(s.deps.CookiesPath); err != nil {
			return ""
		}
		return s.deps.CookiesPath
	default:
		return ""
	}
}

// mediaURLFor returns the watch URL for a media item, delegating to the domain
// so every consumer builds the same link.
func mediaURLFor(_ domain.Source, media domain.Media) string {
	return media.WatchURL()
}

// ensureHTTPSScheme prefixes https:// onto a URL written without a scheme.
// NormalizeYouTubeURL does this only for YouTube hosts; a VHX collection link
// lives on an arbitrary OTT domain, so the same convenience is applied here.
func ensureHTTPSScheme(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.Contains(trimmed, "://") {
		return trimmed
	}
	return "https://" + trimmed
}

// titleMatcher builds a predicate from a source's title-filter pattern. An empty
// pattern allows everything; a non-empty one is compiled once and reused.
func titleMatcher(pattern string) (func(string) bool, error) {
	if pattern == "" {
		return func(string) bool { return true }, nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("compile title filter: %w", err)
	}
	return re.MatchString, nil
}
