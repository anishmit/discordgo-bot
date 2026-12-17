package poker

import (
	"errors"
	"slices"
)

const (
	StartingStack = 4000
	HandsPerLevel = 20
)

// blindLevels start 200 big blinds deep and rise gently, since deep stacks and slow blinds leave the most to skill.
var blindLevels = [...][2]int{{10, 20}, {15, 30}, {20, 40}, {25, 50}, {30, 60}, {40, 80}, {50, 100}, {60, 120}, {80, 160}, {100, 200},
	{125, 250}, {150, 300}, {200, 400}, {250, 500}, {300, 600}, {400, 800}, {500, 1000}, {600, 1200}, {800, 1600}, {1000, 2000}}

var (
	ErrNotYourTurn = errors.New("it's not your turn")
	ErrIllegal     = errors.New("that move isn't allowed right now")
)

type Street int

const (
	Preflop Street = iota
	Flop
	Turn
	River
)

type Action int

const (
	Fold Action = iota
	Check
	Call
	Bet
	Raise
)

type Move struct {
	Seat   int
	Street Street
	Action Action
	// Amount is what a call adds, or the total a bet or raise makes the seat's bet.
	Amount int
	AllIn  bool
}

type Seat struct {
	Stack int
	Bet   int
	Cards [2]Card
	acted bool
}

type Result struct {
	Number     int
	Small, Big int
	Button     int
	Board      []Card
	Cards      [2][2]Card
	Moves      []Move
	Showdown   bool
	Best       [2]Hand `json:"-"`
	Won        [2]int
	// Stacks are what each seat had once the hand was paid out.
	Stacks [2]int
}

type Options struct {
	Call     int
	CanRaise bool
	MinRaise int
	MaxRaise int
}

// Game is a heads-up no-limit hold'em freezeout. The button posts the small blind, acts first before the
// flop and last after it, and moves every hand. It deals each hand as soon as the last one ends.
type Game struct {
	Seats  [2]Seat
	Button int
	Hands  int
	Street Street
	Board  []Card
	ToAct  int
	Moves  []Move
	Last   *Result
	// History holds every finished hand, oldest first.
	History []*Result
	Winner  int

	pot      int
	minRaise int
	deck     []Card
	shuffle  func() []Card
	// initial is what each seat had as the match began.
	initial [2]int
}

func NewGame(button int) *Game {
	return newGame(button, [2]int{StartingStack, StartingStack}, shuffledDeck)
}

func newGame(button int, stacks [2]int, shuffle func() []Card) *Game {
	g := &Game{Button: button, Winner: -1, shuffle: shuffle, initial: stacks}
	for i, stack := range stacks {
		g.Seats[i].Stack = stack
	}
	g.deal()
	return g
}

func Blinds(level int) (small, big int) {
	blinds := blindLevels[min(level, len(blindLevels)-1)]
	return blinds[0], blinds[1]
}

func (g *Game) Blinds() (small, big int) {
	return Blinds((g.Hands - 1) / HandsPerLevel)
}

func (g *Game) BlindsRose() bool {
	if g.Hands == 1 {
		return false
	}
	_, big := g.Blinds()
	_, before := Blinds((g.Hands - 2) / HandsPerLevel)
	return big > before
}

func (g *Game) Over() bool {
	return g.Winner >= 0
}

func (g *Game) Pot() int {
	return g.pot + g.Seats[0].Bet + g.Seats[1].Bet
}

// Options are for the seat to act. A bet or raise can't go past what the opponent can call.
func (g *Game) Options() Options {
	s, o := g.Seats[g.ToAct], g.Seats[1-g.ToAct]
	opts := Options{Call: max(min(o.Bet-s.Bet, s.Stack), 0)}
	if most := min(s.Bet+s.Stack, o.Bet+o.Stack); most > o.Bet {
		opts.CanRaise = true
		opts.MinRaise = min(o.Bet+g.minRaise, most)
		opts.MaxRaise = most
	}
	return opts
}

// Act takes to, the seat's total bet, for a bet or raise. Bet and Raise both work either way.
func (g *Game) Act(seat int, action Action, to int) error {
	if g.Over() || seat != g.ToAct {
		return ErrNotYourTurn
	}
	o := g.Options()
	legal := false
	switch action {
	case Fold:
		legal = true
	case Check:
		legal = o.Call == 0
	case Call:
		legal = o.Call > 0
	case Bet, Raise:
		legal = o.CanRaise && to >= o.MinRaise && to <= o.MaxRaise
	}
	if !legal {
		return ErrIllegal
	}
	g.act(action, to)
	return nil
}

func (g *Game) Concede(seat int) {
	if !g.Over() {
		g.Winner = 1 - seat
	}
}

func (g *Game) act(action Action, to int) {
	seat := g.ToAct
	s, o := &g.Seats[seat], &g.Seats[1-seat]
	m := Move{Seat: seat, Street: g.Street, Action: action}
	switch action {
	case Fold:
		g.Moves = append(g.Moves, m)
		g.collect()
		r := g.result()
		r.Won[1-seat] = g.pot
		g.finish(r)
		return
	case Call:
		m.Amount = min(o.Bet-s.Bet, s.Stack)
		s.Stack -= m.Amount
		s.Bet += m.Amount
	case Bet, Raise:
		m.Action = Raise
		if o.Bet == 0 {
			m.Action = Bet
		}
		m.Amount = to
		g.minRaise = max(g.minRaise, to-o.Bet)
		s.Stack -= to - s.Bet
		s.Bet = to
		o.acted = false
	}
	s.acted = true
	m.AllIn = s.Stack == 0
	g.Moves = append(g.Moves, m)
	g.next(1 - seat)
}

func (g *Game) next(seat int) {
	for _, s := range [2]int{seat, 1 - seat} {
		if g.needsAction(s) {
			g.ToAct = s
			return
		}
	}
	g.endStreet()
}

func (g *Game) needsAction(seat int) bool {
	s, o := g.Seats[seat], g.Seats[1-seat]
	if s.Stack == 0 {
		return false
	}
	facingBet := s.Bet < o.Bet
	opponentCanRespond := o.Stack > 0
	return facingBet || !s.acted && opponentCanRespond
}

func (g *Game) endStreet() {
	g.collect()
	if g.Street == River || g.Seats[0].Stack == 0 || g.Seats[1].Stack == 0 {
		g.showdown()
		return
	}
	g.Street++
	cards := 1
	if g.Street == Flop {
		cards = 3
	}
	for range cards {
		g.Board = append(g.Board, g.draw())
	}
	g.Seats[0].acted, g.Seats[1].acted = false, false
	_, g.minRaise = g.Blinds()
	g.next(1 - g.Button)
}

// collect gives back the part of a bet that wasn't called, then moves the bets into the pot.
func (g *Game) collect() {
	high, low := &g.Seats[0], &g.Seats[1]
	if high.Bet < low.Bet {
		high, low = low, high
	}
	high.Stack += high.Bet - low.Bet
	g.pot += 2 * low.Bet
	high.Bet, low.Bet = 0, 0
}

func (g *Game) showdown() {
	for len(g.Board) < 5 {
		g.Board = append(g.Board, g.draw())
	}
	r := g.result()
	r.Showdown = true
	for i, s := range g.Seats {
		r.Best[i] = Best(append(slices.Clone(g.Board), s.Cards[:]...))
	}
	switch c := r.Best[0].Compare(r.Best[1]); {
	case c > 0:
		r.Won[0] = g.pot
	case c < 0:
		r.Won[1] = g.pot
	default:
		r.Won[0] = g.pot / 2
		r.Won[1] = g.pot - r.Won[0]
	}
	g.finish(r)
}

func (g *Game) result() *Result {
	small, big := g.Blinds()
	return &Result{
		Number: g.Hands,
		Small:  small,
		Big:    big,
		Button: g.Button,
		Board:  g.Board,
		Cards:  [2][2]Card{g.Seats[0].Cards, g.Seats[1].Cards},
		Moves:  g.Moves,
	}
}

func (g *Game) finish(r *Result) {
	for i, won := range r.Won {
		g.Seats[i].Stack += won
	}
	g.pot = 0
	r.Stacks = [2]int{g.Seats[0].Stack, g.Seats[1].Stack}
	g.Last = r
	g.History = append(g.History, r)
	switch {
	case g.Seats[0].Stack == 0:
		g.Winner = 1
	case g.Seats[1].Stack == 0:
		g.Winner = 0
	default:
		g.Button = 1 - g.Button
		g.deal()
	}
}

func (g *Game) deal() {
	g.Hands++
	g.deck = g.shuffle()
	g.Street, g.Board, g.Moves = Preflop, nil, nil
	for i := range g.Seats {
		g.Seats[i].Cards = [2]Card{g.draw(), g.draw()}
		g.Seats[i].acted = false
	}
	small, big := g.Blinds()
	g.post(g.Button, small)
	g.post(1-g.Button, big)
	g.minRaise = big
	g.next(g.Button)
}

func (g *Game) post(seat, blind int) {
	s := &g.Seats[seat]
	s.Bet = min(blind, s.Stack)
	s.Stack -= s.Bet
}

func (g *Game) draw() Card {
	c := g.deck[0]
	g.deck = g.deck[1:]
	return c
}
