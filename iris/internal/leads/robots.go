package leads

import (
	"regexp"
	"strings"
)

// robotsAgent is the name robots.txt rules know Iris by, the start of its
// User-Agent.
const robotsAgent = "iris"

// robots are the rules of one site's robots.txt that apply to Iris (RFC
// 9309): the group that names it, else the one for every crawler.
type robots struct {
	rules []robotsRule
	none  bool // nothing may be read
}

type robotsRule struct {
	allow bool
	path  string
	re    *regexp.Regexp
}

func parseRobots(text string) robots {
	var own, all []robotsRule
	named := false      // a group names Iris
	var agents []string // of the group being read
	reading := false    // its agent lines are still coming
	for line := range strings.SplitSeq(text, "\n") {
		line, _, _ = strings.Cut(line, "#")
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		switch k {
		case "user-agent":
			if !reading {
				agents = nil
			}
			agents, reading = append(agents, strings.ToLower(v)), true
			named = named || strings.ToLower(v) == robotsAgent
		case "allow", "disallow":
			reading = false
			if v == "" {
				continue // "Disallow:" allows everything
			}
			r := robotsRule{allow: k == "allow", path: v, re: robotsPath(v)}
			for _, a := range agents {
				switch a {
				case robotsAgent:
					own = append(own, r)
				case "*":
					all = append(all, r)
				}
			}
		default:
			reading = false
		}
	}
	if named {
		return robots{rules: own}
	}
	return robots{rules: all}
}

// robotsPath compiles a rule's path, where * is anything and a final $ the
// end.
func robotsPath(p string) *regexp.Regexp {
	p, end := strings.CutSuffix(p, "$")
	re := "^" + strings.ReplaceAll(regexp.QuoteMeta(p), `\*`, ".*")
	if end {
		re += "$"
	}
	return regexp.MustCompile(re)
}

// allows reports whether a path may be read: the longest rule that matches
// decides, and Allow wins a tie.
func (r robots) allows(path string) bool {
	if r.none {
		return false
	}
	if path == "" {
		path = "/"
	}
	best, ok := -1, true
	for _, x := range r.rules {
		if n := len(x.path); x.re.MatchString(path) && (n > best || n == best && x.allow) {
			best, ok = n, x.allow
		}
	}
	return ok
}
