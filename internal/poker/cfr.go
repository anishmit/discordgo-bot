package poker

import (
	"math"
	"slices"
)

// The bot plays a game-theory solution it works out with counterfactual regret minimization (CFR): it plays a
// betting round over and over against itself, and for every hand it could hold shifts its play toward the moves it
// regrets not making, until neither side can do better by changing its play. The average of that play is the
// solution.

type nodeKind uint8

const (
	choice nodeKind = iota
	folded
	// showdown is a pot the best hand takes: all the cards are out or a player is all in.
	showdown
	// leaf is a betting round that ends with chips still behind. The pot is shared by how often each hand wins,
	// adjusted for position, since the solver doesn't play the rest of the hand.
	leaf
)

// A tnode is a point in a betting round both players can see. Players are numbered by position: 0 is the button and
// 1 the big blind.
type tnode struct {
	kind  nodeKind
	actor int
	moves []tmove
	next  []int
	// pot is every chip in the hand and put what each player has put in, for the hands that end here.
	pot    float64
	put    [2]float64
	folder int
	// state is the betting as a choice node's player acts.
	state bettingState
}

// most is the most the player to act at a choice node can bet in all.
func (n *tnode) most() float64 {
	s, me := n.state, n.actor
	return min(s.bets[me]+s.behind[me], s.bets[1-me]+s.behind[1-me])
}

// A tmove is a move in the tree: an action and, for a bet or raise, the total it makes the player's bet.
type tmove struct {
	action Action
	to     float64
}

// A cfr works out a solution to a tree for two ranges of hands.
type cfr struct {
	nodes []tnode
	hands int
	// eval fills out with what each of p's hands wins at a terminal node, given how likely the other player is to
	// hold each hand and to have played their way there.
	eval   func(n *tnode, p int, opp, out []float64)
	start  [2][]float64
	regret [][]float64
	total  [][]float64
	// bias is a strategy the other player's play is pulled toward at their nodes, by pull, so the solution
	// answers how a player actually plays rather than only the best play.
	bias [][]float64
	pull []float64
	// strat, vals and reach are scratch space for each node.
	strat, vals, reach [][]float64
	// weight is how much this round counts toward the average, and keep how much of the positive regrets so far it
	// keeps.
	weight, keep float64
}

func newCFR(nodes []tnode, hands int, eval func(n *tnode, p int, opp, out []float64), start [2][]float64) *cfr {
	c := &cfr{nodes: nodes, hands: hands, eval: eval, start: start}
	c.regret = make([][]float64, len(nodes))
	c.total = make([][]float64, len(nodes))
	c.bias = make([][]float64, len(nodes))
	c.pull = make([]float64, len(nodes))
	c.strat = make([][]float64, len(nodes))
	c.vals = make([][]float64, len(nodes))
	c.reach = make([][]float64, len(nodes))
	for i, n := range nodes {
		if n.kind != choice {
			continue
		}
		k := len(n.moves) * hands
		c.regret[i], c.total[i], c.strat[i] = make([]float64, k), make([]float64, k), make([]float64, k)
		c.vals[i], c.reach[i] = make([]float64, k), make([]float64, hands)
	}
	return c
}

// run plays iterations rounds for both players, discounted (DCFR): each round first shrinks the regrets built up
// so far, the negative ones by half and the positive ones less and less, and the average weighs round t by t², so
// the poor early rounds soon stop counting. It lands as close to a solution as CFR+ in a third of the rounds.
func (c *cfr) run(iterations int) {
	out := make([]float64, c.hands)
	for t := 1; t <= iterations; t++ {
		x := math.Pow(float64(t-1), 1.5)
		c.weight, c.keep = float64(t)*float64(t), x/(x+1)
		for p := range 2 {
			c.value(0, p, c.start[p], c.start[1-p], out)
		}
	}
}

// current fills the strategy regret matching gives node i: each move in proportion to its positive regret, pulled
// toward the node's bias when mixed.
func (c *cfr) current(i int, mixed bool) []float64 {
	k, h := len(c.nodes[i].moves), c.hands
	s, r := c.strat[i], c.regret[i]
	for x := range h {
		sum := 0.0
		for a := range k {
			sum += max(r[a*h+x], 0)
		}
		for a := range k {
			if sum > 0 {
				s[a*h+x] = max(r[a*h+x], 0) / sum
			} else {
				s[a*h+x] = 1 / float64(k)
			}
		}
	}
	if p := c.pull[i]; mixed && p > 0 && c.bias[i] != nil {
		for j, b := range c.bias[i] {
			s[j] = (1-p)*s[j] + p*b
		}
	}
	return s
}

// value fills out with the counterfactual value of each of p's hands at node i, where mine and opp are how likely
// each player is to hold each hand and to have played to i.
func (c *cfr) value(i, p int, mine, opp, out []float64) {
	n := &c.nodes[i]
	if n.kind != choice {
		c.eval(n, p, opp, out)
		return
	}
	k, h := len(n.moves), c.hands
	s, vals, reach := c.current(i, n.actor != p), c.vals[i], c.reach[i]
	if n.actor != p {
		clear(out)
		for a := range k {
			for x := range h {
				reach[x] = opp[x] * s[a*h+x]
			}
			child := vals[:h]
			c.value(n.next[a], p, mine, reach, child)
			for x := range h {
				out[x] += child[x]
			}
		}
		return
	}
	for a := range k {
		for x := range h {
			reach[x] = mine[x] * s[a*h+x]
		}
		c.value(n.next[a], p, reach, opp, vals[a*h:(a+1)*h])
	}
	r, tot := c.regret[i], c.total[i]
	for x := range h {
		v := 0.0
		for a := range k {
			v += s[a*h+x] * vals[a*h+x]
		}
		out[x] = v
		for a := range k {
			old := r[a*h+x]
			if old > 0 {
				old *= c.keep
			} else {
				old /= 2
			}
			r[a*h+x] = old + vals[a*h+x] - v
			tot[a*h+x] += c.weight * mine[x] * s[a*h+x]
		}
	}
}

// average is the solution at node i: how often each hand makes each move, moves*hands long.
func (c *cfr) average(i int) []float64 {
	k, h := len(c.nodes[i].moves), c.hands
	avg := make([]float64, k*h)
	for x := range h {
		sum := 0.0
		for a := range k {
			sum += c.total[i][a*h+x]
		}
		for a := range k {
			if sum > 0 {
				avg[a*h+x] = c.total[i][a*h+x] / sum
			} else {
				avg[a*h+x] = 1 / float64(k)
			}
		}
	}
	return avg
}

// betting builds the tree of a betting round. sizes gives the totals the player to act in a state may bet or raise
// to, all in being most. end is the kind of node a round that ends with chips behind becomes.
type betting struct {
	nodes []tnode
	sizes func(s bettingState, most float64) []float64
	end   nodeKind
}

type bettingState struct {
	bets, behind [2]float64
	pot          float64
	actor        int
	raises       int
	// acted is whether the player to act's opponent has acted this round.
	acted bool
	// put is what each player has put in the hand before this round.
	put [2]float64
	// extra is a size the player to act may raise to here besides the usual ones, like one a player actually made.
	extra float64
}

func (b *betting) add(n tnode) int {
	b.nodes = append(b.nodes, n)
	return len(b.nodes) - 1
}

func (b *betting) terminal(kind nodeKind, s bettingState, folder int) int {
	put := [2]float64{s.put[0] + s.bets[0], s.put[1] + s.bets[1]}
	return b.add(tnode{kind: kind, pot: s.pot, put: put, folder: folder})
}

// build adds the tree from state s and returns its root.
func (b *betting) build(s bettingState) int {
	me, them := s.actor, 1-s.actor
	extra := s.extra
	s.extra = 0
	i := b.add(tnode{kind: choice, actor: me, state: s})
	var moves []tmove
	var next []int
	faced := s.bets[them] - s.bets[me]
	most := min(s.bets[me]+s.behind[me], s.bets[them]+s.behind[them])
	if faced > 0 {
		moves = append(moves, tmove{action: Fold})
		next = append(next, b.terminal(folded, s, me))
		call := s
		paid := min(faced, s.behind[me])
		call.bets[me] += paid
		call.behind[me] -= paid
		call.pot += paid
		moves = append(moves, tmove{action: Call})
		if s.acted || call.behind[me] == 0 || call.behind[them] == 0 {
			next = append(next, b.close(call))
		} else {
			// Calling the big blind before the flop leaves the big blind its turn.
			call.actor, call.acted = them, true
			next = append(next, b.build(call))
		}
	} else {
		moves = append(moves, tmove{action: Check})
		if s.acted {
			next = append(next, b.close(s))
		} else {
			check := s
			check.actor, check.acted = them, true
			next = append(next, b.build(check))
		}
	}
	if most > s.bets[them] {
		sizes := b.sizes(s, most)
		if extra > 0 {
			sizes = append(sizes, min(extra, most))
		}
		slices.Sort(sizes)
		for _, to := range sizes {
			if to <= s.bets[them] || to > most || slicesContainsMove(moves, to) {
				continue
			}
			raise := s
			added := to - s.bets[me]
			raise.bets[me] = to
			raise.behind[me] -= added
			raise.pot += added
			raise.actor, raise.acted, raise.raises = them, true, s.raises+1
			action := Raise
			if s.bets[them] == 0 {
				action = Bet
			}
			moves = append(moves, tmove{action: action, to: to})
			next = append(next, b.build(raise))
		}
	}
	b.nodes[i].moves, b.nodes[i].next = moves, next
	return i
}

func slicesContainsMove(moves []tmove, to float64) bool {
	for _, m := range moves {
		if (m.action == Bet || m.action == Raise) && math.Abs(m.to-to) < 1e-9 {
			return true
		}
	}
	return false
}

// close ends the round once the bets are level: a showdown if someone is all in, otherwise the round's end.
func (b *betting) close(s bettingState) int {
	if s.behind[0] == 0 || s.behind[1] == 0 {
		return b.terminal(showdown, s, -1)
	}
	return b.terminal(b.end, s, -1)
}
