package leads

// What Go reads from the uploads before the model is asked (2026-12-22).
// YouTube says how long a video is, what language it is in and how it is
// tagged, and descriptions list chapters and credits far below the 300
// runes the model sees. Reading those here settles some checks for certain,
// saves the model calls on channels that can't match, and gives it evidence
// for the rest.

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/shtmthw/Iris/iris/internal/sources/youtube"
	"github.com/shtmthw/Iris/iris/internal/textx"
)

const (
	minChapters        = 3 // YouTube shows chapters from three timestamps up
	maxProductionLines = 6
	maxProductionRunes = 140
	maxTags            = 12
	maxTagRunes        = 40
)

var chapterRe = regexp.MustCompile(`(?m)^[^\pL\pN\n]{0,6}(?:\d{1,2}:)?\d{1,2}:\d{2}\b`)

// chapters counts the lines of a description that start with a timestamp,
// 0 when there are too few for YouTube to show chapters.
func chapters(desc string) int {
	if n := len(chapterRe.FindAllString(desc, -1)); n >= minChapters {
		return n
	}
	return 0
}

// productionRe finds the description lines that say how a video is made:
// who or what speaks, who appears, where the pictures come from.
var productionRe = regexp.MustCompile(`(?i)\b(voice[ -]?over|voiced|narrat(?:ed|or|ion)|script(?:ed|writer)?|written by|writers?|edit(?:ed|or) by|editors?|animat(?:ed|ion|or)|stock footage|footage|text[ -]to[ -]speech|ai[ -](?:generated|voice|narrat\w*)|hosts?|hosted|presenters?|presented by|on camera|filmed|podcast|livestream|interview)\b`)

// production lists the lines of the uploads' descriptions that say how the
// videos are made, each once.
func production(ups []ScoreUpload) []string {
	var out []string
	for _, u := range ups {
		for _, l := range strings.Split(u.Description, "\n") {
			if !productionRe.MatchString(l) {
				continue
			}
			l = textx.Plain(l, maxProductionRunes)
			if l == "" || slices.Contains(out, l) {
				continue
			}
			if out = append(out, l); len(out) == maxProductionLines {
				return out
			}
		}
	}
	return out
}

// commonTags lists the uploads' most used tags, the most used first.
func commonTags(ups []ScoreUpload) []string {
	n := map[string]int{}
	var out []string
	for _, u := range ups {
		for _, t := range u.Tags {
			if t = strings.ToLower(textx.Plain(t, maxTagRunes)); t == "" {
				continue
			}
			if n[t]++; n[t] == 1 {
				out = append(out, t)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b string) int { return n[b] - n[a] })
	return out[:min(len(out), maxTags)]
}

// inLanguage matches a title that names the language it is told in, such as
// "Movie Explained in Hindi". Languages that are also common adjectives in
// English titles ("in Chinese history") count only at the end of a phrase.
var inLanguage = regexp.MustCompile(`(?i)\b(?:in|explained)\s+(?:hindi|urdu|bangla|bengali|tamil|telugu|malayalam|kannada|marathi|punjabi|gujarati|nepali|sinhala|tagalog)\b` +
	`|\b(?:hindi|urdu|bangla|tamil|telugu)\s+(?:me|mein|dubbed|explanation|explained)\b` +
	`|\bin\s+(?:arabic|spanish|portuguese|french|german|italian|russian|turkish|indonesian|malay|vietnamese|thai|filipino|korean|japanese|chinese)\s*(?:$|[^\pL\pN\s'’-])`)

// otherLanguage reports whether a channel's recent videos are clearly not in
// lang ("en"): by the audio language the uploader set, and by titles in
// another script or that name their language. Many uploaders set it on some
// videos only, so videos that say nothing are left out once at least
// minOtherLang say something else; below that most videos must. Doubt keeps
// the channel. lang "" allows every language; the title signs are read for
// English only.
func otherLanguage(lang string, ups []youtube.Upload, vids map[string]youtube.Video) bool {
	if lang == "" {
		return false
	}
	same, other := 0, 0
	for _, u := range ups {
		l := primaryLang(vids[u.VideoID].Lang)
		switch {
		case l != "" && l != lang, lang == "en" && (inLanguage.MatchString(u.Title) || nonLatin(u.Title)):
			other++ // also a video set to English by default and titled otherwise
		case l == lang:
			same++
		}
	}
	return other > same && (other >= minOtherLang || other*2 > len(ups))
}

const minOtherLang = 3

// primaryLang is a language tag's language, "" for none or for "no
// linguistic content".
func primaryLang(tag string) string {
	l, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(tag)), "-")
	if l == "zxx" || l == "und" {
		return ""
	}
	return l
}

// nonLatin reports whether a good part of a title's letters are not Latin:
// bilingual titles put the video's own language first and English after it.
func nonLatin(s string) bool {
	latin, other := 0, 0
	for _, r := range s {
		switch {
		case !unicode.IsLetter(r):
		case unicode.Is(unicode.Latin, r):
			latin++
		default:
			other++
		}
	}
	return other*3 > latin && other >= 3
}

// gameName finds a video game, or footage of one, in a title or a tag. Only
// words that mean nothing else: "warzone" or "xbox" also fit a war or a
// business video.
var gameName = regexp.MustCompile(`(?i)\b(?:gta(?: ?(?:[3-6]|iv|vi?|online|rp|san andreas))?|grand theft auto|game ?plays?|let'?s play|play ?through|roblox|minecraft|fortnite|forza(?: horizon)?|beamng(?:\.?drive)?|assetto corsa|gran turismo|need for speed|nfs|euro truck simulator|car parking multiplayer|car simulator|call of duty|pubg|red dead redemption|rdr2|cyberpunk 2077|elden ring|skyrim|the sims [1-5]|flight simulator|hoi4|hearts of iron)\b`)

// gameTopic finds a topic that asks for video games.
var gameTopic = regexp.MustCompile(`(?i)\b(?:video ?games?|games?|gaming|gamers?|esports?)\b`)

// gaming reports whether at least half of a channel's recent videos are
// about or made from video games: by YouTube's category and topics, or by a
// game's name in the title or the tags. Those channels turn up for every
// kind of topic (GTA 5 car videos for "car"), and none is a real one.
func gaming(ups []youtube.Upload, vids map[string]youtube.Video) bool {
	n := 0
	for _, u := range ups {
		v := vids[u.VideoID]
		if v.Gaming || gameName.MatchString(u.Title) || slices.ContainsFunc(v.Tags, gameName.MatchString) {
			n++
		}
	}
	return n > 0 && n*2 >= len(ups)
}

// wantsGames reports whether a topic that found c is itself about video
// games. No niche of the agency's is, so only a topic outside them can be.
func (r Run) wantsGames(c WorkChannel) bool {
	return slices.ContainsFunc(r.Niches, func(n Niche) bool {
		if n.Kind != KindOther || !slices.ContainsFunc(c.FoundBy, func(f FoundBy) bool { return f.Niche == n.Label }) {
			return false
		}
		t := n.Label + "\n" + strings.Join(n.Queries, "\n")
		return gameTopic.MatchString(t) || gameName.MatchString(t)
	})
}
