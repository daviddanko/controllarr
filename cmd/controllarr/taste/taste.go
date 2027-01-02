// Package taste says how likely you are to like a movie, from your own IMDb
// ratings, next to what MovieLens expects you to give it. Everything it keeps is
// in one folder; nothing happens until an IMDb export is uploaded.
package taste

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	minVotes   = 1000  // fewer: no percentage
	earlyVotes = 10000 // fewer, on a recent title: the score may still move
)

// Check is a prediction saved before you rated the title.
type Check struct {
	ID, Name   string
	Year       int
	IMDb       float64
	Taste, Raw float64 // chance that you like it: from everything, and from the IMDb score alone
	When       string
	NoTaste    bool `json:",omitempty"` // too few votes for a percentage so far
	Auto       bool `json:",omitempty"` // from the calendar: not on the waiting list

	// From criticker.com, before you rated the title.
	Criticker *int  `json:",omitempty"` // probable score, 0-100
	Pctile    *int  `json:",omitempty"`
	CritTried int64 `json:",omitempty"` // last lookup
	// From movielens.org, before you rated the title.
	Stars   *float64 `json:",omitempty"` // expected rating, 0.5-5
	MLTried int64    `json:",omitempty"`
}

// Movie is one the calendar shows.
type Movie struct {
	ID, Name string
	Year     int
}

type App struct {
	mu      sync.Mutex // never held during a download or a lookup
	dir     string
	log     logFunc
	ratings []Title
	crowd   map[string]*Crowd
	models  map[bool]*Model // with and without MovieLens, learned from ratings
	wanted  map[string]bool // in the calendar now
	tried   time.Time       // last download of the scores
	full    time.Time       // last download of everything
	crit    *Criticker
	ml      *MovieLens

	refreshing sync.Mutex
}

func (a *App) path(n string) string { return filepath.Join(a.dir, n) }

// New opens the folder. Start must be called for anything to be fetched.
func New(dir string, log func(format string, args ...any)) *App {
	a := &App{dir: dir, log: log, models: map[bool]*Model{}, wanted: map[string]bool{}}
	a.crit = newCriticker(a.path("criticker.json"), log)
	a.ml = newMovieLens(a.path("movielens-session.json"), log)
	if st, err := os.Stat(a.path("titles.tsv")); err == nil {
		a.tried = st.ModTime()
	}
	if st, err := os.Stat(a.path("titles.full")); err == nil {
		a.full = st.ModTime()
	}
	b, err := os.ReadFile(a.path("ratings.csv"))
	if err != nil {
		return a // not used so far
	}
	a.readCrowd()
	ts, err := readExport(bytes.NewReader(b))
	if err != nil {
		log("ERROR reading ratings.csv — %v", err)
		return a
	}
	a.ratings = a.sameSource(ts)
	return a
}

func (a *App) readCrowd() {
	var err error
	if a.crowd, err = readCrowd(a.path("movielens.bin")); err != nil && !os.IsNotExist(err) {
		a.log("ERROR reading movielens.bin — %v", err)
	}
}

// Start keeps IMDb's scores fresh and looks up what is missing.
func (a *App) Start() {
	for ; ; time.Sleep(time.Hour) {
		a.update()
	}
}

func (a *App) update() {
	a.mu.Lock()
	on, old, all := len(a.ratings) > 0, time.Since(a.tried) > 24*time.Hour, time.Since(a.full) > 7*24*time.Hour
	a.mu.Unlock()
	if !on {
		return
	}
	if old || all { // scores of new titles move daily; the titles themselves can wait
		if err := a.refresh(all); err != nil {
			a.log("IMDb data not updated — %v", err)
		}
	}
	a.mu.Lock()
	a.predictMissing()
	a.mu.Unlock()
	go a.fillCriticker()
	a.fillMovieLens()
}

// Rated is how many ratings it learned from; 0: not in use.
func (a *App) Rated() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.ratings)
}

// sameSource takes genres from IMDb's files, which list at most three; the
// export lists more, and the model must see both kinds of title the same way.
func (a *App) sameSource(ts []Title) []Title {
	want := map[string]bool{}
	for _, t := range ts {
		want[t.ID] = true
	}
	got, _ := lookup(a.path("titles.tsv"), want)
	out := append([]Title(nil), ts...)
	for i := range out {
		if g := got[out[i].ID]; len(g.Genres) > 0 {
			out[i].Genres = g.Genres
		}
		out[i].Crowd = a.crowd[out[i].ID]
	}
	return out
}

// refresh downloads the scores, or all of IMDb's files. The app must not be locked.
func (a *App) refresh(all bool) error {
	a.refreshing.Lock()
	defer a.refreshing.Unlock()
	a.mu.Lock()
	keep := a.rated()
	if a.tried = time.Now(); all {
		a.full = a.tried
	}
	a.mu.Unlock()
	if all {
		if _, err := buildIndex(a.path("titles.tsv"), keep); err != nil {
			return err
		}
		if err := writeFile(a.path("titles.full"), nil); err != nil { // its date is what counts
			return err
		}
		a.log("IMDb titles and scores updated")
	} else if err := updateScores(a.path("titles.tsv")); err != nil {
		return err
	} else {
		a.log("IMDb scores updated")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ratings, a.models = a.sameSource(a.ratings), map[bool]*Model{}
	return nil
}

// ── Saved predictions. These all need the app to be locked ────────────────────

func (a *App) checks() map[string]Check {
	out := map[string]Check{}
	b, _ := os.ReadFile(a.path("checks.json"))
	if len(b) > 0 {
		if err := json.Unmarshal(b, &out); err != nil {
			a.log("ERROR reading checks.json — %v", err)
		}
	}
	return out
}

func (a *App) write(all map[string]Check) {
	b, _ := json.MarshalIndent(all, "", " ")
	if err := writeFile(a.path("checks.json"), b); err != nil {
		a.log("ERROR saving a prediction — %v", err)
	}
}

func writeFile(path string, b []byte) error {
	if err := os.WriteFile(path+".new", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// save keeps the first prediction for a title; later ones would be easier.
func (a *App) save(c Check) {
	all := a.checks()
	if old, ok := all[c.ID]; ok {
		if !old.Auto && (!old.NoTaste || c.NoTaste) {
			return
		}
		if old.NoTaste && !c.NoTaste {
			old.IMDb, old.Taste, old.Raw, old.NoTaste, old.When = c.IMDb, c.Taste, c.Raw, false, c.When
		}
		old.Auto = old.Auto && c.Auto
		c = old
	}
	all[c.ID] = c
	a.write(all)
}

// remove forgets a prediction. One in the calendar comes back for its card, but
// not on the lists.
func (a *App) remove(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	all := a.checks()
	if _, ok := all[id]; ok {
		delete(all, id)
		a.write(all)
	}
}

func (a *App) rated() map[string]bool {
	m := map[string]bool{}
	for _, t := range a.ratings {
		m[t.ID] = true
	}
	return m
}

// newCheck makes the prediction for a title you have not rated.
func (a *App) newCheck(t Title) Check {
	c := Check{ID: t.ID, Name: t.Name, Year: t.Year, IMDb: t.IMDb, When: time.Now().Format("2006-01-02"), NoTaste: t.Votes < minVotes}
	if !c.NoTaste {
		c.Taste, c.Raw, _ = a.model(t.Crowd != nil).predict(t)
	}
	return c
}

// model is learned once from all ratings, and again when they change.
func (a *App) model(crowd bool) *Model {
	if a.models[crowd] == nil {
		a.models[crowd] = train(a.ratings, crowd)
	}
	return a.models[crowd]
}

// predictMissing gives a percentage to titles that had too few votes before.
func (a *App) predictMissing() {
	all, rated, want := a.checks(), a.rated(), map[string]bool{}
	for id, c := range all {
		if c.NoTaste && !rated[id] {
			want[id] = true
		}
	}
	if len(want) == 0 {
		return
	}
	got, _ := lookup(a.path("titles.tsv"), want)
	n := 0
	for id, t := range got {
		t.Crowd = a.crowd[id]
		if c := a.newCheck(t); !c.NoTaste {
			old := all[id]
			c.Auto, c.Criticker, c.Pctile, c.CritTried, c.Stars, c.MLTried = old.Auto, old.Criticker, old.Pctile, old.CritTried, old.Stars, old.MLTried
			all[id] = c
			n++
		}
	}
	if n > 0 {
		a.write(all)
	}
}

// Want predicts the calendar's movies in the background, so their cards have it.
func (a *App) Want(ms []Movie) {
	a.mu.Lock()
	if len(a.ratings) == 0 {
		a.mu.Unlock()
		return
	}
	all, rated, now, n := a.checks(), a.rated(), map[string]bool{}, 0
	for _, m := range ms {
		if !idRe.MatchString(m.ID) || rated[m.ID] {
			continue
		}
		now[m.ID] = true
		if _, ok := all[m.ID]; !ok {
			all[m.ID] = Check{ID: m.ID, Name: m.Name, Year: m.Year, When: time.Now().Format("2006-01-02"), NoTaste: true, Auto: true}
			n++
		}
	}
	a.wanted = now
	if n > 0 {
		a.write(all)
		a.predictMissing()
	}
	a.mu.Unlock()
	if n > 0 {
		go a.fillCriticker()
		go a.fillMovieLens()
	}
}

// ── Lookups at the other sites ────────────────────────────────────────────────

func (c Check) critDue() bool {
	return c.Criticker == nil && time.Since(time.Unix(c.CritTried, 0)) > lookRetry
}

func (c Check) mlDue() bool {
	return c.Stars == nil && time.Since(time.Unix(c.MLTried, 0)) > lookRetry
}

func (a *App) lookCrit(c Check) error {
	s, p, err := a.crit.lookup(c.ID)
	a.found(c.ID, err, func(c *Check) { c.Criticker, c.Pctile, c.CritTried = s, p, time.Now().Unix() })
	return err
}

func (a *App) lookML(c Check) error {
	s, err := a.ml.lookup(c.ID, c.Name)
	a.found(c.ID, err, func(c *Check) { c.Stars, c.MLTried = s, time.Now().Unix() })
	return err
}

// found stores what a lookup brought, unless you rated the title by now.
func (a *App) found(id string, err error, set func(*Check)) {
	if err != nil && err != errNoData {
		return // try again next time
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	all := a.checks()
	if c, ok := all[id]; ok && !a.rated()[id] {
		set(&c)
		all[id] = c
		a.write(all)
	}
}

func (a *App) fillCriticker() { a.fill(a.crit.session, Check.critDue, a.lookCrit) }
func (a *App) fillMovieLens() { a.fill(a.ml.session, Check.mlDue, a.lookML) }

// fill looks up the saved titles that have no score from this site yet.
func (a *App) fill(s *session, due func(Check) bool, look func(Check) error) {
	if !s.SignedIn() || !s.filling.TryLock() {
		return
	}
	defer s.filling.Unlock()
	done := map[string]bool{} // once per run, whatever came of it
	for {
		a.mu.Lock()
		rated, next := a.rated(), []Check(nil)
		for id, c := range a.checks() {
			if !rated[id] && !done[id] && due(c) && (!c.Auto || a.wanted[id]) {
				next = append(next, c)
			}
		}
		a.mu.Unlock()
		if len(next) == 0 {
			return
		}
		sort.Slice(next, func(i, j int) bool { return !next[i].Auto && next[j].Auto }) // yours first
		done[next[0].ID] = true
		if len(done) > 1 {
			time.Sleep(lookPause)
		}
		if err := look(next[0]); err == errSignedOut {
			return
		} else if err != nil && err != errNoData {
			a.log("no score for %s — %v", next[0].Name, err)
		}
	}
}

// ── What the pages show ───────────────────────────────────────────────────────

// Saved is what is known about a movie you have not rated; nil: nothing yet.
func (a *App) Saved(id string) *Check {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.ratings) == 0 || a.rated()[id] {
		return nil
	}
	c, ok := a.checks()[id]
	if !ok || c.NoTaste && c.Stars == nil && c.Criticker == nil {
		return nil
	}
	return &c
}

type Row struct {
	Check
	Mine int
}

// Site compares another site with the app, on the titles that site has.
type Site struct {
	Name                  string
	N, OK, TasteOK, RawOK int
}

func (s *Site) add(right, taste, raw bool) {
	s.N++
	if right {
		s.OK++
	}
	if taste {
		s.TasteOK++
	}
	if raw {
		s.RawOK++
	}
}

type View struct {
	Q, Error         string
	T                *Title
	Show, Early      bool
	Chance, IMDbOnly float64
	Why              []Reason
	Mine             int
	List             []Title
	Rated            int
	Done, Waiting    []Row
	TasteOK, RawOK   int
	Saved            *Check // the saved prediction for T
	Sites            []Site
	CritIn, MLIn     bool // signed in
	CritNote, MLNote string
}

var idRe = regexp.MustCompile(`\btt\d{7,}\b`)

// look fills in the answer for v.Q: a title, or the ones with that name.
func (a *App) look(v *View) error {
	if a.Rated() == 0 {
		return errors.New("upload your IMDb ratings in Settings first")
	}
	id := idRe.FindString(v.Q)
	if id == "" {
		if strings.Contains(v.Q, "://") {
			return errors.New("that link has no IMDb title in it")
		}
		list, err := search(a.path("titles.tsv"), v.Q)
		if err != nil {
			return errNotReady
		}
		if len(list) == 0 {
			return errors.New("nothing found with that name, try the IMDb link")
		}
		v.List = list
		return nil
	}
	find := func() (Title, bool, error) {
		m, err := lookup(a.path("titles.tsv"), map[string]bool{id: true})
		t, ok := m[id]
		return t, ok, err
	}
	t, ok, err := find()
	if err != nil {
		return errNotReady
	}
	a.mu.Lock()
	old := time.Since(a.full) > 12*time.Hour
	a.mu.Unlock()
	if !ok && old { // maybe new since the last download
		if err := a.refresh(true); err != nil {
			return errors.New("could not get IMDb's data, try again later")
		}
		if t, ok, err = find(); err != nil {
			return err
		}
	}
	if !ok {
		return errors.New("IMDb has no score for it yet (or it is an episode or a game)")
	}

	a.mu.Lock()
	t.Crowd = a.crowd[t.ID]
	v.T = &t
	m := (*Model)(nil)
	if a.rated()[id] { // never from the title itself
		var learn []Title
		for _, r := range a.ratings {
			if r.ID == id {
				v.Mine = r.Mine
			} else {
				learn = append(learn, r)
			}
		}
		m = train(learn, t.Crowd != nil)
	} else {
		m = a.model(t.Crowd != nil)
		a.save(a.newCheck(t))
	}
	if v.Show = t.Votes >= minVotes; v.Show {
		v.Early = t.Votes < earlyVotes && t.Year >= time.Now().Year()-1
		v.Chance, v.IMDbOnly, v.Why = m.predict(t)
		v.Why = v.Why[:min(len(v.Why), 5)]
	}
	c, ok := a.checks()[id]
	a.mu.Unlock()
	if !ok {
		return nil
	}

	if v.Mine == 0 {
		var wg sync.WaitGroup
		ask := func(in, due bool, look func(Check) error, note *string) {
			if in && due {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if err := look(c); err != nil && err != errNoData {
						*note = err.Error()
					}
				}()
			}
		}
		ask(a.crit.SignedIn(), c.critDue(), a.lookCrit, &v.CritNote)
		ask(a.ml.SignedIn(), c.mlDue(), a.lookML, &v.MLNote)
		wg.Wait()
		a.mu.Lock()
		c = a.checks()[id]
		a.mu.Unlock()
	}
	v.Saved = &c
	return nil
}

var (
	errNotReady = errors.New("IMDb's data is still being downloaded, try again in a minute or two")
	errNoFile   = errors.New("choose the CSV file first")
)

// results fills in the waiting list and how the predictions did.
func (a *App) results(v *View) {
	a.mu.Lock()
	defer a.mu.Unlock()
	v.Rated = len(a.ratings)
	v.CritIn, v.MLIn = a.crit.SignedIn(), a.ml.SignedIn()
	mine := map[string]int{}
	for _, t := range a.ratings {
		mine[t.ID] = t.Mine
	}
	crit, ml := Site{Name: "Criticker"}, Site{Name: "MovieLens"}
	for _, c := range a.checks() {
		r := Row{c, mine[c.ID]}
		if r.Mine == 0 {
			if !c.Auto {
				v.Waiting = append(v.Waiting, r)
			}
			continue
		}
		if c.NoTaste {
			continue // nothing to compare
		}
		v.Done = append(v.Done, r)
		like := r.Mine >= liked
		taste, raw := (c.Taste >= .5) == like, (c.Raw >= .5) == like
		if taste {
			v.TasteOK++
		}
		if raw {
			v.RawOK++
		}
		if c.Criticker != nil {
			crit.add(c.CritLikes() == like, taste, raw)
		}
		if c.Stars != nil {
			ml.add(c.MLLikes() == like, taste, raw)
		}
	}
	for _, x := range []Site{ml, crit} {
		if x.N > 0 {
			v.Sites = append(v.Sites, x)
		}
	}
	for _, r := range [][]Row{v.Done, v.Waiting} { // newest first
		sort.Slice(r, func(i, j int) bool { return r[i].When > r[j].When || r[i].When == r[j].When && r[i].Name < r[j].Name })
	}
}

// upload takes a new IMDb export. A bad file never replaces a good one.
func (a *App) upload(f io.Reader) error {
	b, err := io.ReadAll(io.LimitReader(f, 20<<20))
	if err != nil {
		return err
	}
	ts, err := readExport(bytes.NewReader(b))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(a.dir, 0o700); err != nil {
		return err
	}
	if err := writeFile(a.path("ratings.csv"), b); err != nil {
		return err
	}
	a.mu.Lock()
	if a.crowd == nil {
		a.readCrowd()
	}
	a.ratings, a.models = a.sameSource(ts), map[bool]*Model{}
	a.mu.Unlock()
	a.log("learned from %d ratings", len(ts))
	go a.update()
	return nil
}

// Verdict is the percentage in words; near a coin flip it is a maybe.
func (c Check) Verdict() string { return Verdict(c.Taste) }

func Verdict(f float64) string {
	switch {
	case f >= .6:
		return "Yes"
	case f >= .4:
		return "Maybe"
	}
	return "No"
}

func Percent(f float64) int { return int(f*100 + .5) }

func (c Check) Percent() int { return Percent(c.Taste) }

// CritLikes: a Criticker score of 70 is your 7.
func (c Check) CritLikes() bool { return c.Criticker != nil && *c.Criticker >= liked*10 }

// CritOutOf10 shows Criticker's score on the scale of your IMDb ratings.
func (c Check) CritOutOf10() string {
	return strconv.FormatFloat(float64(*c.Criticker)/10, 'f', -1, 64)
}

// MLLikes: 3.5 stars is your 7, MovieLens imported your ratings that way. It
// goes by the rounded number, so two that read 7.0 get the same answer.
func (c Check) MLLikes() bool { return c.Stars != nil && math.Round(*c.Stars*20) >= liked*10 }

// MLOutOf10 shows MovieLens's stars on the same scale.
func (c Check) MLOutOf10() string { return strconv.FormatFloat(*c.Stars*2, 'f', 1, 64) }
