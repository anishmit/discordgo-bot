package poker

import (
	_ "embed"
	"math"
	"sync"
)

// preflop_play.bin holds the solution to the betting before the flop at every depth in playDepths: for each depth,
// every node of preflopTree in the order it's built, and at each node how often each kind of starting hand makes
// each move, a byte per kind per move. TestWritePreflopPlay works it out and writes it.
//
//go:embed preflop_play.bin
var preflopPlayData []byte

// playDepths are the effective stacks, in big blinds, the preflop solution covers.
var playDepths = [...]float64{2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 18, 20, 22, 25, 28, 32, 36, 40, 45, 50, 60, 70, 85, 100, 125, 150, 175, 200}

// playIterations is how many rounds of CFR the written solution took.
const playIterations = 3000

// preflopSizes are the raises the solution considers, in big blinds: the button opens to 2, or 2.5 from 30 big
// blinds, the big blind raises a limp to 4, a raise can be raised to three times its size, and that re-raised to
// 2.3 times, with all in after that. A raise that would put in 40% of the stack or more goes all in instead. Going
// all in is left out where it risks far more than the pot, as nobody gains by it: the button's first move from 25
// big blinds, the big blind's raise of a limp from 20, and a raise 16 times the bet faced, or a re-raise 15 times.
func preflopSizes(stack float64) func(s bettingState, most float64) []float64 {
	return func(s bettingState, most float64) []float64 {
		bet, faced := s.bets[s.actor], s.bets[1-s.actor]
		var to, cap float64
		switch {
		case s.raises == 0 && bet < faced:
			to, cap = 2, 25
			if stack >= 30 {
				to = 2.5
			}
		case s.raises == 0:
			to, cap = 4, 20
		case s.raises == 1:
			to, cap = 3*faced, 16*faced
		case s.raises == 2:
			to, cap = 2.3*faced, 15*faced
		default:
			return []float64{most}
		}
		var sizes []float64
		if to < 0.4*stack {
			sizes = append(sizes, to)
		} else {
			cap = most
		}
		if most <= cap {
			sizes = append(sizes, most)
		}
		return sizes
	}
}

// preflopTree is the betting before the flop with stack big blinds each, in big blinds, from state s.
func preflopTree(stack float64, s bettingState) []tnode {
	b := &betting{sizes: preflopSizes(stack), end: leaf}
	b.build(s)
	return b.nodes
}

func preflopStart(stack float64) bettingState {
	return bettingState{bets: [2]float64{0.5, 1}, behind: [2]float64{stack - 0.5, stack - 1}, pot: 1.5}
}

// realized is the share of the pot a hand that wins it with chance x takes once the betting after the flop is
// played, for the button (inPosition) or the big blind. Acting last is worth c·x·(1 − x) of the pot, and strong hands
// get paid while weak ones fold, worth s·x·(1 − x)·(2x − 1). Both grow with the stack-to-pot ratio spr, since more
// betting is left to come. The two players' shares always add up to the pot.
func realized(x, spr float64, inPosition bool) float64 {
	depth := spr / (spr + 3)
	c, s := 0.25*depth, 0.5*depth
	if !inPosition {
		c = -c
	}
	return x + c*x*(1-x) + s*x*(1-x)*(2*x-1)
}

var kindPairs = sync.OnceValue(func() *[kinds][kinds]float64 {
	preflop.once.Do(loadPreflop)
	var pairs [kinds][kinds]float64
	for i := range kinds {
		for j := range kinds {
			for _, a := range preflop.combos[i] {
				for _, b := range preflop.combos[j] {
					if a[0] != b[0] && a[0] != b[1] && a[1] != b[0] && a[1] != b[1] {
						pairs[i][j]++
					}
				}
			}
		}
	}
	return &pairs
})

// preflopEval values the ends of the betting before the flop, in big blinds, for stacks of stack. What a pair of
// starting hands is worth at a node never changes, so each node's values are worked out once and kept.
func preflopEval(stack float64) func(n *tnode, p int, opp, out []float64) {
	preflop.once.Do(loadPreflop)
	pairs, eq := kindPairs(), &preflop.equity
	type key struct {
		n *tnode
		p int
	}
	kept := map[key][]float64{}
	return func(n *tnode, p int, opp, out []float64) {
		if n.kind == folded {
			win := n.pot - n.put[p]
			if n.folder == p {
				win = -n.put[p]
			}
			for i := range kinds {
				s := 0.0
				for j, o := range opp {
					s += pairs[i][j] * o
				}
				out[i] = win * s
			}
			return
		}
		values := kept[key{n, p}]
		if values == nil {
			values = make([]float64, kinds*kinds)
			spr := (stack - n.put[0]) / n.pot
			for i := range kinds {
				for j := range kinds {
					share := eq[i][j]
					if n.kind == leaf {
						share = realized(share, spr, p == 0)
					}
					values[i*kinds+j] = pairs[i][j] * (share*n.pot - n.put[p])
				}
			}
			kept[key{n, p}] = values
		}
		for i := range kinds {
			row := values[i*kinds : (i+1)*kinds]
			s := 0.0
			for j, o := range opp {
				s += row[j] * o
			}
			out[i] = s
		}
	}
}

// solvePreflop works out the solution to the betting before the flop from state s, with stack big blinds each and
// the players' ranges given by kind.
func solvePreflop(stack float64, s bettingState, ranges [2][]float64, iterations int) *cfr {
	nodes := preflopTree(stack, s)
	c := newCFR(nodes, kinds, preflopEval(stack), ranges)
	c.run(iterations)
	return c
}

var preflopPlay = sync.OnceValue(func() [][][]float64 {
	data := preflopPlayData
	play := make([][][]float64, len(playDepths))
	for d, depth := range playDepths {
		nodes := preflopTree(depth, preflopStart(depth))
		play[d] = make([][]float64, len(nodes))
		for i, n := range nodes {
			if n.kind != choice {
				continue
			}
			k := len(n.moves) * kinds
			play[d][i] = make([]float64, k)
			for j := range k {
				play[d][i][j] = float64(data[j]) / math.MaxUint8
			}
			data = data[k:]
		}
	}
	return play
})

// nearestDepths are the two depths of the solution either side of stack, and how far stack is from the first
// toward the second.
func nearestDepths(stack float64) (lo, hi int, toward float64) {
	if stack <= playDepths[0] {
		return 0, 0, 0
	}
	for d := 1; d < len(playDepths); d++ {
		if stack <= playDepths[d] {
			return d - 1, d, (stack - playDepths[d-1]) / (playDepths[d] - playDepths[d-1])
		}
	}
	last := len(playDepths) - 1
	return last, last, 0
}
