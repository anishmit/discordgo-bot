package poker

import (
	"math/rand/v2"
	"os"
	"reflect"
	"strconv"
	"testing"
	"time"
)

// botMatch plays a match between two bots with stack chips each and says who won and how many hands it took.
func botMatch(t *testing.T, levels [2]Level, stack int, rng *rand.Rand) (winner, hands int) {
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
		action, to := Decide(g.View(), levels[seat], rng)
		if err := g.Act(seat, action, to); err != nil {
			t.Fatalf("the %s bot made an illegal move, %d to %d, with options %+v: %v", levels[seat], action, to, g.Options(), err)
		}
	}
	return g.Winner, g.Hands
}

func TestBotMovesAreLegal(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for _, a := range Levels {
		for _, b := range Levels {
			for range 3 {
				botMatch(t, [2]Level{a, b}, 600, rng)
			}
		}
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

func TestBotLevels(t *testing.T) {
	matches, _ := strconv.Atoi(os.Getenv("POKER_BOT_MATCHES"))
	if matches == 0 {
		t.Skip("set POKER_BOT_MATCHES to play the levels against each other")
	}
	for _, pair := range [][2]Level{{Hard, Medium}, {Medium, Easy}, {Hard, Easy}} {
		rng := rand.New(rand.NewPCG(uint64(pair[0]), uint64(pair[1])))
		start := time.Now()
		won, hands := 0, 0
		for n := range matches {
			seats := pair
			if n%2 == 1 {
				seats = [2]Level{pair[1], pair[0]}
			}
			winner, played := botMatch(t, seats, StartingStack, rng)
			if seats[winner] == pair[0] {
				won++
			}
			hands += played
		}
		share := float64(won) / float64(matches)
		t.Logf("%s beat %s in %d of %d matches (%.0f%%), %.1f hands a match, %v", pair[0], pair[1], won, matches, 100*share, float64(hands)/float64(matches), time.Since(start).Round(time.Millisecond))
		if share <= 0.5 {
			t.Errorf("%s should beat %s more often than not", pair[0], pair[1])
		}
	}
}
