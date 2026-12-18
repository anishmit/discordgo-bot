package poker

import (
	"math/rand/v2"
	"reflect"
	"testing"
)

// botMatch plays the bot against itself with stack chips each and says who won and how many hands it took.
func botMatch(t *testing.T, stack int, rng *rand.Rand) (winner, hands int) {
	t.Helper()
	g := newGame(rng.IntN(2), [2]int{stack, stack}, func() []Card {
		deck := make([]Card, 52)
		for i, n := range rng.Perm(52) {
			deck[i] = Card(n)
		}
		return deck
	})
	for moves := 0; !g.Over(); moves++ {
		if moves > 5000 {
			t.Fatal("the match never ended")
		}
		seat := g.ToAct
		action, to := Decide(g.View(), rng)
		if err := g.Act(seat, action, to); err != nil {
			t.Fatalf("the bot made an illegal move, %d to %d, with options %+v: %v", action, to, g.Options(), err)
		}
	}
	return g.Winner, g.Hands
}

func TestBotMovesAreLegal(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for range 4 {
		botMatch(t, 600, rng)
	}
}

func TestBotSeesOnlyItsOwnCards(t *testing.T) {
	g := stackedGame(t, 0, [2]int{StartingStack, StartingStack}, "As Ah Kd Kc 2s 7h 9d Jc Qs")
	mustAct(t, g, 0, Call, 0)
	mustAct(t, g, 1, Check, 0)
	before := g.View()
	g.Seats[0].Cards = [2]Card(parseCards(t, "3c 4d"))
	if after := g.View(); !reflect.DeepEqual(before, after) || before.Hole != [2]Card(parseCards(t, "Kd Kc")) {
		t.Fatalf("the big blind's view should hold only its own cards: %+v / %+v", before, after)
	}
}

// folder is a history of a player in seat 0 who folds to every all in and every bet: the kind of read that once
// had the bot going all in for 200 big blinds with nothing.
func folder() []Seen {
	var past []Seen
	for i := range 60 {
		if i%2 == 0 {
			past = append(past, Seen{Button: 0, Big: 20, Start: [2]int{4000, 4000}, Moves: []Move{
				{Seat: 0, Street: Preflop, Action: Call, Amount: 10},
				{Seat: 1, Street: Preflop, Action: Raise, Amount: 4000, AllIn: true},
				{Seat: 0, Street: Preflop, Action: Fold},
			}})
			continue
		}
		past = append(past, Seen{Button: 1, Big: 20, Start: [2]int{4000, 4000}, Moves: []Move{
			{Seat: 1, Street: Preflop, Action: Call, Amount: 10},
			{Seat: 0, Street: Preflop, Action: Check},
			{Seat: 0, Street: Flop, Action: Check},
			{Seat: 1, Street: Flop, Action: Bet, Amount: 3960, AllIn: true},
			{Seat: 0, Street: Flop, Action: Fold},
		}})
	}
	return past
}

// TestBotDoesNotRiskItsStackForThePot plays spots from real matches where the bot went all in for a hundred
// times the pot with a weak hand, and checks it now bets no more than a sane share of the pot.
func TestBotDoesNotRiskItsStackForThePot(t *testing.T) {
	spots := []struct {
		name   string
		button int
		deck   string
		moves  func(g *Game)
		most   float64
	}{
		{"five-two after a limp", 0, "Ks 3s 5c 2c 7d 8d 9h Th Jh", func(g *Game) {
			mustAct(t, g, 0, Call, 0)
		}, 2},
		{"king high on the river", 1, "5s 2d Kh 6c 3d 9h 8h As 3h", func(g *Game) {
			mustAct(t, g, 1, Call, 0)
			mustAct(t, g, 0, Check, 0)
			for g.Street < River {
				mustAct(t, g, 0, Check, 0)
				mustAct(t, g, 1, Check, 0)
			}
			mustAct(t, g, 0, Check, 0)
		}, 3},
		{"ace high on the flop", 1, "3s 6d Ah Td 7s Ks Qc 2d 2h", func(g *Game) {
			mustAct(t, g, 1, Call, 0)
			mustAct(t, g, 0, Check, 0)
			mustAct(t, g, 0, Check, 0)
		}, 1.5},
	}
	for _, s := range spots {
		g := stackedGame(t, s.button, [2]int{StartingStack, StartingStack}, s.deck)
		s.moves(g)
		v := g.View()
		if v.Seat != 1 {
			t.Fatalf("%s: seat %d to act, want the bot in seat 1", s.name, v.Seat)
		}
		v.Past = folder()
		for seed := range 20 {
			action, to := Decide(v, rand.New(rand.NewPCG(uint64(seed), 1)))
			if action != Bet && action != Raise {
				continue
			}
			if put := float64(to - v.Bets[v.Seat]); put > s.most*float64(v.Pot) {
				t.Errorf("%s: the bot put in %v with %d in the pot", s.name, put, v.Pot)
				break
			}
		}
	}
}

func TestBluffing(t *testing.T) {
	for _, c := range []struct {
		hole, board string
		want        bool
	}{
		{"As Kd", "7c 8h 2s", true},
		{"As Kd", "Ac 8h 2s", false},
		{"5s 5d", "Ac Kh Qs", false},
		{"As 2s", "7s 8s 2d", false},
		{"As 3s", "7s 8s Jd", false},
		{"9c 6d", "7s 8h 2d", false},
		{"Tc 6d", "7s 8h 2d", true},
		{"Kc Qd", "7s 8h 2d 3c 4h", true},
		{"6c Qd", "7s 8h 9d 3c 4h", true},
		{"6c 5d", "7s 8h 9d 3c Kh", false},
		{"As 3s", "7s 8s Jd 4c 2h", true},
		{"6s 5d", "7s 8s Jd 4c 2h", false},
		{"As 3d", "7s 8s Js 4s 2s", false},
		{"Kd 3d", "7s 8s Js 4s 2s", true},
		{"9s 3d", "7s 8s Js 4s 2s", false},
	} {
		hole := parseCards(t, c.hole)
		if got := bluffing([2]Card(hole), parseCards(t, c.board)); got != c.want {
			t.Errorf("bluffing(%s on %s) = %v, want %v", c.hole, c.board, got, c.want)
		}
	}
}

// TestReadLearnsFromShowdowns checks the read counts the bluffs a player showed at showdowns and how often they
// fold to big bets.
func TestReadLearnsFromShowdowns(t *testing.T) {
	board := parseCards(t, "Kd 7s 2h 9c 4d")
	hand := func(hole string, folds bool) Seen {
		s := Seen{Button: 1, Big: 20, Start: [2]int{4000, 4000}, Board: board, Moves: []Move{
			{Seat: 1, Street: Preflop, Action: Call, Amount: 10},
			{Seat: 0, Street: Preflop, Action: Check},
			{Seat: 0, Street: Flop, Action: Bet, Amount: 20},
			{Seat: 1, Street: Flop, Action: Call, Amount: 20},
			{Seat: 0, Street: Turn, Action: Check},
			{Seat: 1, Street: Turn, Action: Bet, Amount: 160},
		}}
		if folds {
			s.Moves = append(s.Moves, Move{Seat: 0, Street: Turn, Action: Fold})
			return s
		}
		s.Moves = append(s.Moves, Move{Seat: 0, Street: Turn, Action: Call, Amount: 160}, Move{Seat: 0, Street: River, Action: Check}, Move{Seat: 1, Street: River, Action: Check})
		s.Showdown, s.Shown = true, [2][2]Card{[2]Card(parseCards(t, hole)), [2]Card(parseCards(t, "Ac Ad"))}
		return s
	}
	var honest, bluffer, folder []Seen
	for range 20 {
		honest = append(honest, hand("Kc Qc", false))
		bluffer = append(bluffer, hand("6c 5c", false))
		folder = append(folder, hand("", true))
	}
	h, b, f := postflopReadOf(honest, 0), postflopReadOf(bluffer, 0), postflopReadOf(folder, 0)
	if h.bluffShare(Bet) >= 0.1 || b.bluffShare(Bet) <= 0.6 {
		t.Errorf("bluff shares %.2f for a player who showed only value and %.2f for one who showed only bluffs", h.bluffShare(Bet), b.bluffShare(Bet))
	}
	if f.foldsTo(2) <= h.foldsTo(2)+0.3 {
		t.Errorf("folds to a big bet %.2f for a player who always folded, %.2f for one who always called", f.foldsTo(2), h.foldsTo(2))
	}
}
