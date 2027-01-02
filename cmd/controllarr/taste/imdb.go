package taste

import (
	"bufio"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// IMDb's free data files, boiled down to one small local file (titles.tsv).
// Nothing about you is sent: the files are downloaded whole.
const (
	dataURL  = "https://datasets.imdbws.com/"
	minIndex = 50 // votes a title needs to be kept
)

var typeNames = map[string]string{"movie": "Movie", "tvSeries": "TV Series", "tvMiniSeries": "TV Mini Series", "tvMovie": "TV Movie", "tvSpecial": "TV Special",
	"short": "Short", "video": "Video", "tvEpisode": "TV Episode", "videoGame": "Video Game", "tvShort": "TV Short"}

// stalled downloads are cut off instead of hanging
type watchdog struct {
	r io.Reader
	t *time.Timer
}

func (w watchdog) Read(p []byte) (int, error) { w.t.Reset(20 * time.Second); return w.r.Read(p) }

func eachLine(name string, fn func(f []string)) error {
	var err error
	resp, err := (&http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 20 * time.Second}}).Get(dataURL + name)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s: %s", name, resp.Status)
	}
	t := time.AfterFunc(20*time.Second, func() { resp.Body.Close() })
	defer t.Stop()
	z, err := gzip.NewReader(watchdog{resp.Body, t})
	if err != nil {
		return err
	}
	sc := bufio.NewScanner(z)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for first := true; sc.Scan(); first = false {
		if !first {
			fn(strings.Split(sc.Text(), "\t"))
		}
	}
	return sc.Err()
}

func none(s string) string {
	if s == `\N` {
		return ""
	}
	return s
}

// buildIndex downloads the files and writes path. keep: ids to keep whatever
// their votes (the ones you rated).
func buildIndex(path string, keep map[string]bool) (int, error) {
	type rec struct {
		score, votes string
		dirs         []string
		line         string
	}
	recs := map[string]*rec{}
	if err := eachLine("title.ratings.tsv.gz", func(f []string) {
		if n, _ := strconv.Atoi(f[2]); n >= minIndex || keep[f[0]] {
			recs[f[0]] = &rec{score: f[1], votes: f[2]}
		}
	}); err != nil {
		return 0, err
	}
	if err := eachLine("title.basics.tsv.gz", func(f []string) {
		r := recs[f[0]]
		if r == nil || len(f) < 9 {
			return
		}
		if f[4] == "1" || !keep[f[0]] && (f[1] == "tvEpisode" || f[1] == "videoGame") || typeNames[f[1]] == "" {
			delete(recs, f[0])
			return
		}
		r.line = strings.Join([]string{f[0], typeNames[f[1]], f[2], none(f[3]), none(f[5]), none(f[7]), none(f[8])}, "\t")
	}); err != nil {
		return 0, err
	}
	names := map[string]string{}
	if err := eachLine("title.crew.tsv.gz", func(f []string) {
		if r := recs[f[0]]; r != nil && r.line != "" && none(f[1]) != "" {
			if r.dirs = strings.Split(f[1], ","); len(r.dirs) > 4 {
				r.dirs = r.dirs[:4]
			}
			for i, d := range r.dirs {
				r.dirs[i] = strings.Clone(d)
				names[r.dirs[i]] = ""
			}
		}
	}); err != nil {
		return 0, err
	}
	if err := eachLine("name.basics.tsv.gz", func(f []string) {
		if _, ok := names[f[0]]; ok {
			names[f[0]] = strings.Clone(f[1])
		}
	}); err != nil {
		return 0, err
	}
	ids := make([]string, 0, len(recs))
	for id, r := range recs {
		if r.line != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) < 50000 {
		return 0, fmt.Errorf("IMDb's files look incomplete: %d titles", len(ids))
	}
	sort.Strings(ids)
	out, err := os.Create(path + ".new")
	if err != nil {
		return 0, err
	}
	w := bufio.NewWriter(out)
	for _, id := range ids {
		r := recs[id]
		var ds []string
		for _, d := range r.dirs {
			if names[d] != "" {
				ds = append(ds, strings.ReplaceAll(names[d], ",", ""))
			}
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.line, strings.Join(ds, ","), r.score, r.votes)
	}
	if err := w.Flush(); err != nil {
		return 0, err
	}
	if err := out.Close(); err != nil {
		return 0, err
	}
	return len(ids), os.Rename(path+".new", path)
}

// updateScores puts the current scores and votes in the titles already there.
// That is one small file (9 MB); buildIndex downloads all four (640 MB).
func updateScores(path string) error {
	now := map[string]string{}
	if err := eachLine("title.ratings.tsv.gz", func(f []string) {
		if n, _ := strconv.Atoi(f[2]); n >= minIndex {
			now[strings.Clone(f[0])] = f[1] + "\t" + f[2]
		}
	}); err != nil {
		return err
	}
	if len(now) < 50000 {
		return fmt.Errorf("IMDb's scores look incomplete: %d titles", len(now))
	}
	return rescore(path, now)
}

func rescore(path string, now map[string]string) error {
	out, err := os.Create(path + ".new")
	if err != nil {
		return err
	}
	defer out.Close()
	w := bufio.NewWriter(out)
	if err := scanIndex(path, func(l string) {
		f := strings.Split(l, "\t")
		if s, ok := now[f[0]]; ok && len(f) == 10 {
			l = strings.Join(f[:8], "\t") + "\t" + s
		}
		w.WriteString(l + "\n")
	}); err != nil {
		return err
	}
	if err := w.Flush(); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

func parseLine(l string) (t Title, original string) {
	f := strings.Split(l, "\t")
	if len(f) < 10 {
		return
	}
	t = Title{ID: f[0], Type: f[1], Name: f[2], Genres: split(f[6]), Directors: split(f[7])}
	t.Year, _ = strconv.Atoi(f[4])
	t.Mins, _ = strconv.Atoi(f[5])
	t.IMDb, _ = strconv.ParseFloat(f[8], 64)
	t.Votes, _ = strconv.Atoi(f[9])
	if strings.HasPrefix(t.Type, "TV S") && t.Type != "TV Special" || t.Type == "TV Mini Series" {
		t.Directors = nil // the export has none for shows either
	}
	return t, f[3]
}

func scanIndex(path string, fn func(line string)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	for sc.Scan() {
		fn(sc.Text())
	}
	return sc.Err()
}

func lookup(path string, want map[string]bool) (map[string]Title, error) {
	out := map[string]Title{}
	err := scanIndex(path, func(l string) {
		if id, _, _ := strings.Cut(l, "\t"); want[id] {
			out[id], _ = parseLine(l)
		}
	})
	return out, err
}

// search finds titles by name, the best known first. "Dune 2021" works too.
func search(path, q string) ([]Title, error) {
	q = strings.ToLower(strings.TrimSpace(q))
	year, name := 0, q
	if i := strings.LastIndexByte(q, ' '); i > 0 {
		if y, err := strconv.Atoi(strings.Trim(q[i+1:], "()")); err == nil && y > 1880 && y < 2100 {
			year, name = y, strings.TrimSpace(q[:i])
		}
	}
	type res struct {
		t    Title
		rank int
	}
	var rs []res
	err := scanIndex(path, func(l string) {
		if !strings.Contains(strings.ToLower(l), name) {
			return
		}
		t, orig := parseLine(l)
		a, b := strings.ToLower(t.Name), strings.ToLower(orig)
		r := 0
		switch {
		case year != 0 && t.Year == year && (a == name || b == name):
			r = 4
		case a == q || b == q:
			r = 3
		case year != 0 && t.Year == year && strings.Contains(a, name):
			r = 2
		case year == 0 && (strings.Contains(a, name) || strings.Contains(b, name)):
			r = 1
		default:
			return
		}
		rs = append(rs, res{t, r})
	})
	sort.Slice(rs, func(i, j int) bool {
		if rs[i].rank != rs[j].rank {
			return rs[i].rank > rs[j].rank
		}
		return rs[i].t.Votes > rs[j].t.Votes
	})
	var out []Title
	for _, r := range rs[:min(len(rs), 8)] {
		out = append(out, r.t)
	}
	return out, err
}
