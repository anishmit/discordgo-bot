package poker

import (
	"cmp"
	"math"
	"slices"
)

// flopSamples is how many ways the board can finish that the end of the betting on the flop is valued over; the
// turn counts every river card. iterations is how many rounds of CFR+ each betting round after the flop is worked
// out with, by the number of shared cards.
const flopSamples = 30

var iterations = [...]int{3: 100, 4: 100, 5: 200}

// A streetPlay is a betting round after the flop: how it began and the moves made in it so far.
type streetPlay struct {
	start bettingState
	moves []Move
}

// postflopStreets walks the hand's moves, in chips, and lists the rounds after the flop that have begun.
func (h *hardHand) postflopStreets() []streetPlay {
	stack := float64(min(h.Start[0], h.Start[1]))
	var put, bets [2]float64
	bets[0], bets[1] = float64(h.Small), float64(h.Big)
	street := Preflop
	var plays []streetPlay
	begin := func() {
		for p := range put {
			put[p] += bets[p]
			bets[p] = 0
		}
		plays = append(plays, streetPlay{start: bettingState{
			behind: [2]float64{stack - put[0], stack - put[1]},
			pot:    put[0] + put[1],
			actor:  1,
			put:    put,
		}})
	}
	for _, m := range h.Moves {
		for street < m.Street {
			street++
			begin()
		}
		p := h.position(m.Seat)
		switch m.Action {
		case Call:
			bets[p] += float64(m.Amount)
		case Bet, Raise:
			bets[p] = float64(m.Amount)
		}
		if street > Preflop {
			plays[len(plays)-1].moves = append(plays[len(plays)-1].moves, m)
		}
	}
	for int(street) < len(h.Board)-2 {
		street++
		begin()
	}
	return plays
}

// solvedPostflop picks the hard bot's move after the flop. It narrows both ranges through the betting before the
// flop, then works out each betting round since from where it began, narrowing the ranges by the moves made in it,
// and plays its hand by the solution to the round from where it stands.
func (b *bot) solvedPostflop() (Action, int) {
	h := newHardHand(b)
	if h.stack < 2 {
		return b.shortest()
	}
	h.replayPreflop()
	stack := float64(min(b.Start[0], b.Start[1]))
	plays := h.postflopStreets()
	read := postflopReadOf(b.Past, 1-b.Seat)
	var space *comboSpace
	var ranges [2][]float64
	for i, play := range plays {
		board := b.Board[:3+i]
		next := newComboSpace(board)
		for p := range ranges {
			r := make([]float64, len(next.cards))
			for x, c := range next.cards {
				if space == nil {
					r[x] = h.ranges[p][kindOf(c)]
				} else {
					r[x] = ranges[p][space.at[c[0]][c[1]]]
				}
			}
			ranges[p] = r
		}
		space = next
		river := len(board) == 5
		state := play.start
		var sol *solution
		node := 0
		strong := space.strengths(space.runouts(flopSamples), ranges[h.us])
		for _, m := range play.moves {
			p := h.position(m.Seat)
			if sol == nil {
				sol, node = h.solveStreet(space, stack, state, ranges, river, read), 0
			}
			a, ok := h.match(&sol.nodes[node], m)
			if !ok {
				extra := state
				extra.extra = float64(m.Amount)
				sol, node = h.solveStreet(space, stack, extra, ranges, river, read), 0
				a, _ = h.match(&sol.nodes[0], m)
			}
			likely := sol.likely(space, node, a)
			r := ranges[p]
			for x := range r {
				if p == h.us {
					r[x] *= likely[x]
				} else {
					r[x] *= 0.5*likely[x] + 0.5*read.likely(m.Action, strong[x]) + 0.01
				}
			}
			node = sol.nodes[node].next[a]
			state = h.advance(state, m)
		}
		if i < len(plays)-1 {
			continue
		}
		if sol == nil || node != 0 {
			sol = h.solveStreet(space, stack, state, ranges, river, read)
		}
		return h.pickCombo(sol)
	}
	return b.checkOrCall()
}

// solveStreet works out a betting round after the flop from state for the ranges given, leaving out the hands
// neither player is likely to hold. The other player's answers to bets are pulled toward how often they've folded
// to bets so far, folding their weakest hands.
func (h *hardHand) solveStreet(space *comboSpace, stack float64, state bettingState, ranges [2][]float64, river bool, read postflopRead) *solution {
	most := [2]float64{}
	for p := range ranges {
		for _, w := range ranges[p] {
			most[p] = max(most[p], w)
		}
	}
	mine := space.at[h.Hole[0]][h.Hole[1]]
	var keep []int32
	for x := range space.cards {
		if ranges[0][x] > 1e-3*most[0] || ranges[1][x] > 1e-3*most[1] || int32(x) == mine {
			keep = append(keep, int32(x))
		}
	}
	sub := space.subset(keep)
	var subRanges [2][]float64
	for p := range ranges {
		subRanges[p] = make([]float64, len(keep))
		for y, x := range keep {
			subRanges[p][y] = ranges[p][x]
		}
	}
	key := newKeyer().floats(stack, float64(h.us), float64(read.faced), float64(read.folded)).state(state).floats(subRanges[0]...).floats(subRanges[1]...)
	for _, c := range sub.cards {
		key.floats(float64(c[0])*52 + float64(c[1]))
	}
	for _, c := range space.board {
		key.floats(float64(c))
	}
	return solved(key.sum(), func() *solution {
		nodes := postflopTree(state, river)
		outs := sub.runouts(flopSamples)
		c := newCFR(nodes, len(sub.cards), postflopEval(sub, outs, stack), subRanges)
		if pull := min(float64(read.faced)/float64(read.faced+10), maxPull); pull > 0 {
			rank := sub.ranks(sub.strengths(outs, subRanges[h.us]), subRanges[h.them])
			fold := read.foldRate()
			for i := range nodes {
				n := &nodes[i]
				if n.kind != choice || n.actor != h.them || n.state.bets[h.us] <= n.state.bets[h.them] {
					continue
				}
				bias := make([]float64, len(n.moves)*len(sub.cards))
				for x, q := range rank {
					folds := 1 / (1 + math.Exp((q-fold)/0.05))
					raises := 0.25 * q * q
					sum := 0.0
					for a, m := range n.moves {
						w := (1 - folds) * raises
						switch m.action {
						case Fold:
							w = folds
						case Call:
							w = (1 - folds) * (1 - raises)
						}
						bias[a*len(rank)+x] = w
						sum += w
					}
					for a := range n.moves {
						bias[a*len(rank)+x] /= sum
					}
				}
				c.bias[i], c.pull[i] = bias, pull
			}
		}
		c.run(iterations[len(space.board)])
		sol := solutionOf(c)
		sol.space = sub
		return sol
	})
}

// likely is how often each hand of full makes move a at node i. Hands the solution left out make every move alike.
func (s *solution) likely(full *comboSpace, i, a int) []float64 {
	out := make([]float64, len(full.cards))
	k := float64(len(s.nodes[i].moves))
	for x, c := range full.cards {
		if y := s.space.at[c[0]][c[1]]; y >= 0 {
			out[x] = s.avg[i][a*s.hands+int(y)]
		} else {
			out[x] = 1 / k
		}
	}
	return out
}

// match finds the move in node n that m is, false when m is a bet or raise of a size the tree doesn't have.
func (h *hardHand) match(n *tnode, m Move) (int, bool) {
	for a, t := range n.moves {
		switch {
		case m.Action == Fold && t.action == Fold, (m.Action == Check || m.Action == Call) && (t.action == Check || t.action == Call):
			return a, true
		}
	}
	to := min(float64(m.Amount), n.most())
	best, gap := -1, math.Inf(1)
	for a, t := range n.moves {
		if t.action == Bet || t.action == Raise {
			if d := math.Abs(t.to - to); d < gap {
				best, gap = a, d
			}
		}
	}
	if best < 0 {
		return 0, false
	}
	return best, gap <= max(0.05*n.state.pot, float64(h.Big)/2)
}

// pickCombo plays the bot's hand by the solution at the root of sol.
func (h *hardHand) pickCombo(sol *solution) (Action, int) {
	n := &sol.nodes[0]
	x := int(sol.space.at[h.Hole[0]][h.Hole[1]])
	avg, hands := sol.avg[0], sol.hands
	roll := h.rng.Float64()
	for a, m := range n.moves {
		roll -= avg[a*hands+x]
		if roll < 0 || a == len(n.moves)-1 {
			return h.playChips(m, n.most())
		}
	}
	return h.checkOrCall()
}

// playChips turns a move of a tree in chips into the game's.
func (h *hardHand) playChips(m tmove, most float64) (Action, int) {
	switch m.action {
	case Fold:
		if h.Call == 0 {
			return Check, 0
		}
		return Fold, 0
	case Check, Call:
		return h.checkOrCall()
	}
	if m.to >= most-0.5 {
		return h.allIn()
	}
	return h.raise(int(math.Round(m.to)))
}

// A postflopRead is how a player has played after the flop in the match so far: how often they folded when facing
// a bet or raise, and how many of their moves were bets or raises.
type postflopRead struct {
	faced, folded, acts, aggressive int
}

func postflopReadOf(past []Seen, seat int) postflopRead {
	var r postflopRead
	for _, h := range past {
		bet, street := false, Preflop
		for _, m := range h.Moves {
			if m.Street != street {
				bet, street = false, m.Street
			}
			if m.Street == Preflop {
				continue
			}
			aggressive := m.Action == Bet || m.Action == Raise
			if m.Seat != seat {
				bet = aggressive
				continue
			}
			r.acts++
			if aggressive {
				r.aggressive++
			}
			if bet {
				r.faced++
				if m.Action == Fold {
					r.folded++
				}
			}
			bet = false
		}
	}
	return r
}

// foldRate and aggression are how often the player folds to a bet and bets or raises, counting four moves of an
// ordinary player's before their own.
func (r postflopRead) foldRate() float64 {
	return (float64(r.folded) + 0.45*4) / (float64(r.faced) + 4)
}

func (r postflopRead) aggression() float64 {
	return (float64(r.aggressive) + 0.3*4) / (float64(r.acts) + 4)
}

// likely is how likely a player who plays like r is to make a move with a hand that wins strength of the pot
// against the other player's range. Bets and raises lean to strong hands, with more bluffs from aggressive
// players; calls lean away from weak hands, less so from players who rarely fold; checks lean away from the
// strongest hands, and folds to the weakest.
func (r postflopRead) likely(action Action, strength float64) float64 {
	switch action {
	case Bet, Raise:
		loose := min(max((r.aggression()-0.3)/0.4, 0), 0.75)
		return loose + (1-loose)*(0.15+0.85*strength*strength)
	case Call:
		return 1 - 0.7*min(r.foldRate()/0.45, 1)*(1-min(1, strength/0.6))
	case Check:
		return 1 - 0.5*strength*strength
	}
	return (1 - strength) * (1 - strength)
}

// strengths is each hand's share of the pot against opp's weights over the runouts.
func (s *comboSpace) strengths(outs []runout, opp []float64) []float64 {
	share, seen := make([]float64, len(s.cards)), make([]float64, len(s.cards))
	for _, r := range outs {
		s.showdownShares(r, opp, share, seen)
	}
	for x := range share {
		if seen[x] > 0 {
			share[x] /= seen[x]
		} else {
			share[x] = 0.5
		}
	}
	return share
}

// ranks places each hand among a range's weights by strength: 0 below all of it, 1 above.
func (s *comboSpace) ranks(strength, weights []float64) []float64 {
	order := make([]int, len(strength))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int { return cmp.Compare(strength[a], strength[b]) })
	total := 0.0
	for _, w := range weights {
		total += w
	}
	rank := make([]float64, len(strength))
	below := 0.0
	for _, x := range order {
		rank[x] = (below + weights[x]/2) / max(total, 1e-12)
		below += weights[x]
	}
	return rank
}
