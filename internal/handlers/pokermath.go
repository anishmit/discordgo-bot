package handlers

import (
	"fmt"
	"math"

	"github.com/anishmit/discordgo-bot/internal/poker"
)

// pokerOdds is a move with how the mover's cards stood against two random cards and against the other player's
// actual cards, and the big blind it was played at.
type pokerOdds struct {
	poker.Spot
	Big          int
	Random, Real poker.Tally
	// Outs counts the next cards that would put a player who's behind ahead, out of the Unseen cards that can come.
	Outs, Unseen int
	// Chart is what the push/fold Nash chart does with the hand, when this is the button's first move or the big
	// blind's answer to a shove, with 20 big blinds or less. Facing says it's the big blind's answer, and Effective
	// is the smaller stack as the hand began, which a shove raises to.
	Chart     *poker.PushFold
	Facing    bool
	Effective int
}

func pokerOddsOf(h *poker.Result, spots []poker.Spot, k int) pokerOdds {
	s := spots[k]
	odds := pokerOdds{Spot: s, Big: h.Big, Random: poker.VersusRandom(h.Cards[s.Seat], s.Board), Real: poker.Versus(h.Cards[s.Seat], h.Cards[1-s.Seat], s.Board)}
	odds.Outs, odds.Unseen = poker.Outs(h.Cards[s.Seat], h.Cards[1-s.Seat], s.Board)
	first := spots[0]
	odds.Effective = min(first.Stacks[0]+first.Bets[0], first.Stacks[1]+first.Bets[1])
	shoved := first.Action == poker.Raise && first.Amount == odds.Effective
	if k == 0 || k == 1 && shoved {
		if chart, ok := poker.PushFoldOf(h.Cards[s.Seat], float64(odds.Effective)/float64(h.Big)); ok {
			odds.Chart, odds.Facing = &chart, k == 1
		}
	}
	return odds
}

// pokerChance is a tally's share of the pot to two places, so that the sums shown with it add up.
func pokerChance(t poker.Tally) float64 {
	return math.Round(100*t.Share()) / 100
}

// pokerMathRow is one line of a move's arithmetic.
type pokerMathRow struct {
	Name, Tip string
	Terms     []pokerMathTerm
}

// pokerMathTerm is a sum worked through to its answer, what the answer is about, and how it was counted.
type pokerMathTerm struct {
	Work, Answer, Class, Note, Tip string
}

func pokerSignClass(v float64) string {
	switch {
	case v > 0:
		return "up"
	case v < 0:
		return "down"
	}
	return ""
}

// pokerPushFoldRow compares a short-stacked move before the flop with the heads-up push/fold Nash chart.
func pokerPushFoldRow(odds pokerOdds) pokerMathRow {
	c := odds.Chart
	row := pokerMathRow{Name: "Push/fold", Tip: fmt.Sprintf("The heads-up push/fold Nash equilibrium at an effective stack of %.1f big blinds: the button only shoves or folds and the big blind only calls or folds, each with the hands that leave the other nothing better to do. Gains are in big blinds, against the hands the chart plays on the other side.", c.Stack)}
	play, range_, gain, verb := "fold", c.ShoveRange, c.ShoveGain, "shoves"
	made := odds.Action == poker.Fold || odds.Action == poker.Raise && odds.Amount == odds.Effective
	matched := c.Shove == (odds.Action != poker.Fold)
	if c.Shove {
		play = "shove"
	}
	work := "shove − fold ="
	if odds.Facing {
		play, range_, gain, verb, work = "fold", c.CallRange, c.CallGain, "calls a shove with", "call − fold ="
		made = odds.Action == poker.Fold || odds.Action == poker.Call
		matched = c.Call == (odds.Action == poker.Call)
		if c.Call {
			play = "call"
		}
	}
	row.Terms = []pokerMathTerm{
		{Answer: play, Note: fmt.Sprintf("the chart %s the top %.0f%% at %.1f big blinds", verb, 100*range_, c.Stack)},
		{Work: work, Answer: pokerSigned(gain, 2), Class: pokerSignClass(math.Round(100 * gain)), Note: "big blinds"},
	}
	switch {
	case !made:
		row.Terms = append(row.Terms, pokerMathTerm{Note: "the chart only covers shoving, calling and folding"})
	case matched:
		row.Terms = append(row.Terms, pokerMathTerm{Answer: "matches the chart", Class: "up"})
	default:
		row.Terms = append(row.Terms, pokerMathTerm{Answer: "differs from the chart", Class: "down"})
	}
	return row
}

// pokerThousands writes a count with commas between its thousands.
func pokerThousands(n int) string {
	text := fmt.Sprint(n)
	for i := len(text) - 3; i > 0; i -= 3 {
		text = text[:i] + "," + text[i:]
	}
	return text
}

// pokerCounted is how a tally was counted, worked through.
func pokerCounted(t poker.Tally, me string, board int, random bool) string {
	share := 100 * t.Share()
	deals, wins := pokerThousands(t.Deals), pokerThousands(t.Wins)
	sum := fmt.Sprintf("%s ÷ %s = %.1f%%", wins, deals, share)
	if t.Splits > 0 {
		sum = fmt.Sprintf("(%s + %d ÷ 2) ÷ %s = %.1f%%", wins, t.Splits, deals, share)
	}
	margin := fmt.Sprintf(", give or take %.1f points 95%% of the time, since it's a sample", 196*math.Sqrt(t.Share()*(1-t.Share())/float64(t.Deals)))
	switch {
	case random:
		return fmt.Sprintf("From %s random deals of the other player's two cards and the shared cards still to come, %s won %s and split %d: %s%s.", deals, me, wins, t.Splits, sum, margin)
	case t.Sampled:
		return fmt.Sprintf("From %s random boards, %s won %s and split %d: %s%s.", deals, me, wins, t.Splits, sum, margin)
	case board == 3:
		return fmt.Sprintf("Counted over all %s ways the turn and river can fall: %s wins %s and splits %d, so %s.", deals, me, wins, t.Splits, sum)
	case board == 4:
		return fmt.Sprintf("Counted over the %s cards the river can be: %s win for %s and %d split, so %s.", deals, wins, me, t.Splits, sum)
	case t.Wins == 1:
		return fmt.Sprintf("Every card is out and %s has the better hand.", me)
	case t.Splits == 1:
		return "Every card is out and the hands tie, splitting the pot."
	}
	return fmt.Sprintf("Every card is out and %s has the worse hand.", me)
}

func pokerMathOf(odds pokerOdds, me, other string) []pokerMathRow {
	tallies := [2]poker.Tally{odds.Random, odds.Real}
	chances := [2]float64{pokerChance(odds.Random), pokerChance(odds.Real)}
	against := [2]string{"vs a random hand", "vs " + other + "'s cards"}
	equity := pokerMathRow{Name: "Equity", Tip: fmt.Sprintf("%s's share of the pot if both players stay in to the end: the chance of winning, a split counting as half. Against a random hand is what %s could work out at the time. Against %s's actual cards is hindsight, since they were hidden. Tap a number to see how it was counted.", me, me, other)}
	for n, t := range tallies {
		equity.Terms = append(equity.Terms, pokerMathTerm{Answer: fmt.Sprintf("%.0f%%", 100*chances[n]), Note: against[n], Tip: pokerCounted(t, me, len(odds.Board), n == 0)})
	}
	pot, call, prize := odds.Pot, odds.ToCall, odds.Prize()
	var rows []pokerMathRow
	if call > 0 {
		work := fmt.Sprintf("%d ÷ (%d + %d) =", call, pot, call)
		tip := "What calling costs as a share of the pot it plays for: call ÷ (pot + call). Calling wins chips on average when the equity is higher, if no more bets go in."
		if short := pot + call - prize; short > 0 {
			work = fmt.Sprintf("%d ÷ (%d + %d − %d) =", call, pot, call, short)
			tip += fmt.Sprintf(" %d chips of the bet are more than %s has, so they go back and aren't played for.", short, me)
		}
		rows = append(rows, pokerMathRow{"Pot odds", tip, []pokerMathTerm{{Work: work, Answer: fmt.Sprintf("%.1f%%", 100*float64(call)/float64(prize)), Note: "equity needed to call"}}})
	}
	rows = append(rows, equity)
	if odds.Unseen > 0 {
		next := [...]string{3: "turn", 4: "river"}[len(odds.Board)]
		rows = append(rows, pokerMathRow{"Outs", fmt.Sprintf("The cards the %s can be that would put %s ahead of %s's actual cards, out of every card left. Hindsight, like the equity against those cards.", next, me, other), []pokerMathTerm{
			{Answer: fmt.Sprint(odds.Outs), Note: fmt.Sprintf("of %d %s cards put %s ahead", odds.Unseen, next, me)},
			{Work: fmt.Sprintf("%d ÷ %d =", odds.Outs, odds.Unseen), Answer: fmt.Sprintf("%.1f%%", 100*float64(odds.Outs)/float64(odds.Unseen))},
		}})
	}
	if odds.Chart != nil {
		rows = append(rows, pokerPushFoldRow(odds))
	}
	switch odds.Action {
	case poker.Call, poker.Fold:
		ev := pokerMathRow{Name: "Call EV", Tip: "The expected value of the call: chips it wins on average compared with folding, if no more bets go in. Equity × (pot + call) − call."}
		if odds.Action == poker.Fold {
			ev.Tip = "The expected value calling would have had: chips it would have won on average compared with folding, if no more bets went in. Equity × (pot + call) − call."
		}
		for n, chance := range chances {
			value := math.Round(chance*float64(prize) - float64(call))
			ev.Terms = append(ev.Terms, pokerMathTerm{Work: fmt.Sprintf("%.2f × %d − %d =", chance, prize, call), Answer: pokerSigned(value, 0), Class: pokerSignClass(value), Note: against[n]})
		}
		rows = append(rows, ev)
		if odds.Outs > 0 {
			implied := pokerMathRow{Name: "Implied odds", Tip: fmt.Sprintf("How many more chips the call would need to win later, when one of the outs comes, to break even on the next card alone: call ÷ (outs ÷ cards left) − (pot + call). Counted with the outs against %s's cards, so it's hindsight.", other)}
			need := math.Round(float64(call*odds.Unseen)/float64(odds.Outs)) - float64(prize)
			if need <= 0 {
				implied.Terms = []pokerMathTerm{{Answer: "none needed", Note: "the pot odds already pay for the draw"}}
			} else {
				implied.Terms = []pokerMathTerm{{Work: fmt.Sprintf("%d × %d ÷ %d − %d =", call, odds.Unseen, odds.Outs, prize), Answer: fmt.Sprintf("%.0f", need), Note: "more to win when an out comes"}}
			}
			rows = append(rows, implied)
		}
	case poker.Bet, poker.Raise:
		size := pokerMathRow{"Size", "The bet as a share of the pot before it.", []pokerMathTerm{{
			Work: fmt.Sprintf("%d ÷ %d =", odds.Amount, pot), Answer: fmt.Sprintf("%.0f%%", 100*float64(odds.Amount)/float64(pot)), Note: "of the pot",
		}}}
		if faced := odds.Bets[1-odds.Seat]; odds.Action == poker.Raise && faced > 0 {
			what := "the bet"
			if odds.Street == poker.Preflop && faced == odds.Big {
				what = "the big blind"
			}
			size = pokerMathRow{"Size", fmt.Sprintf("What the raise makes the total bet, as a multiple of %s it raises.", what), []pokerMathTerm{{
				Work: fmt.Sprintf("%d ÷ %d =", odds.Amount, faced), Answer: fmt.Sprintf("%.1f×", float64(odds.Amount)/float64(faced)), Note: what,
			}}}
		}
		risk := odds.Amount - odds.Bets[odds.Seat]
		alpha := pokerMathRow{"Folds needed", "Alpha: how often a bet with no chance of winning has to make the other player fold to break even, risk ÷ (risk + reward), where the risk is what the bet puts in and the reward is the pot. Its other side is the minimum defense frequency (MDF), pot ÷ (pot + risk): how often the other player has to continue so that bluffing any two cards can't profit.", []pokerMathTerm{
			{Work: fmt.Sprintf("%d ÷ (%d + %d) =", risk, risk, pot), Answer: fmt.Sprintf("%.0f%%", 100*float64(risk)/float64(risk+pot)), Note: "for a bluff to break even (alpha)"},
			{Work: fmt.Sprintf("%d ÷ (%d + %d) =", pot, pot, risk), Answer: fmt.Sprintf("%.0f%%", 100*float64(pot)/float64(risk+pot)), Note: "defense needed (MDF)"},
		}}
		rows = append(rows, size, alpha)
	}
	return rows
}
