package main

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ── Cleanup rules ─────────────────────────────────────────────────────────────
//
// Two fixed collections: movies, and seasons of shows (Maintainerr's ended
// and continuing show collections in one). Only the day counts
// and three user names are settings (see Config). Each rule is written as a
// Maintainerr condition and evaluated the way Maintainerr's rule comparator
// (rule.comparator.service.ts) does it, quirks included, so the collections
// come out the same as Maintainerr's:
//
//   - A rule set is a list of sections. Inside a section the conditions run
//     left to right: an OR condition adds the items it matches, an AND
//     condition drops the ones it doesn't. Each section is joined to the result
//     so far by its own operator (OR = union, AND = intersection), again left
//     to right.
//   - A value that is missing (null) never matches: an OR condition doesn't
//     add the item and an AND condition drops it. NOT_EQUALS included.
//   - A value that could not be read (Seerr has no id for it, Sonarr doesn't
//     list the season) is "transient": the item is not matched, but if it is
//     already in the collection it stays there rather than being dropped.
//   - Text is compared case-insensitively.

type cleanupCollection struct {
	ID              string // movies | tv (state key, URL filter)
	Name            string
	Seasons         bool
	DeleteAfterDays int
	Action          string // delete | delete-show-if-empty (see removesShow)
	alwaysUser      string // for removesShow
	sections        []ruleSection
}

type ruleSection struct {
	Label string // plain words for the page
	Op    string // OR | AND: joins the section to the result so far ("" first)
	Rules []ruleSpec
}

type ruleSpec struct {
	Operator    string // AND | OR inside the section; ignored on its first rule
	FirstValue  string
	Action      string
	LastValue   string
	CustomValue *customSpec
}

type customSpec struct {
	Type  string // text | number | boolean | custom_days
	Value string
}

// Properties the rules read, with whether each is a date (a custom_days value
// only turns into a date against a date property).
var cleanupProps = map[string]bool{
	"Plex.seenBy":                         false,
	"Plex.addDate":                        true,
	"Plex.lastViewedAt":                   true,
	"Plex.viewCount":                      false,
	"Plex.sw_episodes":                    false,
	"Plex.sw_viewedEpisodes":              false,
	"Plex.sw_lastEpisodeAddedAt":          true,
	"Plex.sw_allEpisodesSeenBy":           false,
	"Plex.sw_allEpisodesSeenBySinceAdded": false,
	"Seerr.addUser":                       false,
	"Seerr.requestDate":                   true,
	"Seerr.isRequested":                   false,
	"Sonarr.status":                       false,
	"Sonarr.unaired_episodes":             false,
}

// cleanupRuleSettings are the knobs of the fixed rules.
type cleanupRuleSettings struct {
	Owner         string // the Plex account SharedUser watches on
	SharedUser    string // Seerr user with no Plex account of their own
	AlwaysUser    string // Seerr user whose requests go on schedule, watched or not
	MovieAgeDays  int    // a movie qualifies once it has been on the server this long
	MovieDelay    int
	SeasonAgeDays int // a season qualifies this long after its last watch, or after its last episode came if never watched
	SeasonDelay   int
}

func cond(op, first, action, last string, cv *customSpec) ruleSpec {
	return ruleSpec{Operator: op, FirstValue: first, Action: action, LastValue: last, CustomValue: cv}
}
func days(n int) *customSpec    { return &customSpec{Type: "custom_days", Value: strconv.Itoa(n)} }
func text(s string) *customSpec { return &customSpec{Type: "text", Value: s} }
func num(n int) *customSpec     { return &customSpec{Type: "number", Value: strconv.Itoa(n)} }
func boolean(b bool) *customSpec {
	return &customSpec{Type: "boolean", Value: strconv.FormatBool(b)}
}

func cleanupCollections(s cleanupRuleSettings) []*cleanupCollection {
	movies := &cleanupCollection{ID: "movies", Name: "Movies", DeleteAfterDays: s.MovieDelay, Action: "delete"}
	movies.sections = append(movies.sections, ruleSection{
		Label: "Everyone who requested it watched it",
		Rules: []ruleSpec{cond("", "Plex.seenBy", "CONTAINS_ALL", "Seerr.addUser", nil)},
	})
	if s.Owner != "" && s.SharedUser != "" {
		movies.sections = append(movies.sections, ruleSection{
			Label: s.SharedUser + " requested, " + s.Owner + " watched it", Op: "OR",
			Rules: []ruleSpec{
				cond("", "Plex.seenBy", "CONTAINS_PARTIAL", "", text(s.Owner)),
				cond("AND", "Seerr.addUser", "EQUALS", "", text(s.SharedUser)),
			},
		})
	}
	movies.sections = append(movies.sections,
		ruleSection{
			Label: "Here " + strconv.Itoa(s.MovieAgeDays) + "+ days", Op: "OR",
			Rules: []ruleSpec{cond("", "Plex.addDate", "BEFORE", "", days(s.MovieAgeDays))},
		},
		ruleSection{
			Label: "Not requested again since the last watch", Op: "AND",
			Rules: []ruleSpec{
				cond("", "Plex.lastViewedAt", "AFTER", "Seerr.requestDate", nil),
				cond("OR", "Plex.viewCount", "EQUALS", "", num(0)),
				cond("OR", "Plex.addDate", "BEFORE", "", days(s.MovieAgeDays)),
			},
		})
	if s.AlwaysUser != "" {
		movies.sections = append(movies.sections, ruleSection{
			Label: "Requested by " + s.AlwaysUser, Op: "OR",
			Rules: []ruleSpec{cond("", "Seerr.addUser", "EQUALS", "", text(s.AlwaysUser))},
		})
	}

	seasonRules := func() []ruleSection {
		secs := []ruleSection{
			{Label: "Last watched " + strconv.Itoa(s.SeasonAgeDays) + "+ days ago",
				Rules: []ruleSpec{
					cond("", "Plex.lastViewedAt", "BEFORE", "", days(s.SeasonAgeDays)),
					cond("AND", "Plex.sw_viewedEpisodes", "NOT_EQUALS", "", num(0)),
				}},
			{Label: "Never watched, out " + strconv.Itoa(s.SeasonAgeDays) + "+ days", Op: "OR",
				Rules: []ruleSpec{
					cond("", "Plex.sw_viewedEpisodes", "EQUALS", "", num(0)),
					cond("AND", "Plex.sw_lastEpisodeAddedAt", "BEFORE", "", days(s.SeasonAgeDays)),
				}},
			{Label: "Everyone who requested it watched it all", Op: "OR",
				Rules: []ruleSpec{cond("", "Plex.sw_allEpisodesSeenBySinceAdded", "CONTAINS_ALL", "Seerr.addUser", nil)}},
		}
		if s.Owner != "" && s.SharedUser != "" {
			secs = append(secs, ruleSection{Label: s.SharedUser + " requested, " + s.Owner + " watched it all", Op: "OR",
				Rules: []ruleSpec{
					cond("", "Plex.sw_allEpisodesSeenBy", "CONTAINS_PARTIAL", "", text(s.Owner)),
					cond("AND", "Seerr.addUser", "EQUALS", "", text(s.SharedUser)),
				}})
		}
		return append(secs,
			ruleSection{Label: "Not requested, all watched", Op: "OR",
				Rules: []ruleSpec{
					cond("", "Seerr.isRequested", "EQUALS", "", boolean(false)),
					cond("AND", "Plex.sw_viewedEpisodes", "EQUALS", "Plex.sw_episodes", nil),
				}},
			ruleSection{Label: "Not requested again since the last watch", Op: "AND",
				Rules: []ruleSpec{
					cond("", "Plex.lastViewedAt", "AFTER", "Seerr.requestDate", nil),
					cond("OR", "Plex.sw_viewedEpisodes", "EQUALS", "", num(0)),
					cond("OR", "Seerr.isRequested", "EQUALS", "", boolean(false)),
				}},
			ruleSection{Label: "Season finished airing", Op: "AND",
				Rules: []ruleSpec{cond("", "Sonarr.unaired_episodes", "EQUALS", "", boolean(false))}},
		)
	}

	// One collection for every show. Ended and running shows go through the
	// same season rules; they only differ after a season is deleted: a show
	// that has ended (or that AlwaysUser requested) leaves Sonarr once it's
	// empty, a running one stays for its next season. Maintainerr needed two
	// collections for that, one per action.
	tv := &cleanupCollection{ID: "tv", Name: "TV shows", Seasons: true, DeleteAfterDays: s.SeasonDelay, Action: "delete-show-if-empty",
		alwaysUser: s.AlwaysUser, sections: seasonRules()}
	// Both old collections' last sections, left to right: running (and, with
	// AlwaysUser set, someone else requested it, which Seerr has to be able to
	// say), or ended, or AlwaysUser requested it.
	last := ruleSection{Label: "Show ended or still running", Op: "AND",
		Rules: []ruleSpec{cond("", "Sonarr.status", "EQUALS", "", text("continuing"))}}
	if s.AlwaysUser != "" {
		last.Rules = append(last.Rules, cond("AND", "Seerr.addUser", "NOT_EQUALS", "", text(s.AlwaysUser)))
	}
	last.Rules = append(last.Rules, cond("OR", "Sonarr.status", "EQUALS", "", text("ended")))
	if s.AlwaysUser != "" {
		last.Label = "Show ended or still running, or " + s.AlwaysUser + " requested"
		last.Rules = append(last.Rules, cond("OR", "Seerr.addUser", "EQUALS", "", text(s.AlwaysUser)))
	}
	tv.sections = append(tv.sections, last)

	return []*cleanupCollection{movies, tv}
}

// removesShow says whether deleting this season also takes the show out of
// Sonarr once it has nothing left: when the show has ended, or AlwaysUser
// requested it, compared the way the rules compare it (as the old Ended
// shows collection did).
func (c *cleanupCollection) removesShow(f *itemFacts) bool {
	if c.Action != "delete-show-if-empty" {
		return false
	}
	if f.SonarrStatus == "ended" {
		return true
	}
	if c.alwaysUser == "" {
		return false
	}
	ok, _, _ := evalRule(cond("", "Seerr.addUser", "EQUALS", "", text(c.alwaysUser)), f, time.Now())
	return ok
}

// ── Values ────────────────────────────────────────────────────────────────────

type rvKind int

const (
	rvNull rvKind = iota
	rvStr
	rvNum
	rvDate
	rvList
)

type ruleValue struct {
	kind rvKind
	s    string
	n    float64
	t    time.Time
	l    []string
}

func rvString(s string) ruleValue { return ruleValue{kind: rvStr, s: s} }
func rvNumber(n float64) ruleValue {
	return ruleValue{kind: rvNum, n: n}
}
func rvList_(l []string) ruleValue {
	if l == nil {
		l = []string{}
	}
	return ruleValue{kind: rvList, l: l}
}
func rvBool(b bool) ruleValue {
	if b {
		return rvNumber(1)
	}
	return rvNumber(0)
}

// rvTime is a date, or null for the zero time.
func rvTime(t time.Time) ruleValue {
	if t.IsZero() {
		return ruleValue{}
	}
	return ruleValue{kind: rvDate, t: t}
}

func (v ruleValue) String() string {
	switch v.kind {
	case rvStr:
		return strconv.Quote(v.s)
	case rvNum:
		return strconv.FormatFloat(v.n, 'f', -1, 64)
	case rvDate:
		return v.t.Local().Format("2 Jan 2006 15:04")
	case rvList:
		b, _ := json.Marshal(v.l)
		return string(b)
	}
	return "null"
}

// ── Facts: everything the rules read about one item ───────────────────────────

type itemFacts struct {
	SeenBy       []string  // accounts with a history row for the item
	AddDate      time.Time // Plex addedAt
	LastViewedAt time.Time // newest history row, or Plex's own lastViewedAt
	ViewCount    int

	Episodes                    int
	ViewedEpisodes              int
	LastEpisodeAddedAt          time.Time // addedAt of the highest-numbered episode; zero = epoch, as Maintainerr
	AllEpisodesSeenBy           []string
	AllEpisodesSeenBySinceAdded []string

	SeerrUnknown bool // no TMDB id: Seerr values are transient
	Requesters   []string
	RequestDate  time.Time

	SonarrSeries       bool   // series found in Sonarr
	SonarrSeasonListed bool   // the season is in Sonarr's season list
	SonarrStatus       string // continuing, ended, upcoming…
	Unaired            bool   // the season has a next airing
}

// value returns a property of the item and whether it could not be read.
func (f *itemFacts) value(prop string) (ruleValue, bool) {
	switch prop {
	case "Plex.seenBy":
		return rvList_(f.SeenBy), false
	case "Plex.addDate":
		return rvTime(f.AddDate), false
	case "Plex.lastViewedAt":
		return rvTime(f.LastViewedAt), false
	case "Plex.viewCount":
		return rvNumber(float64(f.ViewCount)), false
	case "Plex.sw_episodes":
		return rvNumber(float64(f.Episodes)), false
	case "Plex.sw_viewedEpisodes":
		return rvNumber(float64(f.ViewedEpisodes)), false
	case "Plex.sw_lastEpisodeAddedAt":
		if f.LastEpisodeAddedAt.IsZero() {
			return ruleValue{kind: rvDate, t: time.Unix(0, 0)}, false
		}
		return rvTime(f.LastEpisodeAddedAt), false
	case "Plex.sw_allEpisodesSeenBy":
		return rvList_(f.AllEpisodesSeenBy), false
	case "Plex.sw_allEpisodesSeenBySinceAdded":
		return rvList_(f.AllEpisodesSeenBySinceAdded), false
	case "Seerr.addUser":
		if f.SeerrUnknown {
			return ruleValue{}, true
		}
		return rvList_(f.Requesters), false
	case "Seerr.requestDate":
		if f.SeerrUnknown {
			return ruleValue{}, true
		}
		return rvTime(f.RequestDate), false
	case "Seerr.isRequested":
		if f.SeerrUnknown {
			return ruleValue{}, true
		}
		return rvBool(len(f.Requesters) > 0), false
	case "Sonarr.status":
		if !f.SonarrSeries || f.SonarrStatus == "" {
			return ruleValue{}, false
		}
		return rvString(f.SonarrStatus), false
	case "Sonarr.unaired_episodes":
		if !f.SonarrSeries {
			return ruleValue{}, false
		}
		if !f.SonarrSeasonListed {
			return ruleValue{}, true
		}
		return rvBool(f.Unaired), false
	}
	return ruleValue{}, true
}

// ── Evaluation ────────────────────────────────────────────────────────────────

type ruleTrace struct {
	Text   string // e.g. Plex.seenBy ["alice"] contains_all Seerr.addUser ["alice"]
	Result bool
	Op     string
	Note   string // "value missing", "couldn't read"
}

type sectionTrace struct {
	Label   string
	Unknown bool   // a value couldn't be read
	Op      string // OR | AND (joins the section to the result so far)
	Result  bool
	Rules   []ruleTrace
}

type evalResult struct {
	Match     bool
	Transient bool // a value couldn't be read: keep the item if it is already in
	Sections  []sectionTrace
}

func evalCollection(col *cleanupCollection, f *itemFacts, now time.Time) evalResult {
	var res evalResult
	result := false
	for si, section := range col.sections {
		sec := sectionTrace{Op: "OR", Label: section.Label}
		if si > 0 && section.Op == "AND" {
			sec.Op = "AND"
		}
		in := false
		for ri, r := range section.Rules {
			op := r.Operator
			if ri == 0 {
				op = "" // the section's operator, not the condition's
			}
			isAnd := op == "AND"
			// Maintainerr only looks at items an OR could still add, and an AND
			// could still drop.
			if (isAnd && !in) || (!isAnd && in) {
				sec.Rules = append(sec.Rules, ruleTrace{Text: ruleText(r, nil, nil), Op: op, Result: in, Note: "skipped"})
				continue
			}
			ok, transient, tr := evalRule(r, f, now)
			tr.Op = op
			if transient {
				res.Transient = true
				sec.Unknown = true
			}
			sec.Rules = append(sec.Rules, tr)
			if isAnd {
				in = in && ok
			} else {
				in = in || ok
			}
		}
		sec.Result = in
		if sec.Op == "AND" {
			result = result && in
		} else {
			result = result || in
		}
		res.Sections = append(res.Sections, sec)
	}
	res.Match = result
	return res
}

func evalRule(r ruleSpec, f *itemFacts, now time.Time) (bool, bool, ruleTrace) {
	v1, t1 := f.value(r.FirstValue)
	var v2 ruleValue
	var t2 bool
	if r.LastValue != "" {
		v2, t2 = f.value(r.LastValue)
	} else {
		v2 = customValue(r, now)
	}
	tr := ruleTrace{Text: ruleText(r, &v1, &v2)}
	transient := t1 || (r.LastValue != "" && t2)
	// A property on the right may be null and is still compared; a custom value
	// never is null unless it failed to parse.
	compare := v1.kind != rvNull && !(r.LastValue != "" && t2) && (v2.kind != rvNull || r.LastValue != "")
	if !compare {
		if transient {
			tr.Note = "couldn't read"
		} else {
			tr.Note = "value missing"
		}
		return false, transient, tr
	}
	ok := ruleAction(v1, v2, r.Action)
	tr.Result = ok
	return ok, transient, tr
}

func customValue(r ruleSpec, now time.Time) ruleValue {
	c := r.CustomValue
	switch c.Type {
	case "custom_days":
		days, err := strconv.ParseFloat(c.Value, 64)
		if err != nil {
			return ruleValue{}
		}
		if !cleanupProps[r.FirstValue] {
			return rvNumber(days * 86400)
		}
		d := time.Duration(days * 24 * float64(time.Hour))
		if r.Action == "BEFORE" {
			return rvTime(now.Add(-d))
		}
		return rvTime(now.Add(d))
	case "number":
		n, err := strconv.ParseFloat(c.Value, 64)
		if err != nil {
			return ruleValue{}
		}
		return rvNumber(n)
	case "boolean":
		switch strings.ToLower(c.Value) {
		case "true", "1":
			return rvNumber(1)
		case "false", "0":
			return rvNumber(0)
		}
		return ruleValue{}
	case "date":
		if t, err := time.Parse("2006-01-02", c.Value); err == nil {
			return rvTime(t)
		}
		if t, err := time.Parse(time.RFC3339, c.Value); err == nil {
			return rvTime(t)
		}
		return ruleValue{}
	default: // text
		var l []string
		if strings.HasPrefix(strings.TrimSpace(c.Value), "[") && json.Unmarshal([]byte(c.Value), &l) == nil {
			return rvList_(l)
		}
		return rvString(c.Value)
	}
}

func ruleText(r ruleSpec, v1, v2 *ruleValue) string {
	var b strings.Builder
	b.WriteString(r.FirstValue)
	if v1 != nil {
		b.WriteString(" " + v1.String())
	}
	b.WriteString(" " + strings.ToLower(r.Action) + " ")
	if r.LastValue != "" {
		b.WriteString(r.LastValue)
		if v2 != nil {
			b.WriteString(" " + v2.String())
		}
	} else if r.CustomValue != nil {
		if r.CustomValue.Type == "custom_days" {
			b.WriteString(r.CustomValue.Value + " days ago")
			if r.Action != "BEFORE" {
				b.Reset()
				b.WriteString(r.FirstValue)
				if v1 != nil {
					b.WriteString(" " + v1.String())
				}
				b.WriteString(" " + strings.ToLower(r.Action) + " " + r.CustomValue.Value + " days from now")
			}
		} else {
			b.WriteString(strconv.Quote(r.CustomValue.Value))
		}
	}
	return b.String()
}

func lowerAll(l []string) []string {
	out := make([]string, len(l))
	for i, s := range l {
		out[i] = strings.ToLower(s)
	}
	return out
}

func listHas(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// ruleAction is Maintainerr's doRuleAction for the value kinds used here.
func ruleAction(v1, v2 ruleValue, action string) bool {
	if v1.kind == rvStr {
		v1.s = strings.ToLower(v1.s)
	}
	if v2.kind == rvStr {
		v2.s = strings.ToLower(v2.s)
	}
	if v1.kind == rvList {
		v1.l = lowerAll(v1.l)
	}
	if v2.kind == rvList {
		v2.l = lowerAll(v2.l)
	}
	switch action {
	case "BIGGER":
		return v1.kind == rvNum && v2.kind == rvNum && v1.n > v2.n
	case "SMALLER":
		return v1.kind == rvNum && v2.kind == rvNum && v1.n < v2.n
	case "EQUALS":
		if v1.kind == rvList {
			v2l := v2.l
			if v2.kind != rvList {
				v2l = []string{scalarText(v2)}
			}
			if len(v1.l) != len(v2l) {
				return false
			}
			for _, x := range v1.l {
				if !listHas(v2l, x) {
					return false
				}
			}
			return true
		}
		if v1.kind == rvDate && v2.kind == rvDate {
			y1, m1, d1 := v1.t.Local().Date()
			y2, m2, d2 := v2.t.Local().Date()
			return y1 == y2 && m1 == m2 && d1 == d2
		}
		if v1.kind != v2.kind {
			return false
		}
		switch v1.kind {
		case rvStr:
			return v1.s == v2.s
		case rvNum:
			return v1.n == v2.n
		}
		return false
	case "NOT_EQUALS":
		return !ruleAction(v1, v2, "EQUALS")
	case "CONTAINS":
		if v1.kind != rvList {
			return false
		}
		if v2.kind != rvList {
			return listHas(v1.l, scalarText(v2))
		}
		for _, x := range v2.l {
			if listHas(v1.l, x) {
				return true
			}
		}
		return false
	case "NOT_CONTAINS":
		return !ruleAction(v1, v2, "CONTAINS")
	case "CONTAINS_PARTIAL":
		lines := v1.l
		if v1.kind != rvList {
			lines = []string{scalarText(v1)}
		}
		needles := v2.l
		if v2.kind != rvList {
			needles = []string{scalarText(v2)}
		} else if len(needles) == 0 {
			return false
		}
		for _, n := range needles {
			for _, line := range lines {
				if (n != "" && strings.Contains(line, n)) || line == n {
					return true
				}
			}
		}
		return false
	case "NOT_CONTAINS_PARTIAL":
		return !ruleAction(v1, v2, "CONTAINS_PARTIAL")
	case "CONTAINS_ALL":
		if v1.kind != rvList {
			return false
		}
		if v2.kind != rvList {
			return listHas(v1.l, scalarText(v2))
		}
		if len(v2.l) == 0 {
			return false
		}
		for _, x := range v2.l {
			if !listHas(v1.l, x) {
				return false
			}
		}
		return true
	case "NOT_CONTAINS_ALL":
		return !ruleAction(v1, v2, "CONTAINS_ALL")
	case "BEFORE":
		return v1.kind == rvDate && v2.kind == rvDate && !v1.t.After(v2.t)
	case "AFTER":
		return v1.kind == rvDate && v2.kind == rvDate && !v1.t.Before(v2.t)
	}
	return false
}

func scalarText(v ruleValue) string {
	switch v.kind {
	case rvStr:
		return v.s
	case rvNum:
		return strconv.FormatFloat(v.n, 'f', -1, 64)
	}
	return ""
}

// sortedNames is a stable order for user lists in the trace.
func sortedNames(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
