package taste

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
)

// Title is one movie or show: what the model looks at, plus your score if you
// rated it.
type Title struct {
	ID, Name, Type    string
	IMDb              float64
	Votes, Year, Mins int
	Genres, Directors []string
	Mine              int
	Rated, Released   string
	Poster            string // its address at TMDB
	Crowd             *Crowd // nil when MovieLens does not have it
}

func split(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// readExport reads IMDb's ratings export, oldest rating first.
func readExport(r io.Reader) ([]Title, error) {
	rows, err := csv.NewReader(r).ReadAll()
	if err != nil {
		return nil, err
	}
	if len(rows) < 2 {
		return nil, errors.New("the file is empty")
	}
	col := map[string]int{}
	for i, h := range rows[0] {
		col[strings.TrimPrefix(h, "\ufeff")] = i
	}
	for _, h := range []string{"Const", "Your Rating", "Date Rated", "Title", "Title Type", "IMDb Rating", "Runtime (mins)", "Year", "Genres", "Num Votes", "Release Date", "Directors"} {
		if _, ok := col[h]; !ok {
			return nil, fmt.Errorf("this is not an IMDb ratings export: no %q column", h)
		}
	}
	var out []Title
	for _, row := range rows[1:] {
		get := func(h string) string { return row[col[h]] }
		num := func(h string) int { n, _ := strconv.Atoi(get(h)); return n }
		t := Title{ID: get("Const"), Name: get("Title"), Type: get("Title Type"), Votes: num("Num Votes"), Year: num("Year"), Mins: num("Runtime (mins)"),
			Genres: split(get("Genres")), Directors: split(get("Directors")), Mine: num("Your Rating"), Rated: get("Date Rated"), Released: get("Release Date")}
		t.IMDb, _ = strconv.ParseFloat(get("IMDb Rating"), 64)
		if t.Mine < 1 || t.Mine > 10 || t.IMDb == 0 {
			continue // no score to learn from
		}
		out = append(out, t)
	}
	if len(out) < 50 {
		return nil, fmt.Errorf("only %d usable ratings, at least 50 are needed", len(out))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Rated < out[j].Rated })
	return out, nil
}

const liked = 7 // "you'll like it" means you would give it this or more

// Model is a logistic regression on a title's details.
type Model struct {
	genres, types    []string
	mean, sd, w      []float64
	bias             float64
	slope, intercept float64            // your usual score for an IMDb score
	dirSum           map[string]float64 // how far above or below that you rate a director
	dirN             map[string]int
	imdbW, imdbB     float64   // the IMDb score on its own, for comparison
	crowdW           []float64 // nil: a model without MovieLens
}

func (m *Model) usual(imdb float64) float64 { return m.intercept + m.slope*imdb }

// features of t; own is true when t is one of the titles learned from, so its
// own score is left out of its director's average.
func (m *Model) features(t Title, own bool) []float64 {
	mins, noMins := float64(t.Mins), 0.0
	if t.Mins == 0 {
		mins, noMins = 100, 1
	}
	x := []float64{t.IMDb, math.Log10(float64(t.Votes) + 1), float64(t.Year), mins, noMins, float64(len(t.Genres))}
	for _, g := range m.genres {
		x = append(x, has(t.Genres, g))
	}
	for _, k := range m.types {
		x = append(x, has([]string{kind(t.Type)}, k))
	}
	sum, n := 0.0, 0
	for _, d := range t.Directors {
		sum, n = sum+m.dirSum[d], n+m.dirN[d]
		if own {
			sum, n = sum-(float64(t.Mine)-m.usual(t.IMDb)), n-1
		}
	}
	x = append(x, sum/float64(n+2), math.Min(float64(n), 10))
	if m.crowdW == nil {
		return x
	}
	if t.Crowd == nil {
		return append(x, 0, 0, 0, 0)
	}
	like := 0.0
	for i, v := range t.Crowd.f {
		like += v * m.crowdW[i]
	}
	return append(x, like, t.Crowd.mean, t.Crowd.count, 1)
}

func has(list []string, s string) float64 {
	for _, v := range list {
		if v == s {
			return 1
		}
	}
	return 0
}

// train learns from ts; crowd: with MovieLens.
func train(ts []Title, crowd bool) *Model {
	m := &Model{dirSum: map[string]float64{}, dirN: map[string]int{}}
	gs, ks := map[string]bool{}, map[string]bool{}
	var sx, sy, sxx, sxy float64
	n := float64(len(ts))
	for _, t := range ts {
		for _, g := range t.Genres {
			gs[g] = true
		}
		ks[kind(t.Type)] = true
		y := float64(t.Mine)
		sx, sy, sxx, sxy = sx+t.IMDb, sy+y, sxx+t.IMDb*t.IMDb, sxy+t.IMDb*y
	}
	m.genres, m.types = keys(gs), keys(ks)
	if d := n*sxx - sx*sx; d > 1e-9 {
		m.slope = (n*sxy - sx*sy) / d
	}
	m.intercept = (sy - m.slope*sx) / n
	for _, t := range ts {
		for _, d := range t.Directors {
			m.dirSum[d] += float64(t.Mine) - m.usual(t.IMDb)
			m.dirN[d]++
		}
	}
	var loo map[string]float64
	if crowd {
		var F [][]float64
		var above []float64
		var ids []string
		for _, t := range ts {
			if t.Crowd != nil {
				F, above, ids = append(F, t.Crowd.f), append(above, float64(t.Mine)-m.usual(t.IMDb)), append(ids, t.ID)
			}
		}
		if len(F) >= 100 {
			var l []float64
			m.crowdW, l = fitCrowd(F, above)
			loo = map[string]float64{}
			for i, id := range ids {
				loo[id] = l[i]
			}
		}
	}
	X, one, y := make([][]float64, len(ts)), make([][]float64, len(ts)), make([]float64, len(ts))
	for i, t := range ts {
		X[i], one[i] = m.features(t, true), []float64{t.IMDb}
		if v, ok := loo[t.ID]; ok {
			X[i][len(X[i])-4] = v // not helped by its own score
		}
		if t.Mine >= liked {
			y[i] = 1
		}
	}
	p := len(X[0])
	m.mean, m.sd = make([]float64, p), make([]float64, p)
	for j := 0; j < p; j++ {
		for i := range X {
			m.mean[j] += X[i][j] / n
		}
		for i := range X {
			m.sd[j] += (X[i][j] - m.mean[j]) * (X[i][j] - m.mean[j]) / n
		}
		m.sd[j] = math.Sqrt(m.sd[j]) + 1e-9
	}
	for i := range X {
		X[i] = m.scale(X[i])
	}
	m.w, m.bias = logistic(X, y, 50) // strong pull to zero: few ratings per genre
	w, b := logistic(one, y, .01)
	m.imdbW, m.imdbB = w[0], b
	return m
}

func keys(s map[string]bool) []string {
	var out []string
	for k := range s {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (m *Model) scale(x []float64) []float64 {
	out := make([]float64, len(x))
	for j := range x {
		out[j] = (x[j] - m.mean[j]) / m.sd[j]
	}
	return out
}

func sigmoid(z float64) float64 { return 1 / (1 + math.Exp(-z)) }

// logistic fits by Newton's method; l2 is not applied to the bias.
func logistic(X [][]float64, y []float64, l2 float64) ([]float64, float64) {
	p := len(X[0])
	w := make([]float64, p+1) // the last one is the bias
	row := make([]float64, p+1)
	for it := 0; it < 50; it++ {
		A := make([][]float64, p+1) // Hessian, with the gradient as the last column
		for a := range A {
			A[a] = make([]float64, p+2)
			if a < p {
				A[a][a], A[a][p+1] = l2, -l2*w[a]
			}
		}
		for i := range X {
			copy(row, X[i])
			row[p] = 1
			z := 0.0
			for a, v := range row {
				z += w[a] * v
			}
			q := sigmoid(z)
			h := q*(1-q) + 1e-9
			for a, v := range row {
				if v == 0 {
					continue
				}
				for b := 0; b <= p; b++ {
					A[a][b] += h * v * row[b]
				}
				A[a][p+1] += v * (y[i] - q)
			}
		}
		step := solve(A)
		big := 0.0
		for a := range w {
			w[a] += step[a]
			big = math.Max(big, math.Abs(step[a]))
		}
		if big < 1e-8 {
			break
		}
	}
	return w[:p], w[p]
}

// solve does Gaussian elimination on an n by n+1 system.
func solve(A [][]float64) []float64 {
	n := len(A)
	for c := 0; c < n; c++ {
		best := c
		for r := c + 1; r < n; r++ {
			if math.Abs(A[r][c]) > math.Abs(A[best][c]) {
				best = r
			}
		}
		A[c], A[best] = A[best], A[c]
		for r := c + 1; r < n; r++ {
			f := A[r][c] / A[c][c]
			for k := c; k <= n; k++ {
				A[r][k] -= f * A[c][k]
			}
		}
	}
	x := make([]float64, n)
	for r := n - 1; r >= 0; r-- {
		x[r] = A[r][n]
		for k := r + 1; k < n; k++ {
			x[r] -= A[r][k] * x[k]
		}
		x[r] /= A[r][r]
	}
	return x
}

// Reason is something about the title that moved the percentage.
type Reason struct {
	What string
	Up   bool
	size float64
}

// kind is the type as the model sees it: a show counts like a movie. Telling
// them apart made no better predictions, and held good shows back.
func kind(typ string) string {
	if typ == "TV Series" || typ == "TV Mini Series" {
		return "Movie"
	}
	return typ
}

func (m *Model) predict(t Title) (chance, imdbOnly float64, why []Reason) {
	x := m.features(t, false)
	s := m.scale(x)
	z := m.bias
	for j := range s {
		z += m.w[j] * s[j]
	}
	g, k := 6, 6+len(m.genres)
	d := k + len(m.types) // what type it is counts, but is no reason to show
	add := func(what string, c float64) {
		if math.Abs(c) >= .08 {
			why = append(why, Reason{what, c > 0, math.Abs(c)})
		}
	}
	add(fmt.Sprintf("IMDb score %.1f", t.IMDb), m.w[0]*s[0])
	add("number of votes", m.w[1]*s[1])
	add("year", m.w[2]*s[2])
	add("length", m.w[3]*s[3]+m.w[4]*s[4])
	for j := range x {
		if j >= g && j < k && x[j] == 1 {
			add(m.genres[j-g], m.w[j]*s[j])
		}
	}
	if x[d+1] > 0 {
		add("director "+strings.Join(t.Directors, ", "), m.w[d]*s[d]+m.w[d+1]*s[d+1])
	}
	if m.crowdW != nil && t.Crowd != nil {
		add("people with your taste", m.w[d+2]*s[d+2])
		add("MovieLens score", m.w[d+3]*s[d+3]+m.w[d+4]*s[d+4]+m.w[d+5]*s[d+5])
	}
	sort.Slice(why, func(i, j int) bool { return why[i].size > why[j].size })
	return sigmoid(z), sigmoid(m.imdbW*t.IMDb + m.imdbB), why
}
