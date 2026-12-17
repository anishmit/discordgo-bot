package poker

import (
	"cmp"
	"math"
	"math/rand/v2"
	"slices"
)

// A Level is how well the bot plays.
type Level int

const (
	Easy Level = iota
	Medium
	Hard
)

// Levels are the bot's levels, easiest first.
var Levels = [...]Level{Easy, Medium, Hard}

func (l Level) String() string {
	return [...]string{"easy", "medium", "hard"}[l]
}

// LevelNamed finds the level String gives a name.
func LevelNamed(name string) (Level, bool) {
	for _, l := range Levels {
		if l.String() == name {
			return l, true
		}
	}
	return 0, false
}

// A View is the game as the seat to act sees it: its own cards, the shared cards and the betting, but not the other
// seat's cards. The bot decides from a view, so it knows no more than a player in its seat would.
type View struct {
	Seat, Button int
	Hole         [2]Card
	Board        []Card
	Small, Big   int
	// Pot is every chip put in this hand, this street's bets included. Start is what each seat had as the hand
	// began, Stacks what each has behind, and Bets what each has put in on this street.
	Pot                 int
	Start, Stacks, Bets [2]int
	// Moves are the hand's moves so far, and Past the match's finished hands, oldest first.
	Moves []Move
	Past  []Seen
	Options
}

// Seen is a finished hand as either seat saw it: who had the button, the big blind, the stacks it began with and
// the betting, but not the cards.
type Seen struct {
	Button, Big int
	Start       [2]int
	Moves       []Move
}

// View is the game as the seat to act sees it.
func (g *Game) View() View {
	small, big := g.Blinds()
	v := View{
		Seat: g.ToAct, Button: g.Button, Hole: g.Seats[g.ToAct].Cards, Board: slices.Clone(g.Board),
		Small: small, Big: big, Pot: g.Pot(), Moves: slices.Clone(g.Moves), Options: g.Options(),
	}
	for i, s := range g.Seats {
		// Both seats put the same into the pot on earlier streets, since the part of a bet nobody calls goes back.
		v.Start[i], v.Stacks[i], v.Bets[i] = s.Stack+s.Bet+g.pot/2, s.Stack, s.Bet
	}
	start := g.initial
	for _, r := range g.History {
		v.Past = append(v.Past, Seen{r.Button, r.Big, start, r.Moves})
		start = r.Stacks
	}
	return v
}

// Decide picks the bot's move: an action and, for a bet or raise, the total to bet. rng supplies the chance in its
// mixed decisions, like when it bluffs.
func Decide(v View, level Level, rng *rand.Rand) (Action, int) {
	b := &bot{View: v, level: level, rng: rng, chance: -1}
	if len(v.Board) > 0 {
		return b.postflop()
	}
	return b.preflop()
}

type bot struct {
	View
	level Level
	rng   *rand.Rand
	// chance is the win chance against a random hand, once it's been worked out.
	chance float64
}

// rangeSamples is how many deals the hard bot's win chance against a range is counted over.
const rangeSamples = 1500

func (b *bot) preflop() (Action, int) {
	rank := StartingRank(b.Hole)
	raises := 0
	for _, m := range b.Moves {
		if m.Action == Raise {
			raises++
		}
	}
	switch b.level {
	case Easy:
		return b.easyPreflop(rank)
	case Medium:
		return b.mediumPreflop(rank, raises)
	}
	return b.hardPreflop(rank, raises)
}

func (b *bot) postflop() (Action, int) {
	switch b.level {
	case Easy:
		return b.easyPostflop()
	case Medium:
		return b.mediumPostflop()
	}
	return b.hardPostflop()
}

// The easy bot plays almost every hand, calls whenever its win chance against a random hand comes near the pot
// odds, bets only strong hands and never bluffs.
func (b *bot) easyPreflop(rank float64) (Action, int) {
	switch {
	case len(b.Moves) == 0:
		switch {
		case rank <= 0.08:
			return b.raise(3 * b.Big)
		case rank <= b.near(0.85, 0.05):
			return Call, 0
		}
		return Fold, 0
	case b.Call == 0:
		if rank <= 0.05 {
			return b.raise(3 * b.Big)
		}
		return Check, 0
	case rank <= 0.03:
		return b.reraise(3)
	case b.winChance() >= b.odds()-0.05:
		return Call, 0
	}
	return Fold, 0
}

func (b *bot) easyPostflop() (Action, int) {
	chance := b.winChance()
	switch {
	case b.Call == 0 && chance >= b.near(0.8, 0.03):
		return b.bet(0.5)
	case b.Call == 0:
		return Check, 0
	case chance >= 0.92 && b.sometimes(0.5):
		return b.reraise(2.5)
	case chance >= b.odds()-0.1:
		return Call, 0
	}
	return Fold, 0
}

// The medium bot raises good starting hands and goes all in or folds when short. After the flop it calls when its
// win chance beats the pot odds, taking a little off that chance for every bet the other player has made, and
// bluffs now and then.
func (b *bot) mediumPreflop(rank float64, raises int) (Action, int) {
	short := b.effective() <= 12
	switch {
	case len(b.Moves) == 0:
		switch {
		case short && rank <= b.near(0.45, 0.03):
			return b.allIn()
		case short:
			return Fold, 0
		case rank <= b.near(0.4, 0.03):
			return b.raise(3 * b.Big)
		case rank <= b.near(0.65, 0.03):
			return Call, 0
		}
		return Fold, 0
	case b.Call == 0:
		switch {
		case rank > b.near(0.25, 0.03):
			return Check, 0
		case short:
			return b.allIn()
		}
		return b.raise(4 * b.Big)
	}
	chance, need, committed := b.winChance(), b.odds(), b.committed()
	switch {
	case committed && rank <= 0.1, raises >= 2 && rank <= 0.03:
		return b.allIn()
	case raises == 1 && !committed && rank <= b.near(0.07, 0.02):
		return b.reraise(3)
	case committed && chance-0.08 >= need, !committed && chance-0.06*float64(raises) >= need:
		return Call, 0
	}
	return Fold, 0
}

func (b *bot) mediumPostflop() (Action, int) {
	chance := b.winChance() - 0.07*float64(b.theirBets())
	bluffs := 0.12
	if len(b.Board) == 5 {
		bluffs = 0.05
	}
	switch {
	case b.Call == 0 && chance >= b.near(0.66, 0.03):
		return b.bet(0.6)
	case b.Call == 0 && chance < 0.35 && b.sometimes(bluffs):
		return b.bet(0.5)
	case b.Call == 0:
		return Check, 0
	case chance >= b.near(0.85, 0.03):
		return b.reraise(3)
	case chance >= b.odds()+0.03:
		return Call, 0
	}
	return Fold, 0
}

// The hard bot starts from the push/fold Nash chart with 20 big blinds or less, going all in when that wins more
// than folding against the hands that would call. Deeper, it raises most hands first, and against a raise it works
// out its win chance against the hands the raise stands for, defending at least the minimum defense frequency. After
// the flop it weighs every hand the other player could hold by how well it fits their moves, and plays its win
// chance against that range: betting strong hands, calling when the chance beats the pot odds, and bluffing at a
// steady rate. It adjusts all of it to how often the other player has folded, bet, gone all in and called so far.
func (b *bot) hardPreflop(rank float64, raises int) (Action, int) {
	read := b.read()
	chart, short := PushFoldOf(b.Hole, b.effective())
	switch {
	case len(b.Moves) == 0 && short:
		// Going all in wins the pot when they fold, and its share of both stacks when they call with their best hands.
		calls := guess(read.calls, chart.CallRange, 3)
		stack := float64(min(b.Start[0], b.Start[1]))
		gain := (1-calls)*float64(b.Pot) + calls*(againstTop(b.Hole, calls)*2*stack-stack+float64(b.Bets[b.Seat]))
		if gain > 0 {
			return b.allIn()
		}
		return Fold, 0
	case len(b.Moves) == 0:
		if rank <= b.near(0.7, 0.03) {
			return b.raise(b.Big * 5 / 2)
		}
		return Fold, 0
	case b.Call == 0:
		switch {
		case short && rank <= chart.CallRange:
			return b.allIn()
		case !short && rank <= b.near(0.3, 0.03):
			return b.raise(4 * b.Big)
		}
		return Check, 0
	case b.shoved() && short:
		if againstTop(b.Hole, guess(read.shoves, chart.ShoveRange, 3)) >= b.odds() {
			return Call, 0
		}
		return Fold, 0
	}
	loose := guess(read.opens, 0.55, 4) / 0.55
	chance, need := againstTop(b.Hole, min(b.theirRange(raises, chart, short)*loose, 1)), b.odds()
	if short || b.committed() {
		switch {
		case b.Stacks[1-b.Seat] == 0 || !b.CanRaise:
			if chance >= need {
				return Call, 0
			}
			return Fold, 0
		case chance >= b.allInOdds()-0.04:
			return b.allIn()
		case !b.committed() && chance >= need+0.05:
			return Call, 0
		}
		return Fold, 0
	}
	switch {
	case chance >= b.near(0.6, 0.02):
		return b.reraise(3)
	case chance >= need+0.03 || rank <= b.defend():
		return Call, 0
	}
	return Fold, 0
}

func (b *bot) hardPostflop() (Action, int) {
	read := b.read()
	folds, aggression := guess(read.folds, 0.45, 4), guess(read.aggression, 0.3, 4)
	chance := b.rangeChance(folds, aggression, guess(read.opens, 0.55, 4))
	river := len(b.Board) == 5
	draw := !river && drawing(b.Hole, b.Board)
	// Against a player who rarely folds, bluffs lose and thinner value bets win, and the other way round.
	bluffs := min(max(folds/0.45, 0.25), 1.6)
	value := 0.62 - 0.12*min(max((0.45-folds)/0.45, 0), 1)
	if b.Call == 0 {
		switch {
		case chance >= b.near(value, 0.03):
			if river {
				return b.bet(0.75)
			}
			return b.bet(0.66)
		case draw && b.sometimes(min(0.5*bluffs, 0.8)):
			return b.bet(0.6)
		case chance < 0.45 && b.sometimes(b.bluffs()*bluffs):
			return b.bet(0.5)
		}
		return Check, 0
	}
	implied := 0.0
	if draw && b.Stacks[1-b.Seat] > 0 {
		implied = 0.05
	}
	strong := 0.8
	if river {
		strong = 0.85
	}
	switch {
	case chance >= b.near(strong, 0.03):
		return b.reraise(3)
	case draw && !b.committed() && b.sometimes(0.12):
		return b.reraise(3)
	case chance >= b.odds()-implied:
		return Call, 0
	case aggression > 0.4 && b.winChance() >= float64(b.lastRaise())/float64(b.Pot):
		// Against a player who bets a lot, keep the hands that beat at least alpha of all hands, so folding doesn't
		// hand them a profit with any two cards: the minimum defense frequency.
		return Call, 0
	case b.odds() <= 0.25 && chance >= 0.2:
		return Call, 0
	}
	return Fold, 0
}

// bluffs is how often the hard bot bets a weak hand when nobody has bet: half the time on the flop after making the
// last raise before it, as a continuation bet, and less often otherwise.
func (b *bot) bluffs() float64 {
	if len(b.Board) == 3 && b.raisedLast() {
		return 0.5
	}
	return [...]float64{3: 0.2, 4: 0.18, 5: 0.15}[len(b.Board)]
}

func (b *bot) raisedLast() bool {
	last := -1
	for _, m := range b.Moves {
		if m.Street == Preflop && m.Action == Raise {
			last = m.Seat
		}
	}
	return last == b.Seat
}

// shoved is whether the other seat's first move was going all in for the effective stack.
func (b *bot) shoved() bool {
	return len(b.Moves) == 1 && b.Moves[0].Action == Raise && b.Moves[0].Amount >= min(b.Start[0], b.Start[1])
}

// A read is what the other seat has shown of its play in the match's earlier hands: how often it folded to the
// bot's bets and raises, bet or raised after the flop, raised first as the button, went all in first as the button
// with 20 big blinds or less, and called the bot going all in first.
type read struct {
	folds, aggression, opens, shoves, calls Ratio
}

func (b *bot) read() read {
	var r read
	them := 1 - b.Seat
	for _, h := range b.Past {
		effective := min(h.Start[0], h.Start[1])
		short := float64(effective) <= PushFoldMax*float64(h.Big)
		if len(h.Moves) > 0 {
			first := h.Moves[0]
			shove := first.Action == Raise && first.Amount >= effective
			switch {
			case h.Button == them && short:
				r.shoves.count(shove)
			case h.Button == them:
				r.opens.count(first.Action == Raise)
			case shove && short && len(h.Moves) > 1:
				r.calls.count(h.Moves[1].Action == Call)
			}
		}
		bet, street := false, Preflop
		for _, m := range h.Moves {
			if m.Street != street {
				bet, street = false, m.Street
			}
			aggressive := m.Action == Bet || m.Action == Raise
			if m.Seat == b.Seat {
				bet = aggressive
				continue
			}
			if m.Street > Preflop {
				r.aggression.count(aggressive)
			}
			if bet {
				r.folds.count(m.Action == Fold)
			}
			bet = false
		}
	}
	return r
}

// guess blends how often something has happened with what to expect before seeing any, counted as weight times
// already seen, so one or two hands don't swing it.
func guess(r Ratio, expect, weight float64) float64 {
	return (float64(r.Did) + expect*weight) / (float64(r.Could) + weight)
}

// theirRange is the best share of starting hands the other seat's raise most likely stands for.
func (b *bot) theirRange(raises int, chart PushFold, short bool) float64 {
	allIn := b.Stacks[1-b.Seat] == 0
	switch {
	case raises == 1 && allIn && short:
		return chart.ShoveRange
	case raises == 1 && allIn:
		return 0.2
	case raises == 1:
		return 0.55
	case raises == 2 && allIn:
		return max(chart.CallRange, 0.12)
	case raises == 2:
		return 0.15
	}
	return 0.07
}

// defend is the share of starting hands to keep playing against a raise so it can't profit with any two cards: the
// minimum defense frequency, 1 − alpha, of the hands the bot's own moves still stand for.
func (b *bot) defend() float64 {
	mine := 1.0
	for _, m := range b.Moves {
		if m.Seat == b.Seat && m.Action == Raise {
			mine *= 0.3
		}
	}
	return mine * (1 - float64(b.lastRaise())/float64(b.Pot))
}

// lastRaise is what the other seat's last bet or raise this street added to their bet.
func (b *bot) lastRaise() int {
	var bets [2]int
	street := Street(max(len(b.Board)-2, 0))
	if street == Preflop {
		bets[b.Button], bets[1-b.Button] = b.Small, b.Big
	}
	added := 0
	for _, m := range b.Moves {
		if m.Street != street {
			continue
		}
		switch m.Action {
		case Call:
			bets[m.Seat] += m.Amount
		case Bet, Raise:
			if m.Seat != b.Seat {
				added = m.Amount - bets[m.Seat]
			}
			bets[m.Seat] = m.Amount
		}
	}
	return added
}

// theirBets counts the bets and raises the other seat has made since the flop.
func (b *bot) theirBets() int {
	n := 0
	for _, m := range b.Moves {
		if m.Seat != b.Seat && m.Street > Preflop && (m.Action == Bet || m.Action == Raise) {
			n++
		}
	}
	return n
}

// winChance is the win chance against a random hand, the one the site shows for every move.
func (b *bot) winChance() float64 {
	if b.chance < 0 {
		b.chance = VersusRandom(b.Hole, b.Board).Share()
	}
	return b.chance
}

// rangeChance is the win chance against the hands the other seat's moves point to. Every hand they could hold is
// weighted by how well it fits their moves before the flop, and by how strong it stood on the board each time they
// bet, called or checked. Each sample deals one of those hands by its weight, then the rest of the board. folds and
// aggression are how often they fold to a bet and bet or raise after the flop, and opens how often they raise first
// as the button.
func (b *bot) rangeChance(folds, aggression, opens float64) float64 {
	var dead [52]bool
	for _, c := range slices.Concat(b.Hole[:], b.Board) {
		dead[c] = true
	}
	var combos [][2]Card
	var deck []Card
	for c := range Card(52) {
		if dead[c] {
			continue
		}
		deck = append(deck, c)
		for d := c + 1; d < 52; d++ {
			if !dead[d] {
				combos = append(combos, [2]Card{c, d})
			}
		}
	}
	weights := make([]float64, len(combos))
	for i, c := range combos {
		weights[i] = b.preflopFit(StartingRank(c), opens)
	}
	shown := [...]int{Flop: 3, Turn: 4, River: 5}
	for street := Flop; street <= River && shown[street] <= len(b.Board); street++ {
		var acts []Action
		for _, m := range b.Moves {
			if m.Street == street && m.Seat != b.Seat {
				acts = append(acts, m.Action)
			}
		}
		if len(acts) == 0 {
			continue
		}
		standing := standings(combos, b.Board[:shown[street]])
		for i := range combos {
			for _, a := range acts {
				weights[i] *= fit(a, standing[i], folds, aggression)
			}
		}
	}
	total := 0.0
	for i, w := range weights {
		total += w
		weights[i] = total
	}
	mine, theirs := make([]Card, 7), make([]Card, 7)
	copy(mine, b.Hole[:])
	copy(mine[2:], b.Board)
	known, missing := 2+len(b.Board), 5-len(b.Board)
	var tally Tally
	for range rangeSamples {
		i, _ := slices.BinarySearch(weights, b.rng.Float64()*total)
		other := combos[min(i, len(combos)-1)]
		for n := 0; n < missing; {
			c := deck[b.rng.IntN(len(deck))]
			if c != other[0] && c != other[1] && (n == 0 || c != mine[known]) {
				mine[known+n] = c
				n++
			}
		}
		copy(theirs, other[:])
		copy(theirs[2:], mine[2:])
		tally.add(strength(mine), strength(theirs))
	}
	return tally.Share()
}

// preflopFit is how likely the other seat's moves before the flop were with a starting hand of the given rank,
// given how often they raise first as the button.
func (b *bot) preflopFit(rank, opens float64) float64 {
	raised, called, first := 0, false, -1
	for _, m := range b.Moves {
		if m.Street != Preflop {
			break
		}
		if m.Action == Raise && first < 0 {
			first = m.Seat
		}
		if m.Seat != b.Seat {
			switch m.Action {
			case Raise:
				raised++
			case Call:
				called = true
			}
		}
	}
	top := func(share, rest float64) float64 {
		if rank <= share {
			return 1
		}
		return rest
	}
	switch {
	case raised >= 2:
		return top(0.12, 0.08)
	case raised == 1 && first != b.Seat:
		return top(opens, 0.2)
	case raised == 1:
		return top(0.2, 0.1)
	case called && first == b.Seat:
		return top(0.75, 0.35)
	case rank <= 0.1:
		// Without a raise from them, their best hands are less likely, since they'd usually raise those.
		return 0.5
	}
	return 1
}

// standings ranks every hand the other seat could hold on a board, from 0 for the weakest to 1 for the strongest.
// Before the river a draw to a flush or an open-ended straight counts as at least middling, since it often becomes
// the best hand.
func standings(combos [][2]Card, board []Card) []float64 {
	scores := make([]uint32, len(combos))
	cards := slices.Concat([]Card{0, 0}, board)
	for i, c := range combos {
		cards[0], cards[1] = c[0], c[1]
		scores[i] = strength(cards)
	}
	order := make([]int, len(combos))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(i, j int) int { return cmp.Compare(scores[i], scores[j]) })
	standing := make([]float64, len(combos))
	last := float64(max(len(order)-1, 1))
	for start := 0; start < len(order); {
		end := start
		for end < len(order) && scores[order[end]] == scores[order[start]] {
			end++
		}
		for _, i := range order[start:end] {
			standing[i] = float64(start+end-1) / 2 / last
		}
		start = end
	}
	if len(board) < 5 {
		for i, c := range combos {
			if drawing(c, board) {
				standing[i] = max(standing[i], 0.65)
			}
		}
	}
	return standing
}

// fit is how likely a move is with a hand that stands at s on the board, from 0 for the weakest to 1 for the
// strongest. Bets lean to strong hands with some bluffs, less so from a player who bets a lot, calls lean to
// middling and better hands, less so from a player who rarely folds, and checks lean away from the strongest.
func fit(a Action, s, folds, aggression float64) float64 {
	switch a {
	case Bet, Raise:
		loose := min(max((aggression-0.3)/0.4, 0), 0.75)
		return loose + (1-loose)*(0.2+0.8*s*s)
	case Call:
		return 1 - min(folds/0.45, 1)*0.7*(1-min(1, s/0.6))
	case Check:
		return 1 - 0.5*s*s
	}
	return 1
}

// drawing is whether hole makes four to a flush or an open-ended straight with the board, using its own cards, and
// isn't a straight already.
func drawing(hole [2]Card, board []Card) bool {
	var suits [4]int
	var ranks, boardRanks uint16
	for _, c := range board {
		suits[c.suit()]++
		boardRanks |= 1 << c.rank()
	}
	ranks = boardRanks
	for _, c := range hole {
		suits[c.suit()]++
		ranks |= 1 << c.rank()
	}
	for _, c := range hole {
		if suits[c.suit()] == 4 {
			return true
		}
	}
	if _, ok := straightHigh(ranks); ok {
		return false
	}
	outs := straightOuts(ranks)
	return outs >= 2 && outs > straightOuts(boardRanks)
}

// straightOuts counts the ranks that would complete a straight.
func straightOuts(ranks uint16) int {
	n := 0
	for r := range 13 {
		if ranks>>r&1 == 0 {
			if _, ok := straightHigh(ranks | 1<<r); ok {
				n++
			}
		}
	}
	return n
}

// againstTop is the share of the pot hole wins, all in before the flop, against a hand from the best share of
// starting hands, leaving out the hands that would need its own cards.
func againstTop(hole [2]Card, share float64) float64 {
	preflop.once.Do(loadPreflop)
	k := kindOf(hole)
	var won, all float64
	for j := range kinds {
		combos := preflop.combos[j]
		size := float64(len(combos)) / 1326
		w := min(max((share-StartingRank(combos[0])+size)/size, 0), 1)
		if w == 0 {
			continue
		}
		for _, c := range combos {
			if c[0] != hole[0] && c[0] != hole[1] && c[1] != hole[0] && c[1] != hole[1] {
				won += w * preflop.equity[k][j]
				all += w
			}
		}
	}
	if all == 0 {
		return 0.5
	}
	return won / all
}

func (b *bot) near(x, spread float64) float64 {
	return x + spread*(2*b.rng.Float64()-1)
}

func (b *bot) sometimes(p float64) bool {
	return b.rng.Float64() < p
}

// effective is the smaller stack as the hand began, in big blinds.
func (b *bot) effective() float64 {
	return float64(min(b.Start[0], b.Start[1])) / float64(b.Big)
}

// odds is the pot odds of calling: the share of the pot a call has to win to break even.
func (b *bot) odds() float64 {
	if b.Call == 0 {
		return 0
	}
	prize := b.Pot + b.Call - max(b.Bets[1-b.Seat]-b.Bets[b.Seat]-b.Call, 0)
	return float64(b.Call) / float64(prize)
}

// allInOdds is the share of the pot going all in has to win to break even when it's called.
func (b *bot) allInOdds() float64 {
	me, them := b.Seat, 1-b.Seat
	most := min(b.Stacks[me]+b.Bets[me], b.Stacks[them]+b.Bets[them])
	pot := b.Pot - b.Bets[me] - b.Bets[them] + 2*most
	return float64(most-b.Bets[me]) / float64(pot)
}

// committed is whether calling would leave less behind than half the pot, or the other seat is all in, so the hand
// is as good as played to the end.
func (b *bot) committed() bool {
	left := b.Stacks[b.Seat] - b.Call
	return b.Stacks[1-b.Seat] == 0 || 2*left < b.Pot+b.Call
}

func (b *bot) checkOrCall() (Action, int) {
	if b.Call == 0 {
		return Check, 0
	}
	return Call, 0
}

// raise bets or raises to a total of to, in fives and within what's allowed. A raise that would put in most of what
// can be bet goes all in instead.
func (b *bot) raise(to int) (Action, int) {
	if !b.CanRaise {
		return b.checkOrCall()
	}
	to = (to + 2) / 5 * 5
	if 5*to >= 3*b.MaxRaise {
		return Raise, b.MaxRaise
	}
	return Raise, min(max(to, b.MinRaise), b.MaxRaise)
}

func (b *bot) allIn() (Action, int) {
	if !b.CanRaise {
		return b.checkOrCall()
	}
	return Raise, b.MaxRaise
}

// bet bets a share of the pot.
func (b *bot) bet(share float64) (Action, int) {
	return b.raise(b.Bets[b.Seat] + int(math.Round(share*float64(b.Pot))))
}

// reraise raises to a multiple of the bet it faces.
func (b *bot) reraise(times float64) (Action, int) {
	return b.raise(int(math.Round(times * float64(b.Bets[1-b.Seat]))))
}
