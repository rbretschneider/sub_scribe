package metadata

import (
	"strings"
	"testing"

	"sub_scribe/internal/domain"
)

func TestEpisodeNFOCarriesTheContentRating(t *testing.T) {
	body, err := BuildEpisodeNFO(sampleMedia(), domain.ShowInfo{Name: "Chan", ContentRating: "TV-MA"}, SeasonEpisode{})
	if err != nil {
		t.Fatalf("BuildEpisodeNFO: %v", err)
	}
	if !strings.Contains(string(body), "<mpaa>TV-MA</mpaa>") {
		t.Errorf("episode NFO missing <mpaa>:\n%s", body)
	}
}

func TestShowNFOCarriesTheContentRating(t *testing.T) {
	body, err := BuildShowNFO(domain.ShowInfo{Name: "Chan", ContentRating: "TV-MA"}, "https://example.test")
	if err != nil {
		t.Fatalf("BuildShowNFO: %v", err)
	}
	if !strings.Contains(string(body), "<mpaa>TV-MA</mpaa>") {
		t.Errorf("show NFO missing <mpaa>:\n%s", body)
	}
}

func TestMovieNFOCarriesTheContentRating(t *testing.T) {
	body, err := BuildMovieNFO(sampleMedia(), domain.ShowInfo{Name: "Chan", ContentRating: "TV-MA"})
	if err != nil {
		t.Fatalf("BuildMovieNFO: %v", err)
	}
	if !strings.Contains(string(body), "<mpaa>TV-MA</mpaa>") {
		t.Errorf("movie NFO missing <mpaa>:\n%s", body)
	}
}

func TestNFOOmitsTheRatingElementWhenUnset(t *testing.T) {
	episode, err := BuildEpisodeNFO(sampleMedia(), domain.ShowInfo{Name: "Chan"}, SeasonEpisode{})
	if err != nil {
		t.Fatalf("BuildEpisodeNFO: %v", err)
	}
	show, err := BuildShowNFO(domain.ShowInfo{Name: "Chan"}, "https://example.test")
	if err != nil {
		t.Fatalf("BuildShowNFO: %v", err)
	}
	for _, body := range [][]byte{episode, show} {
		if strings.Contains(string(body), "mpaa") {
			t.Errorf("an empty rating must write no <mpaa> element:\n%s", body)
		}
	}
}
