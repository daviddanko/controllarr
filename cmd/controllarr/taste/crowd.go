package taste

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
)

// Crowd is where MovieLens places a movie: how 200,000 people rate it, and
// numbers that are close together for movies the same people like. It comes
// from an optional movielens.bin in the data folder, made from MovieLens's public
// data (movies up to October 2023, almost no shows; not ours to ship).
type Crowd struct {
	mean, count float64
	f           []float64
}

const crowdDims = 96

func readCrowd(path string) (map[string]*Crowd, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	const size = 4 * (3 + crowdDims)
	if len(b) == 0 || len(b)%size != 0 {
		return nil, fmt.Errorf("%s: wrong size", path)
	}
	out := make(map[string]*Crowd, len(b)/size)
	for ; len(b) > 0; b = b[size:] {
		f := func(i int) float64 { return float64(math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))) }
		c := &Crowd{mean: f(1), count: f(2), f: make([]float64, crowdDims)}
		for i := range c.f {
			c.f[i] = f(3 + i)
		}
		out[fmt.Sprintf("tt%07d", binary.LittleEndian.Uint32(b))] = c
	}
	return out, nil
}

// fitCrowd learns from the movies' places how far above or below your usual
// score you go. It returns the weights, and for each movie what the others
// alone say about it (leave-one-out), which the main model learns from.
func fitCrowd(X [][]float64, y []float64) (w, loo []float64) {
	p := crowdDims
	best := math.Inf(1)
	for _, l2 := range []float64{.03, .1, .3, 1, 3, 10} {
		A := make([][]float64, p) // [X'X + l2 | X'y | I], solved for the weights and the inverse
		for a := range A {
			A[a] = make([]float64, 2*p+1)
			A[a][a], A[a][p+1+a] = l2, 1
		}
		for i, x := range X {
			for a, v := range x {
				for b, u := range x {
					A[a][b] += v * u
				}
				A[a][p] += v * y[i]
			}
		}
		for c := 0; c < p; c++ { // symmetric and positive: no pivoting needed
			d := A[c][c]
			for k := c; k <= 2*p; k++ {
				A[c][k] /= d
			}
			for r := 0; r < p; r++ {
				if f := A[r][c]; r != c && f != 0 {
					for k := c; k <= 2*p; k++ {
						A[r][k] -= f * A[c][k]
					}
				}
			}
		}
		ws, ls, sum := make([]float64, p), make([]float64, len(X)), 0.0
		for a := range ws {
			ws[a] = A[a][p]
		}
		for i, x := range X {
			fit, h := 0.0, 0.0
			for a, v := range x {
				fit += ws[a] * v
				t := 0.0
				for b, u := range x {
					t += A[a][p+1+b] * u
				}
				h += v * t
			}
			e := (y[i] - fit) / (1 - h)
			ls[i], sum = y[i]-e, sum+e*e
		}
		if sum < best {
			best, w, loo = sum, ws, ls
		}
	}
	return w, loo
}
