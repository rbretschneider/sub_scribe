// Package domain holds sub_scribe's core entities and value types. It models the
// media-archiving concepts (sources, media, profiles, tasks) and their rules,
// and deliberately imports no infrastructure (no database, HTTP, or yt-dlp) so
// the domain stays testable and portable.
package domain

// CollectionType distinguishes the kind of remote collection a Source tracks.
// It governs how yt-dlp is asked to enumerate the collection's media.
type CollectionType string

const (
	// CollectionChannel is an entire uploader/channel.
	CollectionChannel CollectionType = "channel"
	// CollectionPlaylist is a single ordered playlist.
	CollectionPlaylist CollectionType = "playlist"
	// CollectionSingles is the app-managed bucket that holds one-off downloads:
	// individual videos the user pasted rather than a remote collection. There
	// is nothing to scan, so the scheduler never indexes it.
	CollectionSingles CollectionType = "singles"
	// CollectionVHX is a collection page on a VHX-backed (Vimeo OTT) subscription
	// site, such as an EWU Plus category. Its items are enumerated by scraping the
	// site's collection pages rather than by yt-dlp, and its media are identified
	// by their watch-page URLs rather than YouTube video ids.
	CollectionVHX CollectionType = "vhx"
)

// IsValid reports whether the collection type is one a user may create a
// source with. CollectionSingles is deliberately not included: the singles
// bucket is created and managed by the app, never submitted through a form.
func (c CollectionType) IsValid() bool {
	return c == CollectionChannel || c == CollectionPlaylist || c == CollectionVHX
}

// MediaKind selects whether a Source downloads full video or extracts audio only.
type MediaKind string

const (
	// MediaVideo downloads video with audio.
	MediaVideo MediaKind = "video"
	// MediaAudio extracts audio only (e.g. for podcast feeds).
	MediaAudio MediaKind = "audio"
)

// IsValid reports whether the media kind is a recognized value.
func (m MediaKind) IsValid() bool {
	return m == MediaVideo || m == MediaAudio
}

// CookieBehavior controls when a Source hands YouTube cookies to yt-dlp. Cookies
// let yt-dlp reach age-restricted and private content but carry ban risk, so the
// default minimizes their use.
type CookieBehavior string

const (
	// CookieDisabled never sends cookies.
	CookieDisabled CookieBehavior = "disabled"
	// CookieWhenNeeded sends cookies only after an operation fails in a way that
	// suggests authentication is required (the recommended default).
	CookieWhenNeeded CookieBehavior = "when_needed"
	// CookieAllOperations sends cookies for every yt-dlp invocation.
	CookieAllOperations CookieBehavior = "all_operations"
)

// IsValid reports whether the cookie behavior is a recognized value.
func (c CookieBehavior) IsValid() bool {
	switch c {
	case CookieDisabled, CookieWhenNeeded, CookieAllOperations:
		return true
	default:
		return false
	}
}

// DescriptionCleanup selects whether a source's descriptions are cleaned of
// boilerplate (repeated channel text, sponsor reads, user patterns) in the
// sidecars and feed it writes. The stored description is never changed either way.
type DescriptionCleanup string

const (
	// DescriptionCleanupOff writes descriptions exactly as stored (the default).
	DescriptionCleanupOff DescriptionCleanup = "off"
	// DescriptionCleanupOn removes boilerplate paragraphs from what is written.
	DescriptionCleanupOn DescriptionCleanup = "on"
)

// IsValid reports whether the value is a recognized mode. The zero value is not
// valid here; use Effective to treat it as off.
func (d DescriptionCleanup) IsValid() bool {
	return d == DescriptionCleanupOff || d == DescriptionCleanupOn
}

// Effective maps the zero value to off, so a Source built without the field
// behaves like every pre-existing source.
func (d DescriptionCleanup) Effective() DescriptionCleanup {
	if d == "" {
		return DescriptionCleanupOff
	}
	return d
}

// InclusionRule decides whether a category of media (Shorts, livestreams) is
// downloaded, ignored, or downloaded only when it already exists locally.
type InclusionRule string

const (
	// InclusionInclude downloads media in the category.
	InclusionInclude InclusionRule = "include"
	// InclusionExclude skips media in the category entirely.
	InclusionExclude InclusionRule = "exclude"
)

// IsValid reports whether the inclusion rule is a recognized value.
func (i InclusionRule) IsValid() bool {
	return i == InclusionInclude || i == InclusionExclude
}

// MediaStatus is the lifecycle state of a single downloadable item.
type MediaStatus string

const (
	// MediaPending has been indexed but not yet downloaded.
	MediaPending MediaStatus = "pending"
	// MediaDownloading is actively being fetched by yt-dlp.
	MediaDownloading MediaStatus = "downloading"
	// MediaDownloaded is present on disk.
	MediaDownloaded MediaStatus = "downloaded"
	// MediaFailed errored during download and may be retried.
	MediaFailed MediaStatus = "failed"
	// MediaSkipped was excluded by a Source rule (filter, cutoff, Shorts, etc.).
	MediaSkipped MediaStatus = "skipped"
	// MediaUnavailable is refused by the provider — members-only, private,
	// removed, or region-locked. Distinct from MediaFailed because retrying
	// cannot help, and distinct from MediaSkipped because the user did not ask to
	// exclude it and probably wants to know it exists.
	MediaUnavailable MediaStatus = "unavailable"
	// MediaDeleted is a tombstone: the user removed this item's file on purpose.
	// The row stays so a rescan that rediscovers the video knows not to fetch it
	// again — deleting the row instead would leave re-downloading at the mercy
	// of whatever the source's filters happen to say that day.
	MediaDeleted MediaStatus = "deleted"
)

// IsValid reports whether the media status is a recognized value.
func (m MediaStatus) IsValid() bool {
	switch m {
	case MediaPending, MediaDownloading, MediaDownloaded, MediaFailed,
		MediaSkipped, MediaUnavailable, MediaDeleted:
		return true
	default:
		return false
	}
}

// IsTerminal reports whether the status represents a settled outcome that the
// scheduler will not act on again without an explicit retry.
func (m MediaStatus) IsTerminal() bool {
	return m == MediaDownloaded || m == MediaSkipped || m == MediaUnavailable
}
