package poker

import (
	"cmp"
	"math"
	"slices"
)

// flopRivers is how many river cards each turn card is dealt with when the end of the betting on the flop is valued.
// iterations is how many rounds of CFR each betting round after the flop is worked out with, by the number of
// shared cards.
const flopRivers = 1

var iterations = [...]int{3: 50, 4: 70, 5: 160}

// readingShare is the share of iterations a round is worked out with when it's only to read the other player's
// moves, which needs only rough answers.
const readingShare = 0.4

// A streetPlay is a betting round after the flop: how it began and the moves made in it so far.
type streetPlay struct {
	start bettingState
	moves []Move
}

// postflopStreets walks the hand's moves, in chips, and lists the rounds after the flop that have begun.
func (h *botHand) postflopStreets() []streetPlay {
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

// solvedPostflop picks the bot's move after the flop. It narrows both ranges through the betting before the
// flop, then works out each betting round since from where it began, narrowing the ranges by the moves made in it,
// and plays its hand by the solution to the round from where it stands.
func (b *bot) solvedPostflop() (Action, int) {
	h := newBotHand(b)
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
		state := play.start
		var sol *solution
		node := 0
		// rank places each hand among every hand, by how it does against the bot's range: people bet, call and fold
		// by how good their hand is, not by how good it is for the hands they could hold.
		rank := space.ranks(space.strengths(space.runouts(flopRivers), ranges[h.us]), nil)
		cards := len(board)
		reading := int(math.Ceil(readingShare * float64(iterations[cards])))
		for _, m := range play.moves {
			p := h.position(m.Seat)
			switch {
			case p == h.us && (sol == nil || node != 0):
				// The bot made this move from the solution where it stood, which is still kept.
				sol, node = h.solveStreet(space, stack, state, ranges, read, rank, iterations[cards]), 0
			case sol == nil:
				sol, node = h.solveStreet(space, stack, state, ranges, read, rank, reading), 0
			}
			a, ok := h.match(&sol.nodes[node], m)
			if !ok {
				extra := state
				extra.extra = float64(m.Amount)
				sol, node = h.solveStreet(space, stack, extra, ranges, read, rank, reading), 0
				a, _ = h.match(&sol.nodes[0], m)
			}
			likely := sol.likely(space, node, a)
			r := ranges[p]
			if p == h.us {
				for x := range r {
					r[x] *= likely[x]
				}
			} else {
				size, share := moveSize(state, m), humanShare
				if m.Action == Raise {
					share = raiseShare
				}
				for x := range r {
					r[x] *= (1-share)*likely[x] + share*read.likely(m.Action, size, rank[x]) + 0.01
				}
				if m.Action == Bet || m.Action == Raise {
					rebluff(space, r, read.bluffShare(m.Action))
				}
			}
			node = sol.nodes[node].next[a]
			state = h.advance(state, m)
		}
		if i < len(plays)-1 {
			continue
		}
		if sol == nil || node != 0 {
			sol = h.solveStreet(space, stack, state, ranges, read, rank, iterations[cards])
		}
		return h.pickCombo(sol)
	}
	return b.checkOrCall()
}

// rebluff scales the bluffs in a range that just bet or raised so they make up share of it, within limits: the
// solution bluffs as often as pays, and people mostly far less, which the player's showdowns tell.
func rebluff(space *comboSpace, r []float64, share float64) {
	var bluffs, rest float64
	weak := make([]bool, len(r))
	for x, c := range space.cards {
		weak[x] = bluffing(c, space.board)
		if weak[x] {
			bluffs += r[x]
		} else {
			rest += r[x]
		}
	}
	if bluffs == 0 || rest == 0 {
		return
	}
	scale := min(max(share*rest/((1-share)*bluffs), 0.05), 1.5)
	for x := range r {
		if weak[x] {
			r[x] *= scale
		}
	}
}

// moveSize is how big a move made in state is against the pot: for a bet or raise, what it adds beyond calling over
// the pot once called, and for a call or fold, the bet faced over the pot before it.
func moveSize(s bettingState, m Move) float64 {
	me := s.actor
	faced := s.bets[1-me] - s.bets[me]
	switch m.Action {
	case Bet, Raise:
		return (float64(m.Amount) - s.bets[1-me]) / max(s.pot+faced, 1)
	case Call, Fold:
		return faced / max(s.pot-faced, 1)
	}
	return 0
}

// solveStreet works out a betting round after the flop from state for the ranges given, leaving out the hands
// neither player is likely to hold. The other player's answers to bets are pulled toward how often they've folded
// to bets of that size, folding the hands weakest by rank, their place among every hand, as far as how many answers
// the read has seen allows.
func (h *botHand) solveStreet(space *comboSpace, stack float64, state bettingState, ranges [2][]float64, read postflopRead, rank []float64, its int) *solution {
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
	key := newKeyer().floats(stack, float64(h.us), float64(its), float64(len(read.answers)), read.shift, read.slope).state(state).floats(subRanges[0]...).floats(subRanges[1]...).floats(rank...)
	for _, c := range sub.cards {
		key.floats(float64(c[0])*52 + float64(c[1]))
	}
	for _, c := range space.board {
		key.floats(float64(c))
	}
	return solved(key.sum(), func() *solution {
		cards := len(space.board)
		nodes := postflopTree(state, cards)
		outs := sub.runouts(flopRivers)
		c := newCFR(nodes, len(sub.cards), postflopEval(sub, outs, stack), subRanges)
		if pull := read.weight(); pull > 0 {
			subRank := make([]float64, len(keep))
			for y, x := range keep {
				subRank[y] = rank[x]
			}
			for i := range nodes {
				n := &nodes[i]
				faced := n.state.bets[h.us] - n.state.bets[h.them]
				if n.kind != choice || n.actor != h.them || faced <= 0 {
					continue
				}
				fold := read.foldsTo(faced / max(n.state.pot-faced, 1))
				raises := 0
				for _, m := range n.moves {
					if m.action == Raise || m.action == Bet {
						raises++
					}
				}
				bias := make([]float64, len(n.moves)*len(sub.cards))
				for x, q := range subRank {
					folds := 1 - sigmoid((q-fold)/0.06)
					raise := 0.0
					if raises > 0 {
						raise = 0.3 * math.Pow(q, 6)
					}
					for a, m := range n.moves {
						w := (1 - folds) * raise / float64(max(raises, 1))
						switch m.action {
						case Fold:
							w = folds
						case Call:
							w = (1 - folds) * (1 - raise)
						}
						bias[a*len(subRank)+x] = w
					}
				}
				c.bias[i], c.pull[i] = bias, pull
			}
		}
		c.run(its)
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
func (h *botHand) match(n *tnode, m Move) (int, bool) {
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
func (h *botHand) pickCombo(sol *solution) (Action, int) {
	n := &sol.nodes[0]
	x := int(sol.space.at[h.Hole[0]][h.Hole[1]])
	p := make([]float64, len(n.moves))
	for a := range n.moves {
		p[a] = sol.avg[0][a*sol.hands+x]
	}
	m := n.moves[h.choose(p)]
	return h.playChips(m, n.most())
}

// playChips turns a move of a tree in chips into the game's.
func (h *botHand) playChips(m tmove, most float64) (Action, int) {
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

// ranks places each hand among a range's weights by strength: 0 below all of it, 1 above. With no weights, every
// hand counts alike.
func (s *comboSpace) ranks(strength, weights []float64) []float64 {
	if weights == nil {
		weights = make([]float64, len(strength))
		for x := range weights {
			weights[x] = 1
		}
	}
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
