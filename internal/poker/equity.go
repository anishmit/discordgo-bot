package poker

import (
	"math/bits"
	"math/rand/v2"
	"slices"
)

const equitySamples = 2000

// AllIn is a hand whose chips all went in before the river, and each seat's chance of winning at that moment.
type AllIn struct {
	Street  Street
	Chances [2]float64
}

// AllInOf finds when a hand that went to showdown had all its chips in before the board was out. Trackers take
// the luck out of winnings with these: a seat should win its chance's share of the pot.
func AllInOf(r *Result) (AllIn, bool) {
	street := Preflop
	if n := len(r.Moves); n > 0 {
		street = r.Moves[n-1].Street
	}
	if !r.Showdown || street == River {
		return AllIn{}, false
	}
	chance := Equity(r.Cards[0], r.Cards[1], r.Board[:[...]int{0, 3, 4}[street]])
	return AllIn{street, [2]float64{chance, 1 - chance}}, true
}

// Equity is how often hole beats other once the board is dealt out, counting a split as half. From the flop on
// it deals every way the board can finish, and before the flop it samples boards.
func Equity(hole, other [2]Card, board []Card) float64 {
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
	// Sampling is seeded by the cards, so a hand always gets the same chances.
	var seed uint64
	for _, c := range slices.Concat(hole[:], other[:], board) {
		seed = seed*53 + uint64(c) + 1
	}
	rng := rand.New(rand.NewPCG(seed, seed))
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
				j := k + rng.IntN(len(deck)-k)
				deck[k], deck[j] = deck[j], deck[k]
				mine[2+rest+k] = deck[k]
			}
			compare()
		}
	}
	return won / float64(deals)
}

// Chance is how often hole wins against two random cards once the board is dealt out, counting a split as half.
// It samples the other cards, seeded by the known ones so the same spot always gets the same answer.
func Chance(hole [2]Card, board []Card) float64 {
	var used [52]bool
	var seed uint64
	for _, c := range slices.Concat(hole[:], board) {
		used[c] = true
		seed = seed*53 + uint64(c) + 1
	}
	deck := make([]Card, 0, 52)
	for c := range Card(52) {
		if !used[c] {
			deck = append(deck, c)
		}
	}
	rng := rand.New(rand.NewPCG(seed, seed))
	mine, theirs := make([]Card, 7), make([]Card, 7)
	copy(mine, hole[:])
	copy(mine[2:], board)
	copy(theirs[2:], board)
	missing := 5 - len(board)
	won := 0.0
	for range equitySamples {
		for k := range 2 + missing {
			j := k + rng.IntN(len(deck)-k)
			deck[k], deck[j] = deck[j], deck[k]
		}
		copy(theirs, deck[:2])
		copy(mine[2+len(board):], deck[2:2+missing])
		copy(theirs[2+len(board):], deck[2:2+missing])
		switch a, b := strength(mine), strength(theirs); {
		case a > b:
			won++
		case a == b:
			won += 0.5
		}
	}
	return won / equitySamples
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
