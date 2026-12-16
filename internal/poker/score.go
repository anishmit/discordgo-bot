package poker

import (
	"math/bits"
	"math/rand/v2"
	"slices"
)

const equitySamples = 2000

type Score struct {
	Good, Total int
}

// Judgment is one call, fold, bet or raise, held up against the other player's real cards. Chance is the
// seat's chance of winning from there, and Price is the share of the pot a call costs.
type Judgment struct {
	Hand   int
	Seat   int
	Street Street
	Action Action
	Amount int
	Chance float64
	Price  float64
	Folded bool
	Good   bool
}

type decision struct {
	hand        int
	seat        int
	street      Street
	action      Action
	amount      int
	hole, other [2]Card
	board       []Card
	call, pot   int
	folded      bool
}

func (g *Game) record(seat int, action Action, to int) {
	s, o := g.Seats[seat], g.Seats[1-seat]
	if n := len(g.decisions); action == Fold && n > 0 {
		last := &g.decisions[n-1]
		if last.hand == g.Hands && last.seat != seat && (last.action == Bet || last.action == Raise) {
			last.folded = true
		}
	}
	call := max(min(o.Bet-s.Bet, s.Stack), 0)
	if action == Check || action == Fold && call == 0 {
		return
	}
	amount := call
	switch action {
	case Fold:
		amount = 0
	case Bet, Raise:
		amount = to
		action = Raise
		if o.Bet == 0 {
			action = Bet
		}
	}
	g.decisions = append(g.decisions, decision{
		hand:   g.Hands,
		seat:   seat,
		street: g.Street,
		action: action,
		amount: amount,
		hole:   s.Cards,
		other:  o.Cards,
		board:  slices.Clone(g.Board),
		call:   call,
		pot:    g.Pot() - (o.Bet - s.Bet - call),
	})
}

// Review judges every call, fold, bet and raise against the cards the other player really held. A call is
// good when the chance of winning was worth the price of calling and a fold when it wasn't, and a bet or raise
// is good when it was ahead or the other player folded to it.
func (g *Game) Review() []Judgment {
	judgments := make([]Judgment, len(g.decisions))
	for n, d := range g.decisions {
		j := Judgment{
			Hand:   d.hand,
			Seat:   d.seat,
			Street: d.street,
			Action: d.action,
			Amount: d.amount,
			Chance: equity(d.hole, d.other, d.board),
			Price:  float64(d.call) / float64(d.pot+d.call),
			Folded: d.folded,
		}
		switch d.action {
		case Fold:
			j.Good = j.Chance < j.Price
		case Call:
			j.Good = j.Chance >= j.Price
		default:
			j.Good = j.Chance >= 0.5 || d.folded
		}
		judgments[n] = j
	}
	return judgments
}

func Tally(judgments []Judgment) [2]Score {
	var scores [2]Score
	for _, j := range judgments {
		scores[j.Seat].Total++
		if j.Good {
			scores[j.Seat].Good++
		}
	}
	return scores
}

// equity is how often hole beats other once the board is dealt out, counting a split as half. From the flop on
// it deals every way the board can finish, and before the flop it samples boards.
func equity(hole, other [2]Card, board []Card) float64 {
	var used [52]bool
	for _, c := range slices.Concat(hole[:], other[:], board) {
		used[c] = true
	}
	deck := make([]Card, 0, 52)
	for c := range Card(52) {
		if !used[c] {
			deck = append(deck, c)
		}
	}
	mine, theirs := make([]Card, 7), make([]Card, 7)
	copy(mine, hole[:])
	copy(mine[2:], board)
	copy(theirs, other[:])
	copy(theirs[2:], board)
	rest := len(board)
	won, deals := 0.0, 0
	compare := func() {
		copy(theirs[2+rest:], mine[2+rest:])
		switch a, b := strength(mine), strength(theirs); {
		case a > b:
			won++
		case a == b:
			won += 0.5
		}
		deals++
	}
	switch 5 - rest {
	case 0:
		compare()
	case 1:
		for _, c := range deck {
			mine[6] = c
			compare()
		}
	case 2:
		for i, c := range deck {
			for _, d := range deck[i+1:] {
				mine[5], mine[6] = c, d
				compare()
			}
		}
	default:
		for range equitySamples {
			for k := range 5 - rest {
				j := k + rand.IntN(len(deck)-k)
				deck[k], deck[j] = deck[j], deck[k]
				mine[2+rest+k] = deck[k]
			}
			compare()
		}
	}
	return won / float64(deals)
}

// strength scores the best five of five to seven cards so a better hand always scores higher, agreeing with
// Hand.Compare. It skips building the hand, since equity calls it for every way a board can finish.
func strength(cards []Card) uint32 {
	var counts [13]int
	var suits [4]uint16
	var ranks uint16
	for _, c := range cards {
		counts[c.rank()]++
		suits[c.suit()] |= 1 << c.rank()
		ranks |= 1 << c.rank()
	}
	// Seven cards can't hold a flush and a full house or four of a kind at once.
	for _, suited := range suits {
		if bits.OnesCount16(suited) >= 5 {
			if high, ok := straightHigh(suited); ok {
				return rate(straightFlush, high)
			}
			return rate(flush, highest(suited, 5)...)
		}
	}
	var quads, trips, pairs []int
	for r := ace; r >= 0; r-- {
		switch counts[r] {
		case 4:
			quads = append(quads, r)
		case 3:
			trips = append(trips, r)
		case 2:
			pairs = append(pairs, r)
		}
	}
	without := func(used ...int) uint16 {
		rest := ranks
		for _, r := range used {
			rest &^= 1 << r
		}
		return rest
	}
	switch {
	case len(quads) > 0:
		return rate(fourOfAKind, append([]int{quads[0]}, highest(without(quads[0]), 1)...)...)
	case len(trips) > 0 && len(trips)+len(pairs) > 1:
		second := -1
		if len(trips) > 1 {
			second = trips[1]
		}
		if len(pairs) > 0 {
			second = max(second, pairs[0])
		}
		return rate(fullHouse, trips[0], second)
	}
	if high, ok := straightHigh(ranks); ok {
		return rate(straight, high)
	}
	switch {
	case len(trips) > 0:
		return rate(threeOfAKind, append([]int{trips[0]}, highest(without(trips[0]), 2)...)...)
	case len(pairs) > 1:
		return rate(twoPair, append([]int{pairs[0], pairs[1]}, highest(without(pairs[0], pairs[1]), 1)...)...)
	case len(pairs) == 1:
		return rate(pair, append([]int{pairs[0]}, highest(without(pairs[0]), 3)...)...)
	}
	return rate(highCard, highest(ranks, 5)...)
}

func rate(c category, ranks ...int) uint32 {
	score := uint32(c)
	for i := range 5 {
		score <<= 4
		if i < len(ranks) {
			score |= uint32(ranks[i])
		}
	}
	return score
}

func highest(ranks uint16, n int) []int {
	top := make([]int, 0, n)
	for r := ace; r >= 0 && len(top) < n; r-- {
		if ranks>>r&1 == 1 {
			top = append(top, r)
		}
	}
	return top
}

func straightHigh(ranks uint16) (int, bool) {
	for high := ace; high > five; high-- {
		if run := uint16(0x1f) << (high - 4); ranks&run == run {
			return high, true
		}
	}
	if wheel := uint16(1<<ace | 0xf); ranks&wheel == wheel {
		return five, true
	}
	return 0, false
}
