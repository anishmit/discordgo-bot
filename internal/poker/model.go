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

// depthEdges split effective stacks, in big blinds, into the depths a profile counts apart, since people play a deep
// stack nothing like a short one.
var depthEdges = [...]float64{12, 25, 50}

const depths = len(depthEdges) + 1

func depthOf(stack float64) int {
	for d, edge := range depthEdges {
		if stack < edge {
			return d
		}
	}
	return len(depthEdges)
}

// A profile counts how a player has played before the flop: for each situation and depth, how many times they met
// it and how many times they made each kind of move.
type profile struct {
	seen [situations][depths]int
	made [situations][depths][moveKinds]int
}

// profileOf reads how the player in seat played the finished hands.
func profileOf(past []Seen, seat int) profile {
	var p profile
	for _, h := range past {
		bets := [2]float64{}
		bets[h.Button], bets[1-h.Button] = float64(h.Big)/2, float64(h.Big)
		raises := 0
		effective := float64(min(h.Start[0], h.Start[1]))
		for _, m := range h.Moves {
			if m.Street != Preflop {
				break
			}
			faced := bets[1-m.Seat]
			sit := preflopSituation(m.Seat == h.Button, raises, faced >= effective)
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
				// An all in is counted at the depth it puts at stake, which is what the answer to it weighs.
				depth := depthOf(effective / float64(h.Big))
				if sit == sitVsAllIn {
					depth = depthOf(faced / float64(h.Big))
				}
				p.seen[sit][depth]++
				p.made[sit][depth][kind]++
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

// allInFloor is the least share of hands a player is taken to go all in with before they've shown otherwise, since
// people go all in far more than the solution does, and with their best hands.
const allInFloor = 0.08

// frequencies estimates how often the player makes each kind of move in sit with stack big blinds, counting the
// solution as weight hands of their own, and how much of the estimate is their own play: n ÷ (n + weight) after
// meeting sit n times at this depth. guarded puts a floor under how often they go all in.
func (p profile) frequencies(sit situation, stack, weight float64, guarded bool) (f [moveKinds]float64, own float64) {
	eq := solutionFrequencies(stack)[sit]
	d := depthOf(stack)
	n := float64(p.seen[sit][d])
	own = n / (n + weight)
	total := 0.0
	for k := range moveKinds {
		if !possible(sit, k) {
			continue
		}
		prior := eq[k]
		if guarded && k == kindAllIn {
			prior = max(prior, allInFloor)
		}
		f[k] = max((float64(p.made[sit][d][k])+weight*prior)/(n+weight), 0.005)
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
	all := make([]float64, kinds)
	for h := range all {
		all[h] = 1
	}
	for d, depth := range playDepths {
		nodes := preflopTree(depth, preflopStart(depth))
		// add counts node i's moves over the hands its player gets there with, reach.
		add := func(sit situation, i int, reach []float64) bool {
			if i < 0 || nodes[i].kind != choice {
				return false
			}
			n := &nodes[i]
			total := 0.0
			for h := range kinds {
				total += reach[h] * float64(len(preflop.combos[h]))
			}
			for a, m := range n.moves {
				k := moveKind(m, n.most())
				for h := range kinds {
					cached[d][sit][k] += play[d][i][a*kinds+h] * reach[h] * float64(len(preflop.combos[h])) / total
				}
			}
			return true
		}
		opened := make([]float64, kinds)
		for a, m := range nodes[0].moves {
			if moveKind(m, nodes[0].most()) == kindRaise {
				for h := range kinds {
					opened[h] += play[d][0][a*kinds+h]
				}
			}
		}
		raise, allIn := child(nodes, 0, kindRaise), child(nodes, 0, kindAllIn)
		add(sitOpen, 0, all)
		add(sitVsLimp, child(nodes, 0, kindPassive), all)
		add(sitVsRaise, raise, all)
		if raise >= 0 {
			add(sitVsReraise, child(nodes, raise, kindRaise), opened)
		}
		if !add(sitVsAllIn, allIn, all) && (raise < 0 || !add(sitVsAllIn, child(nodes, raise, kindAllIn), opened)) {
			// Deep enough that nobody goes all in this early, a player calls one with only their best hands.
			call := min(4/math.Pow(depth, 0.95), 0.5)
			cached[d][sitVsAllIn][kindPassive], cached[d][sitVsAllIn][kindFold] = call, 1-call
		}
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

// A postflopRead is how a player has played after the flop: every bet or raise they faced, by its size against the
// pot, and whether they folded to it; how many of their moves were bets or raises; and of the bets and raises
// whose cards were seen at a showdown, how many were bluffs.
type postflopRead struct {
	answers          []answer
	acts, aggressive int
	// shift and slope fit how much more than the pot odds' share they fold, on the log-odds scale, and how that
	// changes with the size of the bet.
	shift, slope float64
	// shown counts the bets (0) and raises (1) seen at a showdown, and bluffs those made bluffing.
	shown, bluffs [2]int
}

type answer struct {
	size   float64
	folded bool
}

// postflopReadOf reads how the player in seat played after the flop in the finished hands.
func postflopReadOf(past []Seen, seat int) postflopRead {
	var r postflopRead
	for _, h := range past {
		var bets [2]float64
		pot := 0.0
		street := Preflop
		bets[h.Button], bets[1-h.Button] = float64(h.Big)/2, float64(h.Big)
		for _, m := range h.Moves {
			if m.Street != street {
				pot += bets[0] + bets[1]
				bets = [2]float64{}
				street = m.Street
			}
			faced := bets[1-m.Seat] - bets[m.Seat]
			if m.Street > Preflop && m.Seat == seat {
				r.acts++
				if m.Action == Bet || m.Action == Raise {
					r.aggressive++
					if h.Showdown {
						kind := 0
						if m.Action == Raise {
							kind = 1
						}
						r.shown[kind]++
						if bluffing(h.Shown[seat], h.Board[:int(m.Street)+2]) {
							r.bluffs[kind]++
						}
					}
				}
				if faced > 0 {
					before := pot + bets[0] + bets[1] - faced
					r.answers = append(r.answers, answer{faced / max(before, 1), m.Action == Fold})
				}
			}
			switch m.Action {
			case Call:
				bets[m.Seat] += float64(m.Amount)
			case Bet, Raise:
				bets[m.Seat] = float64(m.Amount)
			}
		}
	}
	r.fit()
	return r
}

// potOddsFold is the share of hands that folds to a bet of size times the pot when the bettor's bluffs can't profit:
// size ÷ (1 + size).
func potOddsFold(size float64) float64 {
	return size / (1 + size)
}

func logit(p float64) float64 { return math.Log(p / (1 - p)) }

func sigmoid(x float64) float64 { return 1 / (1 + math.Exp(-x)) }

// fit finds the shift and slope that best explain the folds, starting from folding the pot odds' share and pulled
// toward it, so a few answers move the estimate only a little.
func (r *postflopRead) fit() {
	const shiftPrior, slopePrior = 1 / (0.7 * 0.7), 1 / (0.4 * 0.4)
	var a, b float64
	for range 12 {
		ga, gb := -shiftPrior*a, -slopePrior*b
		haa, hab, hbb := shiftPrior, 0.0, slopePrior
		for _, x := range r.answers {
			s := math.Log(x.size / 0.75)
			p := sigmoid(logit(clampFold(potOddsFold(x.size))) + a + b*s)
			y := 0.0
			if x.folded {
				y = 1
			}
			ga += y - p
			gb += (y - p) * s
			w := p * (1 - p)
			haa += w
			hab += w * s
			hbb += w * s * s
		}
		det := haa*hbb - hab*hab
		a += (hbb*ga - hab*gb) / det
		b += (haa*gb - hab*ga) / det
	}
	r.shift, r.slope = a, b
}

func clampFold(p float64) float64 { return min(max(p, 0.02), 0.98) }

// foldsTo is how often the player folds to a bet of size times the pot.
func (r postflopRead) foldsTo(size float64) float64 {
	return sigmoid(logit(clampFold(potOddsFold(size))) + r.shift + r.slope*math.Log(size/0.75))
}

// weight is how much the solution leans on the read: it grows with the answers seen, up to readPull.
func (r postflopRead) weight() float64 {
	n := float64(len(r.answers))
	return min(n/(n+20), readPull)
}

// readPull is the most the solution bends the other player's answers to bets toward how they've answered them.
const readPull = 0.4

// bluffShare is the share of the player's bets, or raises, that are bluffs, counting eight of an ordinary player's
// before the ones seen at a showdown: a fifth of bets and a tenth of raises.
func (r postflopRead) bluffShare(action Action) float64 {
	kind, prior := 0, 0.2
	if action == Raise {
		kind, prior = 1, 0.1
	}
	return (float64(r.bluffs[kind]) + 8*prior) / (float64(r.shown[kind]) + 8)
}

// bluffing is whether a hand has no pair or better of its own and, with cards to come, draws to neither a flush nor
// an open-ended straight, so a bet with it wins only when the other player folds.
func bluffing(hole [2]Card, board []Card) bool {
	if hole[0].rank() == hole[1].rank() {
		return false
	}
	for _, c := range board {
		if c.rank() == hole[0].rank() || c.rank() == hole[1].rank() {
			return false
		}
	}
	all := append([]Card{hole[0], hole[1]}, board...)
	if score := strength(all); category(score>>20) >= straight && (len(board) < 5 || score > strength(board)) {
		return false
	}
	if len(board) == 5 {
		return true
	}
	var suits [4]int
	var ranks, boardRanks uint16
	for _, c := range board {
		suits[c.suit()]++
		boardRanks |= 1 << c.rank()
	}
	for _, c := range hole {
		suits[c.suit()]++
		ranks |= 1 << c.rank()
	}
	for _, c := range hole {
		if suits[c.suit()] == 4 {
			return false
		}
	}
	ranks |= boardRanks
	outs := 0
	for r := range 13 {
		_, ok := straightHigh(ranks | 1<<r)
		_, boardOnly := straightHigh(boardRanks | 1<<r)
		if ok && !boardOnly {
			outs++
		}
	}
	return outs < 2
}

// aggression is how often the player bets or raises, counting four moves of an ordinary player's before theirs.
func (r postflopRead) aggression() float64 {
	return (float64(r.aggressive) + 0.3*4) / (float64(r.acts) + 4)
}

// likely is how likely a player who plays like r is to make a move with a hand at rank among every hand, by
// strength: bets and raises lean to strong hands, bigger ones and raises more so, with more bluffs from aggressive
// players; calls and folds split at the share of hands they fold to a bet of that size; checks lean away from the
// strongest hands.
func (r postflopRead) likely(action Action, size, rank float64) float64 {
	switch action {
	case Bet, Raise:
		bluffs := min(max(0.1+0.6*(r.aggression()-0.3), 0.05), 0.45)
		edge := 0.45 + 0.15*min(size, 2)
		if action == Raise {
			bluffs, edge = bluffs/2, edge+0.2
		}
		return bluffs + (1-bluffs)*sigmoid((rank-edge)/0.08)
	case Call:
		return sigmoid((rank - r.foldsTo(size)) / 0.08)
	case Fold:
		return 1 - sigmoid((rank-r.foldsTo(size))/0.08)
	}
	return 1 - 0.7*sigmoid((rank-0.85)/0.05)
}
