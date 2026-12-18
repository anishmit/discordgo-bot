package poker

import (
	"math/rand/v2"
	"slices"
)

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
	// Moves are the hand's moves so far, and Past finished hands, oldest first: the match's, after any from the
	// other player's earlier matches the bot remembers.
	Moves []Move
	Past  []Seen
	Options
}

// Seen is a finished hand as either seat saw it: who had the button, the big blind, the stacks it began with, the
// betting and the shared cards, and both players' cards if it went to a showdown, where they're turned over.
type Seen struct {
	Button, Big int
	Start       [2]int
	Moves       []Move
	Board       []Card
	// Shown holds each seat's cards when the hand reached a showdown.
	Shown    [2][2]Card
	Showdown bool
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
		v.Past = append(v.Past, SeenOf(r, start))
		start = r.Stacks
	}
	return v
}

// SeenOf is a finished hand as either seat saw it, given the stacks it began with.
func SeenOf(r *Result, start [2]int) Seen {
	s := Seen{Button: r.Button, Big: r.Big, Start: start, Moves: r.Moves, Board: r.Board, Showdown: r.Showdown}
	if r.Showdown {
		s.Shown = r.Cards
	}
	return s
}

// Swapped is the hand with the seats the other way round.
func (s Seen) Swapped() Seen {
	moves := make([]Move, len(s.Moves))
	for i, m := range s.Moves {
		m.Seat = 1 - m.Seat
		moves[i] = m
	}
	s.Button, s.Start, s.Moves = 1-s.Button, [2]int{s.Start[1], s.Start[0]}, moves
	s.Shown = [2][2]Card{s.Shown[1], s.Shown[0]}
	return s
}

// Decide picks the bot's move: an action and, for a bet or raise, the total to bet. rng supplies the chance in its
// mixed decisions, like when it bluffs.
func Decide(v View, rng *rand.Rand) (Action, int) {
	b := &bot{View: v, rng: rng}
	if len(v.Board) > 0 {
		return b.solvedPostflop()
	}
	return b.solvedPreflop()
}

type bot struct {
	View
	rng *rand.Rand
}

// winChance is the win chance against a random hand.
func (b *bot) winChance() float64 {
	return VersusRandom(b.Hole, b.Board).Share()
}

// odds is the pot odds of calling: the share of the pot a call has to win to break even.
func (b *bot) odds() float64 {
	if b.Call == 0 {
		return 0
	}
	prize := b.Pot + b.Call - max(b.Bets[1-b.Seat]-b.Bets[b.Seat]-b.Call, 0)
	return float64(b.Call) / float64(prize)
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
