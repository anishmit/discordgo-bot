package poker

import (
	"math"
	"sync"
)

// solveIterations is how many rounds of CFR the bot plays when it works out a spot before the flop as it
// happens. preflopPull is the most it bends the other player's play toward how they've played, however much it has
// seen, so it can't be led far off the solution. humanShare is how much of what a move says about a player's hand
// comes from how people play rather than from the solution, since people don't play like the solution.
const (
	solveIterations = 200
	preflopPull     = 0.35
	humanShare      = 0.5
	// raiseShare is humanShare for a raise after the flop: people raise with strong hands, far more than the
	// solution, which raises with draws and bluffs too.
	raiseShare = 0.75
)

// A botHand is what the bot knows of the hand so far: each player's range, narrowed by their moves, and how
// the other player has played the match.
type botHand struct {
	*bot
	// stack is the effective stack in big blinds, and us and them the players' positions: 0 for the button and 1 for
	// the big blind.
	stack    float64
	us, them int
	prof     profile
	// ranges weigh each kind of starting hand by how well it fits each player's moves before the flop.
	ranges [2][]float64
}

func newBotHand(b *bot) *botHand {
	h := &botHand{bot: b, stack: float64(min(b.Start[0], b.Start[1])) / float64(b.Big), us: 1, prof: profileOf(b.Past, 1-b.Seat)}
	if b.Seat == b.Button {
		h.us = 0
	}
	h.them = 1 - h.us
	for p := range h.ranges {
		h.ranges[p] = make([]float64, kinds)
		for k := range kinds {
			h.ranges[p][k] = 1
		}
	}
	return h
}

// position is the position of the player in seat.
func (h *botHand) position(seat int) int {
	if seat == h.Button {
		return 0
	}
	return 1
}

// solvedPreflop picks the bot's move before the flop from the solution: from the table as the button's first
// move until the other player has answered one, and otherwise by working out the rest of the betting from here
// against the ranges the moves so far point to, pulled toward how the other player has played.
func (b *bot) solvedPreflop() (Action, int) {
	h := newBotHand(b)
	if h.stack < 2 {
		return b.shortest()
	}
	state := h.replayPreflop()
	if len(b.Moves) == 0 && !h.answersSeen() {
		return h.openMove()
	}
	return h.pick(h.solve(state))
}

// answersSeen is whether the other player has answered the button's first move at this depth, so the bot's own
// first move can play to how they answer rather than to the table.
func (h *botHand) answersSeen() bool {
	d := depthOf(h.stack)
	return h.prof.seen[sitVsLimp][d]+h.prof.seen[sitVsRaise][d] > 0
}

// shortest plays a stack under two big blinds: all in with anything, or calling when the price is right.
func (b *bot) shortest() (Action, int) {
	switch {
	case b.CanRaise:
		return b.allIn()
	case b.Call == 0:
		return Check, 0
	case b.winChance() >= b.odds():
		return Call, 0
	}
	return Fold, 0
}

// replayPreflop walks the betting before the flop so far and narrows each player's range by their moves.
func (h *botHand) replayPreflop() bettingState {
	state := preflopStart(h.stack)
	for i, m := range h.Moves {
		if m.Street != Preflop {
			break
		}
		p := h.position(m.Seat)
		var likely []float64
		if i == 0 && (p == h.them || !h.answersSeen()) {
			likely = openKinds(h.stack)[h.kindOf(state, m)*kinds:][:kinds]
		} else {
			tree := state
			if m.Action == Raise || m.Action == Bet {
				tree.extra = h.size(state, m, p == h.us)
			}
			sol := h.solve(tree)
			a := h.moveIndex(&sol.nodes[0], m)
			likely = sol.at(0, a)
		}
		h.narrow(p, state, m, likely)
		state = h.advance(state, m)
	}
	return state
}

// narrow weighs a player's range by how likely each hand was to make move m in state, likely being the solution's
// answer. For the other player that's mixed with how people play, strongest hands to the most aggressive moves, as
// often as they've made each kind of move at this depth, and a little of every hand stays in.
func (h *botHand) narrow(p int, state bettingState, m Move, likely []float64) {
	r := h.ranges[p]
	if p == h.us {
		for k := range r {
			r[k] *= likely[k]
		}
		return
	}
	sit, depth := h.situation(state)
	f, _ := h.prof.frequencies(sit, depth, 8, true)
	kind := h.kindOf(state, m)
	ranks := kindRanks()
	for k := range r {
		r[k] *= (1-humanShare)*likely[k] + humanShare*tendency(f, kind, ranks[k]) + 0.004
	}
}

// situation names the spot of the player to act in state and the depth that spot is played at: the stacks, or for
// an all in, what it puts at stake.
func (h *botHand) situation(state bettingState) (situation, float64) {
	p := state.actor
	allIn := state.bets[1-p] >= h.stack-1e-9
	sit := preflopSituation(p == 0, state.raises, allIn)
	if allIn {
		return sit, state.bets[1-p]
	}
	return sit, h.stack
}

// kindOf sorts a move made in state.
func (h *botHand) kindOf(state bettingState, m Move) int {
	switch m.Action {
	case Fold:
		return kindFold
	case Check, Call:
		return kindPassive
	}
	if float64(m.Amount)/float64(h.Big) >= h.most(state)-1e-9 {
		return kindAllIn
	}
	return kindRaise
}

func (h *botHand) most(s bettingState) float64 {
	me := s.actor
	return min(s.bets[me]+s.behind[me], s.bets[1-me]+s.behind[1-me])
}

// size is the total in big blinds a raise m makes. The bot's own raises are the sizes it chose from, rounded to
// chips, so they go back to those.
func (h *botHand) size(state bettingState, m Move, mine bool) float64 {
	to := min(float64(m.Amount)/float64(h.Big), h.most(state))
	if mine {
		for _, s := range preflopSizes(h.stack)(state, h.most(state)) {
			if math.Abs(s-to) <= 0.05*s+float64(5)/float64(h.Big) {
				return 0
			}
		}
	}
	return math.Round(to*100) / 100
}

// moveIndex finds the move in node n that m is.
func (h *botHand) moveIndex(n *tnode, m Move) int {
	best, gap := 0, math.Inf(1)
	for a, t := range n.moves {
		switch {
		case m.Action == Fold && t.action == Fold, (m.Action == Check || m.Action == Call) && (t.action == Check || t.action == Call):
			return a
		case (m.Action == Raise || m.Action == Bet) && (t.action == Raise || t.action == Bet):
			to := min(float64(m.Amount)/float64(h.Big), n.most())
			if d := math.Abs(t.to - to); d < gap {
				best, gap = a, d
			}
		}
	}
	return best
}

// advance plays move m on state, counted in big blinds before the flop and in chips after it.
func (h *botHand) advance(s bettingState, m Move) bettingState {
	unit := 1.0
	if m.Street == Preflop {
		unit = float64(h.Big)
	}
	me := s.actor
	switch m.Action {
	case Check:
		s.actor, s.acted = 1-me, true
	case Call:
		paid := min(s.bets[1-me]-s.bets[me], s.behind[me])
		s.bets[me] += paid
		s.behind[me] -= paid
		s.pot += paid
		s.actor, s.acted = 1-me, true
	case Bet, Raise:
		to := min(float64(m.Amount)/unit, h.most(s))
		added := to - s.bets[me]
		s.bets[me] = to
		s.behind[me] -= added
		s.pot += added
		s.actor, s.acted, s.raises = 1-me, true, s.raises+1
	}
	return s
}

// solve works out the betting before the flop from state for the ranges so far, pulling the other player's play
// toward how they've played the match.
func (h *botHand) solve(state bettingState) *solution {
	nodes := preflopTree(h.stack, state)
	c := newCFR(nodes, kinds, preflopEval(h.stack), h.ranges)
	key := newKeyer().floats(h.stack, float64(h.them)).state(state).floats(h.ranges[0]...).floats(h.ranges[1]...)
	ranks := kindRanks()
	for i := range nodes {
		n := &nodes[i]
		if n.kind != choice || n.actor != h.them {
			continue
		}
		sit, depth := h.situation(n.state)
		f, _ := h.prof.frequencies(sit, depth, 1, false)
		seen := float64(h.prof.seen[sit][depthOf(depth)])
		own := min(seen/(seen+12), preflopPull)
		if own == 0 {
			continue
		}
		bias := make([]float64, len(n.moves)*kinds)
		for k := range kinds {
			sum := 0.0
			for a, m := range n.moves {
				bias[a*kinds+k] = tendency(f, moveKind(m, n.most()), ranks[k])
				sum += bias[a*kinds+k]
			}
			for a := range n.moves {
				if sum > 0 {
					bias[a*kinds+k] /= sum
				} else {
					bias[a*kinds+k] = 1 / float64(len(n.moves))
				}
			}
		}
		c.bias[i], c.pull[i] = bias, own
		key.floats(own).floats(bias...)
	}
	return solved(key.sum(), func() *solution {
		c.run(solveIterations)
		return solutionOf(c)
	})
}

// pick plays the bot's hand by the solution at the root of sol.
func (h *botHand) pick(sol *solution) (Action, int) {
	n := &sol.nodes[0]
	avg, k := sol.avg[0], kindOf(h.Hole)
	p := make([]float64, len(n.moves))
	for a := range n.moves {
		p[a] = avg[a*kinds+k]
	}
	m := n.moves[h.choose(p)]
	return h.play(m, n.most())
}

// purifyBelow is how often a hand has to make a move for the bot to make it. The rarest moves of a solution worked
// out for only so long are mostly noise, and playing them throws chips away.
const purifyBelow = 0.12

// choose picks a move with the chances p, leaving out the moves made less than purifyBelow of the time.
func (h *botHand) choose(p []float64) int {
	best, total := 0, 0.0
	for a, x := range p {
		if x > p[best] {
			best = a
		}
	}
	for a, x := range p {
		if x >= purifyBelow || a == best {
			total += x
		}
	}
	roll := h.rng.Float64() * total
	for a, x := range p {
		if x >= purifyBelow || a == best {
			roll -= x
			if roll < 0 {
				return a
			}
		}
	}
	return best
}

// play turns a move of the tree into the game's.
func (h *botHand) play(m tmove, most float64) (Action, int) {
	switch m.action {
	case Fold:
		if h.Call == 0 {
			return Check, 0
		}
		return Fold, 0
	case Check, Call:
		return h.checkOrCall()
	}
	if m.to >= most-1e-9 {
		return h.allIn()
	}
	return h.raise(int(math.Round(m.to * float64(h.Big))))
}

// openMove is the button's first move, from the table.
func (h *botHand) openMove() (Action, int) {
	play, k := openKinds(h.stack), kindOf(h.Hole)
	p := make([]float64, moveKinds)
	for kind := range moveKinds {
		p[kind] = play[kind*kinds+k]
	}
	switch h.choose(p) {
	case kindFold:
		return Fold, 0
	case kindPassive:
		return Call, 0
	case kindRaise:
		start := preflopStart(h.stack)
		if sizes := preflopSizes(h.stack)(start, h.stack); len(sizes) > 0 && sizes[0] < h.stack {
			return h.raise(int(math.Round(sizes[0] * float64(h.Big))))
		}
	}
	return h.allIn()
}

// openKinds is how often the button makes each kind of move with each kind of starting hand at stack big blinds,
// blending the two depths of the solution either side: kind*kinds + hand.
func openKinds(stack float64) []float64 {
	lo, hi, toward := nearestDepths(stack)
	play := preflopPlay()
	out := make([]float64, moveKinds*kinds)
	for _, part := range [...]struct {
		d int
		w float64
	}{{lo, 1 - toward}, {hi, toward}} {
		if part.w == 0 {
			continue
		}
		n := &preflopTrees()[part.d][0]
		for a, m := range n.moves {
			kind := moveKind(m, n.most())
			for k := range kinds {
				out[kind*kinds+k] += part.w * play[part.d][0][a*kinds+k]
			}
		}
	}
	return out
}

var preflopTrees = sync.OnceValue(func() [][]tnode {
	trees := make([][]tnode, len(playDepths))
	for d, depth := range playDepths {
		trees[d] = preflopTree(depth, preflopStart(depth))
	}
	return trees
})

// kindRanks is the StartingRank of each kind of starting hand.
var kindRanks = sync.OnceValue(func() []float64 {
	preflop.once.Do(loadPreflop)
	ranks := make([]float64, kinds)
	for k := range kinds {
		ranks[k] = StartingRank(preflop.combos[k][0])
	}
	return ranks
})
