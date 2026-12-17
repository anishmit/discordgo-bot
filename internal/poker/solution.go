package poker

import (
	"encoding/binary"
	"hash"
	"hash/fnv"
	"math"
	"sync"
)

// A solution is how often each hand makes each move at every choice node of a tree.
type solution struct {
	nodes []tnode
	hands int
	avg   [][]float64
	// space is the hands a solution after the flop covers.
	space *comboSpace
}

func solutionOf(c *cfr) *solution {
	s := &solution{nodes: c.nodes, hands: c.hands, avg: make([][]float64, len(c.nodes))}
	for i, n := range c.nodes {
		if n.kind == choice {
			s.avg[i] = c.average(i)
		}
	}
	return s
}

// at is how often each hand makes move a at node i.
func (s *solution) at(i, a int) []float64 {
	return s.avg[i][a*s.hands:][:s.hands]
}

// solutions keeps the latest solutions, so the moves of one hand aren't worked out again at every decision.
var solutions = struct {
	sync.Mutex
	order []uint64
	byKey map[uint64]*solution
}{byKey: map[uint64]*solution{}}

const keptSolutions = 24

// solved finds the solution for key, working it out with work if it isn't kept.
func solved(key uint64, work func() *solution) *solution {
	solutions.Lock()
	s := solutions.byKey[key]
	solutions.Unlock()
	if s != nil {
		return s
	}
	s = work()
	solutions.Lock()
	defer solutions.Unlock()
	if solutions.byKey[key] == nil {
		solutions.byKey[key] = s
		solutions.order = append(solutions.order, key)
		if len(solutions.order) > keptSolutions {
			delete(solutions.byKey, solutions.order[0])
			solutions.order = solutions.order[1:]
		}
	}
	return s
}

// A keyer hashes everything a solution depends on.
type keyer struct{ h hash.Hash64 }

func newKeyer() *keyer { return &keyer{fnv.New64a()} }

func (k *keyer) floats(xs ...float64) *keyer {
	var b [8]byte
	for _, x := range xs {
		binary.LittleEndian.PutUint64(b[:], math.Float64bits(x))
		k.h.Write(b[:])
	}
	return k
}

func (k *keyer) state(s bettingState) *keyer {
	acted := 0.0
	if s.acted {
		acted = 1
	}
	return k.floats(s.bets[0], s.bets[1], s.behind[0], s.behind[1], s.pot, float64(s.actor), float64(s.raises), acted, s.put[0], s.put[1], s.extra)
}

func (k *keyer) sum() uint64 { return k.h.Sum64() }
