package poker

import (
	"math"
	"sync"
)

// A situation is a kind of spot a player meets before the flop.
type situation int

const (
	// sitOpen is the button's first move: fold, limp, raise or all in.
	sitOpen situation = iota
	// sitVsLimp is the big blind after the button limps: check, raise or all in.
	sitVsLimp
	// sitVsRaise is the big blind facing the button's raise.
	sitVsRaise
	// sitVsReraise is the button facing the big blind's raise.
	sitVsReraise
	// sitVsAllIn is facing an all in: fold or call.
	sitVsAllIn
	situations
)

// Moves are sorted into kinds, from the most passive.
const (
	kindFold = iota
	kindPassive
	kindRaise
	kindAllIn
	moveKinds
)

// A profile is how a player has played before the flop in a match so far, measured against the solution: how many
// times they've met each situation and, for each kind of move, how much more often than the solution they made it.
type profile struct {
	seen [situations]int
	dev  [situations][moveKinds]float64
}

// profileOf reads how the player in seat has played the finished hands.
func profileOf(past []Seen, seat int) profile {
	var p profile
	for _, h := range past {
		depth := float64(min(h.Start[0], h.Start[1])) / float64(h.Big)
		eq := solutionFrequencies(depth)
		bets := [2]float64{}
		bets[h.Button], bets[1-h.Button] = float64(h.Big)/2, float64(h.Big)
		raises := 0
		effective := float64(min(h.Start[0], h.Start[1]))
		for _, m := range h.Moves {
			if m.Street != Preflop {
				break
			}
			sit := preflopSituation(m.Seat == h.Button, raises, bets[1-m.Seat] >= effective)
			kind := kindPassive
			switch m.Action {
			case Fold:
				kind = kindFold
			case Bet, Raise:
				kind = kindRaise
				if float64(m.Amount) >= effective {
					kind = kindAllIn
				}
			}
			if m.Seat == seat {
				p.seen[sit]++
				for k := range moveKinds {
					did := 0.0
					if k == kind {
						did = 1
					}
					p.dev[sit][k] += did - eq[sit][k]
				}
			}
			switch m.Action {
			case Call:
				bets[m.Seat] = bets[1-m.Seat]
			case Bet, Raise:
				bets[m.Seat] = float64(m.Amount)
				raises++
			}
		}
	}
	return p
}

// preflopSituation names the spot of a player who is or isn't the button, after raises raises, facing an all in or
// not. The big blind facing one raise can only be facing the button's.
func preflopSituation(button bool, raises int, allIn bool) situation {
	switch {
	case allIn:
		return sitVsAllIn
	case button && raises == 0:
		return sitOpen
	case !button && raises == 0:
		return sitVsLimp
	case !button && raises == 1:
		return sitVsRaise
	}
	return sitVsReraise
}

// allInFloor is the least share of hands a player is taken to go all in with in any spot before they've shown
// otherwise, since people go all in far more than the solution does.
const allInFloor = 0.08

// frequencies estimates how often the player makes each kind of move in sit with stack big blinds, counting the
// solution as weight hands of their own, and how much of the estimate is their own play: n ÷ (n + weight) after n
// hands. guarded puts a floor under how often they go all in.
func (p profile) frequencies(sit situation, stack, weight float64, guarded bool) (f [moveKinds]float64, own float64) {
	eq := solutionFrequencies(stack)[sit]
	n := float64(p.seen[sit])
	own = n / (n + weight)
	total := 0.0
	for k := range moveKinds {
		prior := eq[k]
		if guarded && k == kindAllIn {
			prior = max(prior, allInFloor)
		}
		f[k] = min(max(prior+p.dev[sit][k]/(n+weight), 0.005), 0.995)
		if !possible(sit, k) {
			f[k] = 0
		}
		total += f[k]
	}
	for k := range f {
		f[k] /= total
	}
	return f, own
}

func possible(sit situation, kind int) bool {
	switch sit {
	case sitVsLimp:
		return kind != kindFold
	case sitVsAllIn:
		return kind == kindFold || kind == kindPassive
	}
	return true
}

// tendency is how likely a player with these frequencies is to make a move of kind with a starting hand of rank,
// taking their strongest hands to their most aggressive moves.
func tendency(f [moveKinds]float64, kind int, rank float64) float64 {
	const soft = 0.04
	above := 0.0
	for k := moveKinds - 1; k > kind; k-- {
		above += f[k]
	}
	in := func(edge float64) float64 { return 1 / (1 + math.Exp((rank-edge)/soft)) }
	if kind == kindFold {
		return 1 - in(above)
	}
	return in(above+f[kind]) - in(above)
}

// solutionFrequencies are how often the solution makes each kind of move in each situation, at the depth of the
// solution nearest stack.
func solutionFrequencies(stack float64) *[situations][moveKinds]float64 {
	lo, hi, toward := nearestDepths(stack)
	d := lo
	if toward >= 0.5 {
		d = hi
	}
	return &solutionKinds()[d]
}

var solutionKinds = sync.OnceValue(func() [][situations][moveKinds]float64 {
	preflop.once.Do(loadPreflop)
	play := preflopPlay()
	cached := make([][situations][moveKinds]float64, len(playDepths))
	for d, depth := range playDepths {
		nodes := preflopTree(depth, preflopStart(depth))
		add := func(sit situation, i int) {
			if i < 0 || nodes[i].kind != choice {
				return
			}
			n := &nodes[i]
			for a, m := range n.moves {
				k := moveKind(m, n.most())
				for h := range kinds {
					cached[d][sit][k] += play[d][i][a*kinds+h] * float64(len(preflop.combos[h])) / 1326
				}
			}
		}
		add(sitOpen, 0)
		add(sitVsLimp, child(nodes, 0, kindPassive))
		raise, allIn := child(nodes, 0, kindRaise), child(nodes, 0, kindAllIn)
		add(sitVsRaise, raise)
		if raise >= 0 {
			add(sitVsReraise, child(nodes, raise, kindRaise))
		}
		add(sitVsAllIn, allIn)
	}
	return cached
})

// child is the node a move of kind leads to from node i, or -1.
func child(nodes []tnode, i, kind int) int {
	n := &nodes[i]
	for a, m := range n.moves {
		if moveKind(m, n.most()) == kind {
			return n.next[a]
		}
	}
	return -1
}

func moveKind(m tmove, most float64) int {
	switch m.action {
	case Fold:
		return kindFold
	case Check, Call:
		return kindPassive
	}
	if m.to >= most {
		return kindAllIn
	}
	return kindRaise
}
