package poker

import (
	"cmp"
	"math/bits"
	"math/rand/v2"
	"slices"
	"sync"
)

const (
	equitySamples = 2000
	// startingSamples is how many deals rank each kind of starting hand, and headsUpSamples how many boards count
	// two hands against each other before the flop, enough to land within about 0.3 points.
	startingSamples = 20000
	headsUpSamples  = 100000
)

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
	chance := Versus(r.Cards[0], r.Cards[1], r.Board[:[...]int{0, 3, 4}[street]]).Share()
	return AllIn{street, [2]float64{chance, 1 - chance}}, true
}

// A Tally counts how a hand did over the deals counted: every way the cards still to come can fall, or a sample
// of them.
type Tally struct {
	Wins, Splits, Deals int
	Sampled             bool
}

// Share is the part of the pot the hand wins on average, counting a split as half.
func (t Tally) Share() float64 {
	return (float64(t.Wins) + float64(t.Splits)/2) / float64(t.Deals)
}

var headsUp = struct {
	sync.Mutex
	tallies map[[4]Card]Tally
}{tallies: map[[4]Card]Tally{}}

// Versus counts how often hole beats other once the board is dealt out. From the flop on it deals every way the
// board can finish, and before the flop it samples boards, seeded by the cards so a hand always gets the same
// count.
func Versus(hole, other [2]Card, board []Card) Tally {
	if len(board) > 0 {
		return versus(hole, other, board, equitySamples)
	}
	key := [4]Card{hole[0], hole[1], other[0], other[1]}
	headsUp.Lock()
	t, ok := headsUp.tallies[key]
	headsUp.Unlock()
	if ok {
		return t
	}
	t = versus(hole, other, nil, headsUpSamples)
	headsUp.Lock()
	headsUp.tallies[key] = t
	headsUp.tallies[[4]Card{other[0], other[1], hole[0], hole[1]}] = Tally{Wins: t.Deals - t.Wins - t.Splits, Splits: t.Splits, Deals: t.Deals, Sampled: true}
	headsUp.Unlock()
	return t
}

func versus(hole, other [2]Card, board []Card, samples int) Tally {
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
	var seed uint64
	for _, c := range slices.Concat(hole[:], other[:], board) {
		seed = seed*53 + uint64(c) + 1
	}
	rng := rand.New(rand.NewPCG(seed, seed))
	var tally Tally
	compare := func() {
		copy(theirs[2+rest:], mine[2+rest:])
		tally.add(strength(mine), strength(theirs))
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
		tally.Sampled = true
		for range samples {
			for k := range 5 - rest {
				j := k + rng.IntN(len(deck)-k)
				deck[k], deck[j] = deck[j], deck[k]
				mine[2+rest+k] = deck[k]
			}
			compare()
		}
	}
	return tally
}

// VersusRandom counts how often hole beats two random cards once the board is dealt out, over sampled deals
// seeded by the known cards so the same spot always gets the same count.
func VersusRandom(hole [2]Card, board []Card) Tally {
	return versusRandom(hole, board, equitySamples)
}

func versusRandom(hole [2]Card, board []Card, samples int) Tally {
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
	tally := Tally{Sampled: true}
	for range samples {
		for k := range 2 + missing {
			j := k + rng.IntN(len(deck)-k)
			deck[k], deck[j] = deck[j], deck[k]
		}
		copy(theirs, deck[:2])
		copy(mine[2+len(board):], deck[2:2+missing])
		copy(theirs[2+len(board):], deck[2:2+missing])
		tally.add(strength(mine), strength(theirs))
	}
	return tally
}

var (
	startingOnce  sync.Once
	startingRanks [13][13]float64
)

// StartingRank is the share of the 1,326 possible starting hands at least as strong as hole, ranking the 169 kinds
// of starting hand by their equity against a random hand.
func StartingRank(hole [2]Card) float64 {
	startingOnce.Do(rankStartingHands)
	high, low := hole[0].rank(), hole[1].rank()
	if high < low {
		high, low = low, high
	}
	if hole[0].suit() == hole[1].suit() {
		return startingRanks[high][low]
	}
	return startingRanks[low][high]
}

// rankStartingHands fills a 13 by 13 grid of starting hands, pairs on the diagonal, suited hands above it and
// offsuit hands below, with the share of starting hands each is at least as strong as.
func rankStartingHands() {
	type kind struct {
		high, low, combos int
		equity            float64
	}
	var kinds []kind
	for high := range 13 {
		for low := range 13 {
			hole, combos := [2]Card{Card(high * 4), Card(low*4 + 1)}, 12
			switch {
			case high == low:
				combos = 6
			case high > low:
				hole[1], combos = Card(low*4), 4
			}
			kinds = append(kinds, kind{high, low, combos, versusRandom(hole, nil, startingSamples).Share()})
		}
	}
	slices.SortFunc(kinds, func(a, b kind) int { return cmp.Compare(b.equity, a.equity) })
	total := 0
	for _, k := range kinds {
		total += k.combos
		startingRanks[k.high][k.low] = float64(total) / 1326
	}
}

// Outs counts the cards the next street can bring that would put hole ahead of other, when hole is behind on the
// flop or the turn, out of every card that can come. It's none of none otherwise.
func Outs(hole, other [2]Card, board []Card) (outs, unseen int) {
	if len(board) < 3 || len(board) > 4 {
		return 0, 0
	}
	mine, theirs := slices.Concat(hole[:], board, []Card{0}), slices.Concat(other[:], board, []Card{0})
	if strength(mine[:len(mine)-1]) >= strength(theirs[:len(theirs)-1]) {
		return 0, 0
	}
	var used [52]bool
	for _, c := range slices.Concat(hole[:], other[:], board) {
		used[c] = true
	}
	for c := range Card(52) {
		if used[c] {
			continue
		}
		unseen++
		mine[len(mine)-1], theirs[len(theirs)-1] = c, c
		if strength(mine) > strength(theirs) {
			outs++
		}
	}
	return outs, unseen
}

func (t *Tally) add(mine, theirs uint32) {
	t.Deals++
	switch {
	case mine > theirs:
		t.Wins++
	case mine == theirs:
		t.Splits++
	}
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
