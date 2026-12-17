package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// ── Cleanup rules ─────────────────────────────────────────────────────────────
//
// The rules are Maintainerr's own, in its export format, so a rule group
// exported there can be pasted into cleanup.yaml unchanged. Evaluation copies
// Maintainerr's rule comparator (rule.comparator.service.ts) on purpose, quirks
// included, so the same library gives the same collections:
//
//   - A rule group is a list of sections. Inside a section the conditions run
//     left to right: an OR condition adds the items it matches, an AND
//     condition drops the ones it doesn't. The section's first condition
//     carries the operator that joins the whole section to the result so far
//     (OR = union, AND = intersection), again left to right.
//   - A value that is missing (null) never matches: an OR condition doesn't
//     add the item and an AND condition drops it. NOT_EQUALS included.
//   - A value that could not be read (Seerr has no id for it, Sonarr doesn't
//     list the season) is "transient": the item is not matched, but if it is
//     already in the collection it stays there rather than being dropped.
//   - Text is compared case-insensitively.

type cleanupConfig struct {
	Collections []*cleanupCollection `yaml:"collections"`
}

type cleanupCollection struct {
	Name            string `yaml:"name"`
	Description     string `yaml:"description"`
	Library         string `yaml:"library"`         // Plex library title
	MediaType       string `yaml:"mediaType"`       // MOVIES | SEASONS
	DeleteAfterDays int    `yaml:"deleteAfterDays"` // days an item stays in the collection
	// Action once the days are up. Movies: delete (from Radarr, with files).
	// Seasons: delete (unmonitor the season, delete its files) or
	// delete-show-if-empty (the same, then remove the series from Sonarr once
	// no season has files left).
	Action string                  `yaml:"action"`
	Rules  []map[string][]ruleSpec `yaml:"rules"`

	sections [][]ruleSpec // Rules flattened in order
}

type ruleSpec struct {
	Operator    string      `yaml:"operator"` // AND | OR | "" (first rule)
	FirstValue  string      `yaml:"firstValue"`
	Action      string      `yaml:"action"`
	LastValue   string      `yaml:"lastValue"`
	CustomValue *customSpec `yaml:"customValue"`
}

type customSpec struct {
	Type  string `yaml:"type"` // text | number | boolean | custom_days | date
	Value string `yaml:"value"`
}

func (c *cleanupCollection) seasons() bool { return c.MediaType == "SEASONS" }

// Properties this evaluator can read, with whether each is a date (a
// custom_days value only turns into a date against a date property).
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

var cleanupActions = map[string]bool{
	"EQUALS": true, "NOT_EQUALS": true, "BIGGER": true, "SMALLER": true,
	"CONTAINS": true, "NOT_CONTAINS": true, "CONTAINS_PARTIAL": true, "NOT_CONTAINS_PARTIAL": true,
	"CONTAINS_ALL": true, "NOT_CONTAINS_ALL": true, "BEFORE": true, "AFTER": true,
}

func loadCleanupConfig(path string) (*cleanupConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseCleanupConfig(raw)
}

func parseCleanupConfig(raw []byte) (*cleanupConfig, error) {
	var c cleanupConfig
	if err := yaml.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	if len(c.Collections) == 0 {
		return nil, fmt.Errorf("no collections")
	}
	seen := map[string]bool{}
	for _, col := range c.Collections {
		if col.Name == "" || seen[col.Name] {
			return nil, fmt.Errorf("every collection needs a unique name (%q)", col.Name)
		}
		seen[col.Name] = true
		if col.Library == "" {
			return nil, fmt.Errorf("%s: library is missing", col.Name)
		}
		col.MediaType = strings.ToUpper(col.MediaType)
		if col.MediaType != "MOVIES" && col.MediaType != "SEASONS" {
			return nil, fmt.Errorf("%s: mediaType must be MOVIES or SEASONS", col.Name)
		}
		if col.DeleteAfterDays < 0 {
			return nil, fmt.Errorf("%s: deleteAfterDays can't be negative", col.Name)
		}
		switch col.Action {
		case "delete":
		case "delete-show-if-empty":
			if !col.seasons() {
				return nil, fmt.Errorf("%s: delete-show-if-empty is for SEASONS", col.Name)
			}
		default:
			return nil, fmt.Errorf("%s: action must be delete or delete-show-if-empty", col.Name)
		}
		for i, sec := range col.Rules {
			if len(sec) != 1 {
				return nil, fmt.Errorf("%s: rule section %d should be one numbered list", col.Name, i)
			}
			for _, rules := range sec {
				if len(rules) == 0 {
					return nil, fmt.Errorf("%s: rule section %d is empty", col.Name, i)
				}
				for j, r := range rules {
					if _, ok := cleanupProps[r.FirstValue]; !ok {
						return nil, fmt.Errorf("%s: section %d rule %d: unsupported value %q", col.Name, i, j, r.FirstValue)
					}
					if !cleanupActions[r.Action] {
						return nil, fmt.Errorf("%s: section %d rule %d: unsupported action %q", col.Name, i, j, r.Action)
					}
					if r.LastValue != "" {
						if _, ok := cleanupProps[r.LastValue]; !ok {
							return nil, fmt.Errorf("%s: section %d rule %d: unsupported value %q", col.Name, i, j, r.LastValue)
						}
					} else if r.CustomValue == nil {
						return nil, fmt.Errorf("%s: section %d rule %d: needs lastValue or customValue", col.Name, i, j)
					}
					if (i > 0 || j > 0) && r.Operator != "AND" && r.Operator != "OR" {
						return nil, fmt.Errorf("%s: section %d rule %d: operator must be AND or OR", col.Name, i, j)
					}
				}
				col.sections = append(col.sections, rules)
			}
		}
		if len(col.sections) == 0 {
			return nil, fmt.Errorf("%s: no rules", col.Name)
		}
	}
	return &c, nil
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
	Op     string // OR | AND (joins the section to the result so far)
	Result bool
	Rules  []ruleTrace
}

type evalResult struct {
	Match     bool
	Transient bool // a value couldn't be read: keep the item if it is already in
	Sections  []sectionTrace
}

func evalCollection(col *cleanupCollection, f *itemFacts, now time.Time) evalResult {
	var res evalResult
	result := false
	for si, rules := range col.sections {
		sec := sectionTrace{Op: "OR"}
		if si > 0 && rules[0].Operator == "AND" {
			sec.Op = "AND"
		}
		in := false
		for ri, r := range rules {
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
