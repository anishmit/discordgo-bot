package poker

import (
	"cmp"
	"encoding/json"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func parseCards(t *testing.T, text string) []Card {
	t.Helper()
	var cards []Card
	for _, field := range strings.Fields(text) {
		rank := strings.Index("23456789TJQKA", field[:1])
		suit := strings.Index("shdc", field[1:])
		if len(field) != 2 || rank < 0 || suit < 0 {
			t.Fatalf("bad card %q", field)
		}
		cards = append(cards, newCard(rank, suit))
	}
	return cards
}

// Each hand is dealt from the next deck: the first seat's two cards, the second seat's two, then the board.
func stackedGame(t *testing.T, button int, stacks [2]int, decks ...string) *Game {
	t.Helper()
	dealt := 0
	return newGame(button, stacks, func() []Card {
		if dealt == len(decks) {
			return shuffledDeck()
		}
		dealt++
		return parseCards(t, decks[dealt-1])
	})
}

func chips(g *Game, seat int) int {
	return g.Seats[seat].Stack + g.Seats[seat].Bet
}

func mustAct(t *testing.T, g *Game, seat int, action Action, to int) {
	t.Helper()
	if err := g.Act(seat, action, to); err != nil {
		t.Fatalf("seat %d action %d to %d: %v", seat, action, to, err)
	}
}

func TestBest(t *testing.T) {
	tests := []struct {
		cards, want, best string
	}{
		{"As Ks Qs Js Ts 2d 3c", "a royal flush", "As Ks Qs Js Ts"},
		{"5h 4h 3h 2h Ah Kd Kc", "a straight flush, five high", "5h 4h 3h 2h Ah"},
		{"9c 9d 9h 9s 2c 2d Ac", "four of a kind, nines", "9c 9d 9h 9s Ac"},
		{"Kc Kd Kh 7s 7c 7d 2c", "a full house, kings full of sevens", "Kc Kd Kh 7s 7c"},
		{"Ah 9h 7h 4h 2h Kh 3c", "a flush, ace high", "Ah Kh 9h 7h 4h"},
		{"Ts 9d 8c 7h 6s 5d 2c", "a straight, ten high", "Ts 9d 8c 7h 6s"},
		{"Ad 2c 3h 4s 5d Kc Kd", "a straight, five high", "5d 4s 3h 2c Ad"},
		{"5c 5d 5h Ac Kd 9s 2c", "three of a kind, fives", "5c 5d 5h Ac Kd"},
		{"Kc Kd 7s 7c 3d 3h Ah", "two pair, kings and sevens", "Kc Kd 7s 7c Ah"},
		{"Jc Jd 9s 7c 4d 3h 2h", "a pair of jacks", "Jc Jd 9s 7c 4d"},
		{"Ac Qd 9s 7c 4d 3h 2h", "ace high", "Ac Qd 9s 7c 4d"},
		{"6c 6d 6h Ks Kd", "a full house, sixes full of kings", "6c 6d 6h Ks Kd"},
	}
	for _, test := range tests {
		h := Best(parseCards(t, test.cards))
		if got := h.String(); got != test.want {
			t.Errorf("Best(%s) = %q, want %q", test.cards, got, test.want)
		}
		for i, c := range parseCards(t, test.best) {
			if h.cards[i].rank() != c.rank() {
				t.Errorf("Best(%s) chose %v, want %s", test.cards, h.cards, test.best)
				break
			}
		}
	}
}

func TestDescribe(t *testing.T) {
	tests := []struct{ hole, board, want string }{
		{"As Kd", "", "ace-king offsuit"},
		{"7h Ah", "", "ace-seven suited"},
		{"9c 9d", "", "a pair of nines"},
		{"As Kd", "Ah 7c 2d", "a pair of aces"},
	}
	for _, test := range tests {
		if got := Describe([2]Card(parseCards(t, test.hole)), parseCards(t, test.board)); got != test.want {
			t.Errorf("Describe(%s, %s) = %q, want %q", test.hole, test.board, got, test.want)
		}
	}
	if rank, suit := parseCards(t, "Th")[0].Face(); rank != "10" || suit != "h" {
		t.Errorf("Face() = %q, %q", rank, suit)
	}
}

func TestCardJSON(t *testing.T) {
	board := parseCards(t, "Th As 2c")
	data, err := json.Marshal(board)
	if err != nil || string(data) != `["10h","As","2c"]` {
		t.Fatalf("marshaled %s, %v", data, err)
	}
	var back []Card
	if err := json.Unmarshal(data, &back); err != nil || !slices.Equal(back, board) {
		t.Fatalf("unmarshaled %v, %v", back, err)
	}
	if err := json.Unmarshal([]byte(`["1x"]`), &back); err == nil {
		t.Fatal("a bad card should fail")
	}
}

func TestCompare(t *testing.T) {
	tests := []struct {
		a, b   string
		want   int
		kicker string
	}{
		{"Kc Kd Ah 9s 7c 4d 2h", "Ks Kh Qh 9d 7s 4c 2s", 1, "ace kicker"},
		{"Ad 2c 3h 4s 5d Kc Qd", "6d 2s 3d 4c 5h Kh Qc", -1, ""},
		{"Ah 9h 7h 4h 2h Kd Qc", "Ts 9d 8c 7c 6s 5d 2c", 1, ""},
		{"As Ks Qs Js Ts 2d 3c", "As Ks Qs Js Ts 4d 5c", 0, ""},
		{"Kc Kd 7s 7c 3d 3h Ah", "Kh Ks 7d 7h 3c 3s Qh", 1, "ace kicker"},
		{"Ah Kh 9h 7h 4h 2c 3c", "Ah Qh 9h 7h 4h 2c 3c", 1, "king kicker"},
	}
	for _, test := range tests {
		a, b := Best(parseCards(t, test.a)), Best(parseCards(t, test.b))
		if got := a.Compare(b); got != test.want {
			t.Errorf("%s vs %s = %d, want %d", test.a, test.b, got, test.want)
		}
		if got := a.Kicker(b); got != test.kicker {
			t.Errorf("%s kicker over %s = %q, want %q", test.a, test.b, got, test.kicker)
		}
	}
}

func TestBettingOrder(t *testing.T) {
	g := stackedGame(t, 0, [2]int{1000, 1000}, "As Ad Kc Kd 2h 7c 9s 3d 4h")
	if g.Seats[0].Bet != 10 || g.Seats[1].Bet != 20 || g.ToAct != 0 {
		t.Fatalf("the button should post 10 and act first, the big blind post 20: %+v, to act %d", g.Seats, g.ToAct)
	}
	if o := g.Options(); o.Call != 10 || o.MinRaise != 40 || o.MaxRaise != 1000 {
		t.Fatalf("button options %+v", o)
	}
	mustAct(t, g, 0, Call, 0)
	if g.ToAct != 1 || g.Street != Preflop {
		t.Fatalf("the big blind should get the option after a limp")
	}
	if o := g.Options(); o.Call != 0 || o.MinRaise != 40 {
		t.Fatalf("big blind options %+v", o)
	}
	mustAct(t, g, 1, Check, 0)
	for _, street := range []Street{Flop, Turn, River} {
		if g.Street != street || g.ToAct != 1 {
			t.Fatalf("street %d should start with the big blind, got street %d seat %d", street, g.Street, g.ToAct)
		}
		mustAct(t, g, 1, Check, 0)
		mustAct(t, g, 0, Check, 0)
	}
	if g.Last == nil || !g.Last.Showdown || g.Last.Won[0] != 40 {
		t.Fatalf("aces should win the 40 chip pot at showdown: %+v", g.Last)
	}
	if g.Hands != 2 || g.Button != 1 || g.ToAct != 1 || chips(g, 0) != 1020 || chips(g, 1) != 980 {
		t.Fatalf("the next hand should move the button: %+v", g)
	}
}

func TestRaiseSizes(t *testing.T) {
	g := stackedGame(t, 0, [2]int{1000, 1000}, "As Ad Kc Kd 2h 7c 9s 3d 4h")
	mustAct(t, g, 0, Call, 0)
	mustAct(t, g, 1, Check, 0)
	if o := g.Options(); o.MinRaise != 20 {
		t.Fatalf("the smallest flop bet should be the big blind, got %d", o.MinRaise)
	}
	mustAct(t, g, 1, Bet, 60)
	if o := g.Options(); o.Call != 60 || o.MinRaise != 120 {
		t.Fatalf("facing a 60 bet: %+v", o)
	}
	if err := g.Act(0, Raise, 119); err != ErrIllegal {
		t.Fatalf("a raise to 119 should be too small, got %v", err)
	}
	mustAct(t, g, 0, Raise, 200)
	if o := g.Options(); o.Call != 140 || o.MinRaise != 340 {
		t.Fatalf("facing a raise to 200: %+v", o)
	}
	if m := g.Moves[len(g.Moves)-1]; m.Action != Raise || m.Amount != 200 {
		t.Fatalf("last move %+v", m)
	}
	if err := g.Act(0, Check, 0); err != ErrNotYourTurn {
		t.Fatalf("acting out of turn should fail, got %v", err)
	}
}

func TestRaisesStopAtWhatTheOpponentCanCall(t *testing.T) {
	g := stackedGame(t, 0, [2]int{1500, 500}, "As Ad Kc Kd 2h 7c 9s 3d 4h")
	if o := g.Options(); o.MaxRaise != 500 {
		t.Fatalf("the most the button can raise to is 500, got %d", o.MaxRaise)
	}
	mustAct(t, g, 0, Raise, 500)
	if o := g.Options(); o.Call != 480 || o.CanRaise {
		t.Fatalf("the big blind can only call or fold: %+v", o)
	}
	mustAct(t, g, 1, Call, 0)
	if !g.Over() || g.Winner != 0 || g.Seats[0].Stack != 2000 || len(g.Last.Board) != 5 {
		t.Fatalf("aces should win the match after the board runs out: %+v", g)
	}
}

func TestFoldReturnsTheUncalledBet(t *testing.T) {
	g := stackedGame(t, 0, [2]int{1000, 1000}, "As Ad Kc Kd 2h 7c 9s 3d 4h")
	mustAct(t, g, 0, Raise, 60)
	mustAct(t, g, 1, Fold, 0)
	if g.Last.Showdown || g.Last.Won[0] != 40 || chips(g, 0) != 1020 || chips(g, 1) != 980 {
		t.Fatalf("the raiser should win the 40 chips in the middle: %+v %+v", g.Last, g.Seats)
	}
}

func TestShortStackedBlinds(t *testing.T) {
	g := stackedGame(t, 0, [2]int{5, 1995}, "Kc Kd As Ad 2h 7c 9s 3d 4h")
	if !g.Over() || g.Winner != 1 || g.Last.Won[1] != 10 || g.Seats[1].Stack != 2000 {
		t.Fatalf("a small blind all in for 5 should play for a 10 chip pot without anyone acting: %+v %+v", g.Last, g.Seats)
	}

	g = stackedGame(t, 0, [2]int{1000, 15}, "Kc Kd As Ad 2h 7c 9s 3d 4h")
	if o := g.Options(); g.ToAct != 0 || o.Call != 5 || o.CanRaise {
		t.Fatalf("the button can only call the short big blind or fold: %+v", o)
	}
	mustAct(t, g, 0, Call, 0)
	if g.Over() || g.Hands != 2 || g.Last.Won[1] != 30 || chips(g, 1) != 30 || chips(g, 0) != 985 {
		t.Fatalf("the short stack's aces should double up: %+v %+v", g.Last, g.Seats)
	}
}

func TestSplitPot(t *testing.T) {
	g := stackedGame(t, 0, [2]int{1000, 1000}, "2c 3d 2d 3c As Ks Qs Js Ts")
	mustAct(t, g, 0, Raise, 1000)
	mustAct(t, g, 1, Call, 0)
	if g.Over() || g.Last.Won != [2]int{1000, 1000} || chips(g, 0) != 1000 || chips(g, 1) != 1000 {
		t.Fatalf("the board's royal flush should split the pot: %+v %+v", g.Last, g.Seats)
	}
}

// statsOf adds up every finished hand of g for each seat.
func statsOf(g *Game) [2]Stats {
	var stats [2]Stats
	start := [2]int{chips(g, 0), chips(g, 1)}
	if len(g.History) > 0 {
		start = [2]int{(g.History[0].Stacks[0] + g.History[0].Stacks[1]) / 2, (g.History[0].Stacks[0] + g.History[0].Stacks[1]) / 2}
	}
	for _, r := range g.History {
		for seat := range stats {
			stats[seat].Add(r, seat, start)
		}
		start = r.Stacks
	}
	return stats
}

func TestStats(t *testing.T) {
	g := stackedGame(t, 0, [2]int{1000, 1000},
		"2c 3d 4h 5s 9c 9d 9h 9s Ks",
		"2d 3h 4s 5c Jc Jd Jh Qs Ks",
		"2h 3s 4c 5d Tc Td Th Js Qd")
	// Hand 1: the button limps, the big blind raises, the button 3-bets, the big blind folds.
	mustAct(t, g, 0, Call, 0)
	mustAct(t, g, 1, Raise, 60)
	mustAct(t, g, 0, Raise, 180)
	mustAct(t, g, 1, Fold, 0)
	// Hand 2: the button opens, the big blind calls and donk bets the flop, the button folds.
	mustAct(t, g, 1, Raise, 60)
	mustAct(t, g, 0, Call, 0)
	mustAct(t, g, 0, Bet, 100)
	mustAct(t, g, 1, Fold, 0)
	// Hand 3: the button opens and c-bets, the big blind check-raises, the button folds.
	mustAct(t, g, 0, Raise, 60)
	mustAct(t, g, 1, Call, 0)
	mustAct(t, g, 1, Check, 0)
	mustAct(t, g, 0, Bet, 80)
	mustAct(t, g, 1, Raise, 240)
	mustAct(t, g, 0, Fold, 0)

	stats := statsOf(g)
	r := func(did, could int) Ratio { return Ratio{did, could} }
	want := [2]Stats{
		{
			Hands: 3, Won: -1, AllInWon: -1, NoShowdownWon: -1, WonSquares: 67, AllInSquares: 67,
			ButtonHands: 2, BlindHands: 1, ButtonWon: -4, BlindWon: 3, ButtonSquares: 58, BlindSquares: 9,
			VPIP: r(3, 3), PFR: r(2, 3), ThreeBet: r(1, 2), Steal: r(1, 2), FoldToSteal: r(0, 1), CallSteal: r(1, 1), Limp: r(1, 2),
			LimpFold: r(0, 1), LimpCall: r(0, 1), LimpRaise: r(1, 1),
			CBet: r(1, 1), DonkBet: r(1, 1), FoldToCheckRaise: r(1, 1), WTSD: r(0, 2), WWSF: r(1, 2), FlopAggression: r(2, 3),
			Bets: 2, Folds: 1,
		},
		{
			Hands: 3, Won: 1, AllInWon: 1, NoShowdownWon: 1, WonSquares: 67, AllInSquares: 67,
			ButtonHands: 1, BlindHands: 2, ButtonWon: -3, BlindWon: 4, ButtonSquares: 9, BlindSquares: 58,
			VPIP: r(3, 3), PFR: r(2, 3), ThreeBet: r(0, 1), FoldToThreeBet: r(1, 1), FourBet: r(0, 1), Steal: r(1, 1), FoldToSteal: r(0, 1), CallSteal: r(1, 1), Limp: r(0, 1),
			RaiseLimp:  r(1, 1),
			FoldToCBet: r(0, 1), RaiseCBet: r(1, 1), DonkBet: r(0, 1), FoldToDonk: r(1, 1), RaiseDonk: r(0, 1), CheckRaise: r(1, 1), WTSD: r(0, 2), WWSF: r(1, 2), FlopAggression: r(1, 2),
			Raises: 1, Folds: 1,
		},
	}
	for seat := range stats {
		if stats[seat] != want[seat] {
			t.Errorf("seat %d\n got %+v\nwant %+v", seat, stats[seat], want[seat])
		}
	}
}

func TestSpots(t *testing.T) {
	g := stackedGame(t, 0, [2]int{1000, 1000}, "As Ad Kc Kd 2h 7c 9s 3d 4h")
	mustAct(t, g, 0, Raise, 60)
	mustAct(t, g, 1, Call, 0)
	mustAct(t, g, 1, Bet, 80)
	mustAct(t, g, 0, Fold, 0)
	spots := Spots(g.History[0], [2]int{1000, 1000})
	want := []struct {
		pot, toCall  int
		board        int
		stacks, bets [2]int
	}{
		{30, 10, 0, [2]int{990, 980}, [2]int{10, 20}},
		{80, 40, 0, [2]int{940, 980}, [2]int{60, 20}},
		{120, 0, 3, [2]int{940, 940}, [2]int{}},
		{200, 80, 3, [2]int{940, 860}, [2]int{0, 80}},
	}
	if len(spots) != len(want) {
		t.Fatalf("%d spots", len(spots))
	}
	for n, w := range want {
		if s := spots[n]; s.Pot != w.pot || s.ToCall != w.toCall || len(s.Board) != w.board || s.Stacks != w.stacks || s.Bets != w.bets {
			t.Errorf("spot %d: %+v, want %+v", n, s, w)
		}
	}
	if prizes := []int{40, 120, 0, 280}; spots[0].Prize() != prizes[0] || spots[1].Prize() != prizes[1] || spots[3].Prize() != prizes[3] {
		t.Errorf("prizes %d %d %d", spots[0].Prize(), spots[1].Prize(), spots[3].Prize())
	}

	short := stackedGame(t, 0, [2]int{15, 1000}, "As Ad Kc Kd 2h 7c 9s 3d 4h")
	mustAct(t, short, 0, Call, 0)
	if s := Spots(short.History[0], [2]int{15, 1000})[0]; s.ToCall != 5 || s.Prize() != 30 {
		t.Errorf("calling all in for 5 against the big blind plays for 30, not the 5 that goes back: to call %d, prize %d", s.ToCall, s.Prize())
	}

	if aces := VersusRandom([2]Card(parseCards(t, "As Ad")), nil).Share(); aces < 0.82 || aces > 0.88 {
		t.Fatalf("aces should beat a random hand about 85%% of the time, got %.3f", aces)
	}
}

func TestBarrels(t *testing.T) {
	g := stackedGame(t, 0, [2]int{1000, 1000}, "As Ad Kc Kd 2h 7c 9s 3d 4h", "Qs Qd Jc Jd 2h 7c 9s 3d 4h")
	// Hand 1: the button opens and bets every street; the big blind calls the flop and turn, then folds.
	mustAct(t, g, 0, Raise, 60)
	mustAct(t, g, 1, Call, 0)
	for street, bet := range []int{60, 120, 240} {
		mustAct(t, g, 1, Check, 0)
		mustAct(t, g, 0, Bet, bet)
		mustAct(t, g, 1, [...]Action{Call, Call, Fold}[street], 0)
	}
	// Hand 2: the new button opens, the big blind 3-bets, the button 4-bets and the big blind folds.
	mustAct(t, g, 1, Raise, 60)
	mustAct(t, g, 0, Raise, 180)
	mustAct(t, g, 1, Raise, 500)
	mustAct(t, g, 0, Fold, 0)
	stats := statsOf(g)
	if s := stats[0]; s.CBet != (Ratio{1, 1}) || s.TurnCBet != (Ratio{1, 1}) || s.RiverCBet != (Ratio{1, 1}) || s.FoldToFourBet != (Ratio{1, 1}) {
		t.Errorf("the button barrelled every street and folded to a 4-bet: %+v", s)
	}
	if s := stats[1]; s.FoldToCBet != (Ratio{0, 1}) || s.FoldToTurnCBet != (Ratio{0, 1}) || s.FoldToRiverCBet != (Ratio{1, 1}) || s.FourBet != (Ratio{1, 1}) || s.FoldToFourBet != (Ratio{}) {
		t.Errorf("the big blind called two barrels, folded to the third and 4-bet: %+v", s)
	}

	checked := stackedGame(t, 0, [2]int{1000, 1000}, "As Ad Kc Kd 2h 7c 9s 3d 4h")
	mustAct(t, checked, 0, Raise, 60)
	mustAct(t, checked, 1, Call, 0)
	mustAct(t, checked, 1, Check, 0)
	mustAct(t, checked, 0, Bet, 60)
	mustAct(t, checked, 1, Call, 0)
	for range 4 {
		mustAct(t, checked, checked.ToAct, Check, 0)
	}
	if s := statsOf(checked)[0]; s.TurnCBet != (Ratio{0, 1}) || s.RiverCBet != (Ratio{}) {
		t.Errorf("checking the turn after a called c-bet passes up a turn c-bet, and leaves none to make on the river: %+v", s)
	}
}

func TestMoreStats(t *testing.T) {
	g := stackedGame(t, 0, [2]int{1000, 1000})
	// Hand 1: the button opens, the big blind calls, the flop goes check, check, and the big blind probes the turn.
	mustAct(t, g, 0, Raise, 60)
	mustAct(t, g, 1, Call, 0)
	mustAct(t, g, 1, Check, 0)
	mustAct(t, g, 0, Check, 0)
	mustAct(t, g, 1, Bet, 40)
	mustAct(t, g, 0, Fold, 0)
	// Hand 2: the button limps, the big blind raises, the button folds.
	mustAct(t, g, 1, Call, 0)
	mustAct(t, g, 0, Raise, 60)
	mustAct(t, g, 1, Fold, 0)
	// Hand 3: the button opens, the big blind calls and donk bets, the button raises and the big blind folds.
	mustAct(t, g, 0, Raise, 60)
	mustAct(t, g, 1, Call, 0)
	mustAct(t, g, 1, Bet, 40)
	mustAct(t, g, 0, Raise, 120)
	mustAct(t, g, 1, Fold, 0)
	// Hand 4: the button opens and c-bets, the big blind check-raises, the button folds.
	mustAct(t, g, 1, Raise, 60)
	mustAct(t, g, 0, Call, 0)
	mustAct(t, g, 0, Check, 0)
	mustAct(t, g, 1, Bet, 40)
	mustAct(t, g, 0, Raise, 120)
	mustAct(t, g, 1, Fold, 0)
	// Hand 5: the button limps, the big blind raises and c-bets, the button calls, then floats the checked turn.
	mustAct(t, g, 0, Call, 0)
	mustAct(t, g, 1, Raise, 60)
	mustAct(t, g, 0, Call, 0)
	mustAct(t, g, 1, Bet, 40)
	mustAct(t, g, 0, Call, 0)
	mustAct(t, g, 1, Check, 0)
	mustAct(t, g, 0, Bet, 80)
	mustAct(t, g, 1, Fold, 0)
	// Hand 6: the button opens, the flop is checked through, and the button bets the turn after a check.
	mustAct(t, g, 1, Raise, 60)
	mustAct(t, g, 0, Call, 0)
	mustAct(t, g, 0, Check, 0)
	mustAct(t, g, 1, Check, 0)
	mustAct(t, g, 0, Check, 0)
	mustAct(t, g, 1, Bet, 40)
	mustAct(t, g, 0, Fold, 0)

	stats := statsOf(g)
	r := func(did, could int) Ratio { return Ratio{did, could} }
	zero, one := stats[0], stats[1]
	for _, c := range []struct {
		name      string
		got, want Ratio
	}{
		{"big blind calls an open", one.CallSteal, r(2, 2)},
		{"big blind folds to an open", zero.FoldToSteal, r(0, 2)},
		{"big blind raises a limp", zero.RaiseLimp, r(1, 1)},
		{"button folds a limp to a raise", one.LimpFold, r(1, 1)},
		{"button calls a limp's raise", zero.LimpCall, r(1, 1)},
		{"probe bet", one.ProbeBet, r(1, 1)},
		{"probe bet passed up", zero.ProbeBet, r(0, 1)},
		{"raise a donk bet", zero.RaiseDonk, r(1, 1)},
		{"fold to a donk bet", zero.FoldToDonk, r(0, 1)},
		{"fold to a check-raise", one.FoldToCheckRaise, r(1, 1)},
		{"float", zero.Float, r(1, 1)},
		{"delayed c-bet", one.DelayedCBet, r(1, 1)},
		{"flop aggression", zero.FlopAggression, r(2, 3)},
		{"turn aggression", zero.TurnAggression, r(1, 3)},
	} {
		if c.got != c.want {
			t.Errorf("%s: %v, want %v", c.name, c.got, c.want)
		}
	}
	if zero.ButtonHands != 3 || zero.BlindHands != 3 || math.Abs(zero.ButtonWon+zero.BlindWon-zero.Won) > 1e-9 {
		t.Errorf("hands and winnings split by position: %+v", zero)
	}

	stacked := func(g *Game, starts ...[2]int) (stats [2]Stats) {
		for n, h := range g.History {
			for seat := range stats {
				stats[seat].Add(h, seat, starts[n])
			}
		}
		return stats
	}
	shove := stackedGame(t, 0, [2]int{150, 1850}, "As Ah Kd Kc 2h 7c 9s 3d 4h")
	mustAct(t, shove, 0, Raise, 150)
	mustAct(t, shove, 1, Call, 0)
	if s := stacked(shove, [2]int{150, 1850}); s[0].NashShove != r(1, 1) || s[1].NashCall != r(1, 1) {
		t.Errorf("at 7.5 big blinds the chart shoves aces and calls with kings: %+v %+v", s[0].NashShove, s[1].NashCall)
	}
	fold := stackedGame(t, 0, [2]int{200, 1800}, "As Ah Kd Kc 2h 7c 9s 3d 4h", "3c 2d Kd Kc 2h 7c 9s 3d 4h")
	mustAct(t, fold, 0, Fold, 0)
	mustAct(t, fold, 1, Raise, 60)
	mustAct(t, fold, 0, Fold, 0)
	if s := stacked(fold, [2]int{200, 1800}, [2]int{190, 1810}); s[0].NashShove != r(0, 1) || s[1].NashShove != r(0, 0) {
		t.Errorf("folding aces at 10 big blinds misses the chart, and an open that isn't all in isn't push/fold: %+v %+v", s[0].NashShove, s[1].NashShove)
	}
}

func TestStartingRank(t *testing.T) {
	rank := func(cards string) float64 { return StartingRank([2]Card(parseCards(t, cards))) }
	if aces := rank("As Ah"); aces != 6.0/1326 {
		t.Errorf("aces are the best starting hand, the top 6 of 1,326: %.4f", aces)
	}
	if rank("Ks Kd") != 12.0/1326 || rank("Ah Kh") >= rank("Ad Kc") || rank("Ad Kc") != rank("Kc Ad") {
		t.Errorf("kings come second, and a suited hand ranks above the same cards offsuit")
	}
	if worst := rank("3c 2d"); worst < 0.95 {
		t.Errorf("three-two offsuit is about the weakest starting hand: %.3f", worst)
	}
}

func TestAllIn(t *testing.T) {
	g := stackedGame(t, 0, [2]int{1000, 1000}, "As Ad Kc Kd 2h 7c 9s 3d 4h")
	mustAct(t, g, 0, Raise, 60)
	mustAct(t, g, 1, Raise, 180)
	mustAct(t, g, 0, Call, 0)
	mustAct(t, g, 1, Bet, 200)
	mustAct(t, g, 0, Raise, 600)
	mustAct(t, g, 1, Call, 0)
	mustAct(t, g, 1, Check, 0)
	mustAct(t, g, 0, Bet, 220)
	mustAct(t, g, 1, Call, 0)
	if !g.Over() || g.Winner != 0 {
		t.Fatal("aces should have won everything")
	}
	all, ok := AllInOf(g.History[0])
	if !ok || all.Street != Turn || math.Abs(all.Chances[0]-42.0/44) > 1e-9 || math.Abs(all.Chances[1]-2.0/44) > 1e-9 {
		t.Fatalf("all in on the turn, aces should have 42 of 44 rivers: %+v %t", all, ok)
	}
	stats := statsOf(g)
	if luck := stats[0].Won - stats[0].AllInWon; stats[0].Won != 50 || math.Abs(luck-2000*2.0/44/20) > 1e-9 || math.Abs(stats[0].AllInWon+stats[1].AllInWon) > 1e-9 {
		t.Fatalf("aces won 50 big blinds, 4.5 of them luck: %+v", stats[0])
	}
	if stats[0].Steal != (Ratio{1, 1}) || stats[0].FoldToThreeBet != (Ratio{0, 1}) || stats[0].FourBet != (Ratio{0, 1}) || stats[0].RaiseCBet != (Ratio{1, 1}) ||
		stats[1].ThreeBet != (Ratio{1, 1}) || stats[1].CBet != (Ratio{1, 1}) || stats[0].WSD != (Ratio{1, 1}) || stats[1].WSD != (Ratio{0, 1}) {
		t.Fatalf("stats\n%+v\n%+v", stats[0], stats[1])
	}
	if _, ok := AllInOf(&Result{Showdown: true, Moves: []Move{{Street: River}}}); ok {
		t.Fatal("a hand that went all in on the river had nothing left to deal")
	}
}

func TestEquity(t *testing.T) {
	aces, kings := parseCards(t, "As Ad"), parseCards(t, "Kc Kh")
	if e := Versus([2]Card(aces), [2]Card(kings), nil); !e.Sampled || e.Deals != equitySamples || e.Share() < 0.78 || e.Share() > 0.86 {
		t.Fatalf("aces should beat kings about 82%% of the time before the flop from a sample, got %+v", e)
	}

	hole, other, board := parseCards(t, "Ah Kh"), parseCards(t, "Qc Qd"), parseCards(t, "2h 7h Jc")
	var used [52]bool
	for _, c := range append(append(append([]Card{}, hole...), other...), board...) {
		used[c] = true
	}
	var want Tally
	for turn := range Card(52) {
		for river := turn + 1; river < 52; river++ {
			if used[turn] || used[river] {
				continue
			}
			full := append(append([]Card{}, board...), turn, river)
			switch Best(append(append([]Card{}, hole...), full...)).Compare(Best(append(append([]Card{}, other...), full...))) {
			case 1:
				want.Wins++
			case 0:
				want.Splits++
			}
			want.Deals++
		}
	}
	if got := Versus([2]Card(hole), [2]Card(other), board); got != want || want.Deals != 990 {
		t.Fatalf("flop count %+v, want %+v", got, want)
	}
	if got, want := Versus([2]Card(kings), [2]Card(aces), parseCards(t, "2h 7c 9s 3d")), (Tally{Wins: 2, Deals: 44}); got != want {
		t.Fatalf("kings against aces on the turn need one of the two kings left: %+v, want %+v", got, want)
	}
	flop, turn := parseCards(t, "2h 7c 9s"), parseCards(t, "2h 7c 9s 3d")
	if outs, unseen := Outs([2]Card(kings), [2]Card(aces), flop); outs != 2 || unseen != 45 {
		t.Errorf("kings behind aces on the flop have the two kings left of 45 turn cards: %d of %d", outs, unseen)
	}
	if outs, unseen := Outs([2]Card(kings), [2]Card(aces), turn); outs != 2 || unseen != 44 {
		t.Errorf("and the same two of 44 river cards: %d of %d", outs, unseen)
	}
	if outs, unseen := Outs([2]Card(aces), [2]Card(kings), flop); outs != 0 || unseen != 0 {
		t.Errorf("a hand that's ahead has no outs: %d of %d", outs, unseen)
	}
	river := parseCards(t, "2h 7c 9s 3d 4h")
	if got, want := Versus([2]Card(aces), [2]Card(parseCards(t, "Ac Ah")), river), (Tally{Splits: 1, Deals: 1}); got != want {
		t.Fatalf("aces against aces on the river split: %+v, want %+v", got, want)
	}
}

func TestStrengthAgreesWithBest(t *testing.T) {
	for range 50000 {
		deck := shuffledDeck()
		n := 5 + rand.IntN(3)
		a, b := deck[:n], deck[n:2*n]
		if got, want := cmp.Compare(strength(a), strength(b)), Best(a).Compare(Best(b)); got != want {
			t.Fatalf("%v vs %v: strength says %d, Best says %d", a, b, got, want)
		}
		if got, want := strength(a)>>20, uint32(Best(a).category); got != want {
			t.Fatalf("%v: strength category %d, Best category %d", a, got, want)
		}
	}
}

func TestBlindLevels(t *testing.T) {
	g := stackedGame(t, 0, [2]int{1000, 1000})
	for hand := 1; hand <= HandsPerLevel+1; hand++ {
		small, big := g.Blinds()
		wantSmall := 10
		if hand > HandsPerLevel {
			wantSmall = 15
		}
		if g.Hands != hand || small != wantSmall || big != 2*wantSmall {
			t.Fatalf("hand %d: blinds %d/%d", g.Hands, small, big)
		}
		if rose := g.BlindsRose(); rose != (hand == HandsPerLevel+1) {
			t.Fatalf("hand %d: blinds rose is %t", hand, rose)
		}
		mustAct(t, g, g.ToAct, Fold, 0)
	}
	g.Hands = 1000
	if small, big := g.Blinds(); small != 500 || big != 1000 {
		t.Fatalf("blinds should stop rising at 500/1000, got %d/%d", small, big)
	}
}

func TestRandomMatches(t *testing.T) {
	for match := range 3000 {
		g := NewGame(rand.IntN(2))
		for moves := 0; !g.Over(); moves++ {
			if moves > 10000 {
				t.Fatal("the match never ended")
			}
			chips := g.Seats[0].Stack + g.Seats[1].Stack + g.Pot()
			if chips != 2*StartingStack {
				t.Fatalf("there are %d chips on the table", chips)
			}
			if !g.needsAction(g.ToAct) {
				t.Fatalf("seat %d is to act with nothing to do: %+v", g.ToAct, g)
			}
			o := g.Options()
			var err error
			switch roll := rand.IntN(10); {
			case roll < 3 && o.CanRaise:
				err = g.Act(g.ToAct, Raise, o.MinRaise+rand.IntN(o.MaxRaise-o.MinRaise+1))
			case roll < 4 && o.CanRaise:
				err = g.Act(g.ToAct, Raise, o.MaxRaise)
			case roll < 5 && o.Call > 0:
				err = g.Act(g.ToAct, Fold, 0)
			case o.Call > 0:
				err = g.Act(g.ToAct, Call, 0)
			default:
				err = g.Act(g.ToAct, Check, 0)
			}
			if err != nil {
				t.Fatalf("a legal move failed: %v", err)
			}
		}
		if g.Seats[g.Winner].Stack != 2*StartingStack || g.Seats[1-g.Winner].Stack != 0 {
			t.Fatalf("the winner should have every chip: %+v", g.Seats)
		}
		if match%100 == 0 {
			stats := statsOf(g)
			if stats[0].Hands != g.Hands || math.Abs(stats[0].Won+stats[1].Won) > 1e-9 || math.Abs(stats[0].AllInWon+stats[1].AllInWon) > 1e-9 {
				t.Fatalf("winnings should cancel out: %+v %+v", stats[0], stats[1])
			}
			for _, s := range stats {
				for _, r := range []Ratio{s.VPIP, s.PFR, s.ThreeBet, s.FoldToThreeBet, s.FourBet, s.Steal, s.FoldToSteal, s.Limp, s.CBet, s.FoldToCBet, s.RaiseCBet, s.DonkBet, s.CheckRaise, s.WTSD, s.WSD, s.WWSF} {
					if r.Did < 0 || r.Did > r.Could {
						t.Fatalf("a stat happened more often than it could have: %+v", s)
					}
				}
			}
		}
	}
}
