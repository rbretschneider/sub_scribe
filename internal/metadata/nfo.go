// Package metadata generates media-server sidecar files (Kodi/Jellyfin .nfo)
// from domain media. It is pure with respect to its inputs: building the XML
// document has no side effects, and only the Writer touches the filesystem.
package metadata

import (
	"encoding/xml"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"sub_scribe/internal/domain"
)

const (
	// airedDateLayout is the YYYY-MM-DD format Kodi/Jellyfin expect for the
	// <aired> element.
	airedDateLayout = "2006-01-02"

	// uniqueIDType labels the <uniqueid> so media servers know its origin.
	uniqueIDType = "sub_scribe"
)

// episodeDetails is the root <episodedetails> element of a Kodi/Jellyfin
// episode NFO document.
type episodeDetails struct {
	XMLName xml.Name `xml:"episodedetails"`
	Title   string   `xml:"title"`
	// Season and Episode are omitted when unknown rather than written as zero,
	// which a media server would read as a genuine "season 0, episode 0".
	Season  int    `xml:"season,omitempty"`
	Episode int    `xml:"episode,omitempty"`
	Plot    string `xml:"plot"`
	Aired   string `xml:"aired"`
	// MPAA is the parental-guidance rating (e.g. "TV-MA"); media servers read
	// it as the content rating that restricted profiles filter on.
	MPAA     string   `xml:"mpaa,omitempty"`
	Studio   string   `xml:"studio"`
	UniqueID uniqueID `xml:"uniqueid"`
	Runtime  int      `xml:"runtime"`
}

// tvShowDetails is the root <tvshow> element of the series-level NFO that goes
// at a channel folder's root.
//
// Without it a media server has only the folder name to identify the series by,
// which it then matches against an online database — the failure that turns a
// channel called "Channel 5 with Andrew Callaghan" into a Japanese anime called
// "A-Channel". Stating the title locally removes the guesswork entirely.
type tvShowDetails struct {
	XMLName  xml.Name `xml:"tvshow"`
	Title    string   `xml:"title"`
	Plot     string   `xml:"plot,omitempty"`
	MPAA     string   `xml:"mpaa,omitempty"`
	Studio   string   `xml:"studio,omitempty"`
	UniqueID uniqueID `xml:"uniqueid"`
}

// uniqueID is the <uniqueid> element carrying the provider's stable identifier.
type uniqueID struct {
	Type  string `xml:"type,attr"`
	Value string `xml:",chardata"`
}

// movieDetails is the root <movie> element of a Kodi-style movie NFO document,
// for a flat library where each video stands alone rather than belonging to a
// season.
type movieDetails struct {
	XMLName   xml.Name `xml:"movie"`
	Title     string   `xml:"title"`
	Plot      string   `xml:"plot"`
	Year      int      `xml:"year"`
	Premiered string   `xml:"premiered"`
	MPAA      string   `xml:"mpaa,omitempty"`
	Studio    string   `xml:"studio"`
	UniqueID  uniqueID `xml:"uniqueid"`
	Runtime   int      `xml:"runtime"`
}

// BuildNFO renders media into the NFO document matching the given format. An
// empty or unrecognized format falls back to the Jellyfin layout, since the
// Kodi/Jellyfin NFO is the widely-read default.
func BuildNFO(media domain.Media, show domain.ShowInfo, format domain.MetadataFormat, numbering SeasonEpisode) ([]byte, error) {
	if format == domain.MetadataMovie {
		return BuildMovieNFO(media, show)
	}
	return BuildEpisodeNFO(media, show, numbering)
}

// BuildEpisodeNFO renders media into a Kodi/Jellyfin-compatible
// <episodedetails> XML document. The show's name becomes the <studio> and its
// content rating the <mpaa>. The returned bytes carry the XML header and are
// safe to write directly to a .nfo file.
func BuildEpisodeNFO(media domain.Media, show domain.ShowInfo, numbering SeasonEpisode) ([]byte, error) {
	details := newEpisodeDetails(media, show, numbering)
	return marshalNFO(details, "episode")
}

// BuildMovieNFO renders media into a Plex-compatible <movie> XML document.
func BuildMovieNFO(media domain.Media, show domain.ShowInfo) ([]byte, error) {
	return marshalNFO(newMovieDetails(media, show), "movie")
}

// marshalNFO renders an NFO element to bytes with the XML header prepended.
func marshalNFO(details any, kind string) ([]byte, error) {
	body, err := xml.MarshalIndent(details, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal %s nfo: %w", kind, err)
	}
	return append([]byte(xml.Header), body...), nil
}

// newMovieDetails maps domain media onto the movie NFO element structure.
func newMovieDetails(media domain.Media, show domain.ShowInfo) movieDetails {
	meta := media.Metadata
	return movieDetails{
		Title:     meta.Title,
		Plot:      plotFor(media),
		Year:      meta.UploadDate.Year(),
		Premiered: meta.UploadDate.Format(airedDateLayout),
		MPAA:      show.ContentRating,
		Studio:    show.Name,
		UniqueID:  uniqueID{Type: uniqueIDType, Value: media.ExternalID},
		Runtime:   runtimeMinutes(meta.Duration),
	}
}

// newEpisodeDetails maps domain media onto the NFO element structure.
func newEpisodeDetails(media domain.Media, show domain.ShowInfo, numbering SeasonEpisode) episodeDetails {
	meta := media.Metadata
	return episodeDetails{
		Title:    meta.Title,
		Season:   numbering.Season,
		Episode:  numbering.Episode,
		Plot:     plotFor(media),
		Aired:    meta.UploadDate.Format(airedDateLayout),
		MPAA:     show.ContentRating,
		Studio:   show.Name,
		UniqueID: uniqueID{Type: uniqueIDType, Value: media.ExternalID},
		Runtime:  runtimeMinutes(meta.Duration),
	}
}

// plotFor renders the NFO plot: the video's description with the original
// watch URL appended as a final line, so the link back to the source is
// available inside Plex/Jellyfin without leaving the library. A blank line
// separates the two so the link never runs into the description's last words.
func plotFor(media domain.Media) string {
	url := media.WatchURL()
	if url == "" {
		return media.Metadata.Description
	}
	if media.Metadata.Description == "" {
		return url
	}
	return media.Metadata.Description + "\n\n" + url
}

// SeasonEpisode is the numbering an episode NFO declares. The zero value means
// "not known", and both elements are then left out.
type SeasonEpisode struct {
	Season  int
	Episode int
}

// seasonEpisodePattern matches the "s2026e072401" token in a file name.
var seasonEpisodePattern = regexp.MustCompile(`(?i)\bs(\d{1,4})e(\d{1,6})\b`)

// ParseSeasonEpisode reads the season and episode out of a file name.
//
// The numbering is taken from the name rather than recomputed because the name
// is what a media server parses. Deriving it separately would let the two
// disagree, and an NFO that contradicts the filename is worse than one that
// stays quiet: the server has to pick, and the user cannot tell which it picked.
func ParseSeasonEpisode(name string) (SeasonEpisode, bool) {
	match := seasonEpisodePattern.FindStringSubmatch(filepath.Base(name))
	if match == nil {
		return SeasonEpisode{}, false
	}
	season, err := strconv.Atoi(match[1])
	if err != nil {
		return SeasonEpisode{}, false
	}
	episode, err := strconv.Atoi(match[2])
	if err != nil {
		return SeasonEpisode{}, false
	}
	return SeasonEpisode{Season: season, Episode: episode}, true
}

// BuildShowNFO renders the series-level <tvshow> document for a channel.
func BuildShowNFO(show domain.ShowInfo, url string) ([]byte, error) {
	return marshalNFO(tvShowDetails{
		Title:    show.Name,
		Plot:     url,
		MPAA:     show.ContentRating,
		Studio:   show.Name,
		UniqueID: uniqueID{Type: uniqueIDType, Value: url},
	}, "tvshow")
}

// runtimeMinutes converts a duration to whole minutes, truncating any
// remaining seconds, matching the integer <runtime> media servers expect.
func runtimeMinutes(d time.Duration) int {
	return int(d / time.Minute)
}
