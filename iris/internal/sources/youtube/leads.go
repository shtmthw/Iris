package youtube

// Lead calls (LEADS.md 4): search.list without the licence filter,
// channels.list, playlistItems.list and, for video lengths, videos.list.
// They share the adapter's key and quota counter with discovery, and are
// not a sources.Adapter. Only these four Data API endpoints are ever called; nothing here fetches a
// youtube.com page, a linked site or a write endpoint.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/sources"
)

// Lead call limits (LEADS.md 4.2, 4.3).
const (
	LeadSearchResults  = 50
	MaxChannelsPerCall = 50
	MaxRecentUploads   = 50
)

// ValidChannel reports whether s looks like a channel id.
func ValidChannel(s string) bool { return validChannel(s) }

var playlistRe = regexp.MustCompile(`^[A-Za-z0-9_-]{10,64}$`)

// SearchHit is one video of a search page.
type SearchHit struct {
	VideoID   string
	ChannelID string
}

// SearchPage is one search.list page.
type SearchPage struct {
	Hits          []SearchHit
	NextPageToken string
}

// Video lengths search.list can filter by. A search takes one of them.
const (
	LengthMedium = "medium" // 4 to 20 minutes
	LengthLong   = "long"   // over 20 minutes
)

// LeadSearch is one search.list page to read for a lead query.
type LeadSearch struct {
	Query     string
	After     time.Time // published after
	Length    string    // LengthMedium, LengthLong, or "" for any, Shorts included
	Lang      string    // relevanceLanguage, a hint and not a filter; "" for none
	PageToken string
}

// SearchVideos runs one search.list page for a lead query (LEADS.md 4.2):
// videos of every licence, by relevance. It costs one search_calls.
func (a *Adapter) SearchVideos(ctx context.Context, ls LeadSearch) (SearchPage, error) {
	v := url.Values{
		"part": {"snippet"}, "type": {"video"}, "q": {ls.Query}, "maxResults": {strconv.Itoa(LeadSearchResults)},
		"publishedAfter": {ls.After.UTC().Format(time.RFC3339)}, "order": {"relevance"}, "safeSearch": {"moderate"},
	}
	if ls.PageToken != "" {
		v.Set("pageToken", ls.PageToken)
	}
	if ls.Length != "" {
		v.Set("videoDuration", ls.Length)
	}
	if ls.Lang != "" {
		v.Set("relevanceLanguage", ls.Lang)
	}
	// Lead responses are never cached: they hold channel and video
	// descriptions, which leads don't store (LEADS.md 8.1).
	body, err := a.c.Get(ctx, httpx.Call{Source: sources.YouTube, URL: a.o.BaseURL + "/search?" + v.Encode(), BeforeNetwork: a.take(BucketSearch), Key: keySpec})
	if err != nil {
		return SearchPage{}, err
	}
	var sr struct {
		NextPageToken string `json:"nextPageToken"`
		Items         []struct {
			ID struct {
				VideoID string `json:"videoId"`
			} `json:"id"`
			Snippet struct {
				ChannelID string `json:"channelId"`
			} `json:"snippet"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &sr); err != nil {
		return SearchPage{}, fmt.Errorf("youtube: bad search response: %w", err)
	}
	p := SearchPage{NextPageToken: sr.NextPageToken}
	if len(p.NextPageToken) > 200 {
		p.NextPageToken = ""
	}
	for _, it := range sr.Items {
		if validID(it.ID.VideoID) && validChannel(it.Snippet.ChannelID) {
			p.Hits = append(p.Hits, SearchHit{VideoID: it.ID.VideoID, ChannelID: it.Snippet.ChannelID})
		}
	}
	return p, nil
}

// Channel is what channels.list gives a lead (LEADS.md 4.3).
type Channel struct {
	ID          string
	Title       string
	Description string
	CustomURL   string
	Country     string
	PublishedAt time.Time
	// Subscribers is nil when the channel hides its count.
	Subscribers *int64
	VideoCount  int64
	ViewCount   int64
	Uploads     string // the uploads playlist id
}

// Channels runs channels.list for up to 50 ids, one unit. Channels missing
// from the answer (deleted or suspended) are simply not returned.
func (a *Adapter) Channels(ctx context.Context, ids []string) ([]Channel, error) {
	var valid []string
	for _, id := range ids {
		if validChannel(id) {
			valid = append(valid, id)
		}
	}
	if len(valid) == 0 {
		return nil, nil
	}
	if len(valid) > MaxChannelsPerCall {
		return nil, fmt.Errorf("youtube: at most %d channels per call", MaxChannelsPerCall)
	}
	v := url.Values{"part": {"snippet,statistics,contentDetails"}, "id": {strings.Join(valid, ",")}, "maxResults": {strconv.Itoa(MaxChannelsPerCall)}}
	body, err := a.c.Get(ctx, httpx.Call{Source: sources.YouTube, URL: a.o.BaseURL + "/channels?" + v.Encode(), BeforeNetwork: a.take(BucketUnits), Key: keySpec})
	if err != nil {
		return nil, err
	}
	var cr struct {
		Items []struct {
			ID      string `json:"id"`
			Snippet struct {
				Title       string `json:"title"`
				Description string `json:"description"`
				CustomURL   string `json:"customUrl"`
				Country     string `json:"country"`
				PublishedAt string `json:"publishedAt"`
			} `json:"snippet"`
			Statistics struct {
				SubscriberCount       string `json:"subscriberCount"`
				HiddenSubscriberCount bool   `json:"hiddenSubscriberCount"`
				VideoCount            string `json:"videoCount"`
				ViewCount             string `json:"viewCount"`
			} `json:"statistics"`
			ContentDetails struct {
				RelatedPlaylists struct {
					Uploads string `json:"uploads"`
				} `json:"relatedPlaylists"`
			} `json:"contentDetails"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &cr); err != nil {
		return nil, fmt.Errorf("youtube: bad channels response: %w", err)
	}
	asked := map[string]bool{}
	for _, id := range valid {
		asked[id] = true
	}
	var out []Channel
	for _, it := range cr.Items {
		if !asked[it.ID] {
			continue
		}
		asked[it.ID] = false // once
		c := Channel{ID: it.ID, Title: it.Snippet.Title, Description: it.Snippet.Description,
			CustomURL: it.Snippet.CustomURL, Country: strings.ToUpper(it.Snippet.Country)}
		if t, err := time.Parse(time.RFC3339, it.Snippet.PublishedAt); err == nil {
			c.PublishedAt = t
		}
		if !it.Statistics.HiddenSubscriberCount {
			if n, err := strconv.ParseInt(it.Statistics.SubscriberCount, 10, 64); err == nil {
				c.Subscribers = &n
			}
		}
		c.VideoCount, _ = strconv.ParseInt(it.Statistics.VideoCount, 10, 64)
		c.ViewCount, _ = strconv.ParseInt(it.Statistics.ViewCount, 10, 64)
		if up := it.ContentDetails.RelatedPlaylists.Uploads; playlistRe.MatchString(up) {
			c.Uploads = up
		}
		if !countryRe.MatchString(c.Country) {
			c.Country = ""
		}
		out = append(out, c)
	}
	return out, nil
}

var countryRe = regexp.MustCompile(`^[A-Z]{2}$`)

// Upload is one recent upload from the uploads playlist.
type Upload struct {
	VideoID     string
	Title       string
	Description string
	PublishedAt time.Time
}

// RecentUploads runs playlistItems.list on an uploads playlist, one unit.
// A 404 (the playlist is gone, reason playlistNotFound [CONFIRM]) gives no
// uploads and no error.
func (a *Adapter) RecentUploads(ctx context.Context, playlist string, n int) ([]Upload, error) {
	if !playlistRe.MatchString(playlist) {
		return nil, nil
	}
	n = min(max(n, 1), MaxRecentUploads)
	v := url.Values{"part": {"snippet,contentDetails"}, "playlistId": {playlist}, "maxResults": {strconv.Itoa(n)}}
	body, err := a.c.Get(ctx, httpx.Call{Source: sources.YouTube, URL: a.o.BaseURL + "/playlistItems?" + v.Encode(), BeforeNetwork: a.take(BucketUnits), Key: keySpec})
	if err != nil {
		var se *httpx.StatusError
		if errors.As(err, &se) && se.Status == 404 {
			return nil, nil
		}
		return nil, err
	}
	var pr struct {
		Items []struct {
			Snippet struct {
				Title       string `json:"title"`
				Description string `json:"description"`
			} `json:"snippet"`
			ContentDetails struct {
				VideoID          string `json:"videoId"`
				VideoPublishedAt string `json:"videoPublishedAt"`
			} `json:"contentDetails"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &pr); err != nil {
		return nil, fmt.Errorf("youtube: bad playlistItems response: %w", err)
	}
	var out []Upload
	for _, it := range pr.Items {
		u := Upload{Title: it.Snippet.Title, Description: it.Snippet.Description}
		if validID(it.ContentDetails.VideoID) {
			u.VideoID = it.ContentDetails.VideoID
		}
		if t, err := time.Parse(time.RFC3339, it.ContentDetails.VideoPublishedAt); err == nil {
			u.PublishedAt = t
		}
		out = append(out, u)
		if len(out) == n {
			break
		}
	}
	return out, nil
}

// Video is what videos.list gives the niche filter about an upload.
type Video struct {
	Seconds float64  // 0 when unknown or a live stream that hasn't ended
	Tags    []string // the uploader's own tags
	Lang    string   // the audio language the uploader set, such as "en-GB"
	// Gaming: the uploader filed it under YouTube's Gaming category, or
	// YouTube's own topics for it name a kind of video game.
	Gaming bool
}

// gamingCategory is the id of YouTube's Gaming category.
const gamingCategory = "20"

// gameTopic reports a topicCategories link about video games, such as
// https://en.wikipedia.org/wiki/Action-adventure_game or Video_game_culture.
func gameTopic(link string) bool {
	t := strings.ToLower(link[strings.LastIndexByte(link, '/')+1:])
	return strings.Contains(t, "video_game") || strings.HasSuffix(t, "_game")
}

// Videos runs videos.list for up to 50 video ids, one unit whatever the
// parts. A video YouTube doesn't return is left out.
func (a *Adapter) Videos(ctx context.Context, ids []string) (map[string]Video, error) {
	var valid []string
	for _, id := range ids {
		if validID(id) {
			valid = append(valid, id)
		}
	}
	if len(valid) == 0 {
		return nil, nil
	}
	if len(valid) > MaxRecentUploads {
		return nil, fmt.Errorf("youtube: at most %d videos per call", MaxRecentUploads)
	}
	v := url.Values{"part": {"contentDetails,snippet,topicDetails"}, "id": {strings.Join(valid, ",")}, "maxResults": {strconv.Itoa(MaxRecentUploads)}}
	body, err := a.c.Get(ctx, httpx.Call{Source: sources.YouTube, URL: a.o.BaseURL + "/videos?" + v.Encode(), BeforeNetwork: a.take(BucketUnits), Key: keySpec})
	if err != nil {
		return nil, err
	}
	var vr struct {
		Items []struct {
			ID             string `json:"id"`
			ContentDetails struct {
				Duration string `json:"duration"`
			} `json:"contentDetails"`
			Snippet struct {
				Tags                 []string `json:"tags"`
				DefaultAudioLanguage string   `json:"defaultAudioLanguage"`
				CategoryID           string   `json:"categoryId"`
			} `json:"snippet"`
			TopicDetails struct {
				Categories []string `json:"topicCategories"`
			} `json:"topicDetails"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &vr); err != nil {
		return nil, fmt.Errorf("youtube: bad videos response: %w", err)
	}
	out := map[string]Video{}
	for _, it := range vr.Items {
		out[it.ID] = Video{Seconds: ParseISODuration(it.ContentDetails.Duration), Tags: it.Snippet.Tags, Lang: it.Snippet.DefaultAudioLanguage,
			Gaming: it.Snippet.CategoryID == gamingCategory || slices.ContainsFunc(it.TopicDetails.Categories, gameTopic)}
	}
	return out, nil
}

// Activity is a channel's upload rate from its recent uploads (LEADS.md
// 4.3): uploads in the newest 90 days of the list divided by 3, and the
// newest upload time. The 90 days count back from now.
func Activity(ups []Upload, now time.Time) (perMonth float64, last time.Time) {
	n := 0
	cut := now.Add(-90 * 24 * time.Hour)
	for _, u := range ups {
		if u.PublishedAt.After(last) {
			last = u.PublishedAt
		}
		if !u.PublishedAt.IsZero() && u.PublishedAt.After(cut) {
			n++
		}
	}
	return float64(n) / 3, last
}
