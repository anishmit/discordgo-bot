package handlers

import (
	"fmt"
	"math"

	"github.com/anishmit/discordgo-bot/internal/poker"
)

// pokerOdds is the arithmetic behind a move.
type pokerOdds struct {
	poker.Spot
	// Short is the part of the other player's bet the mover couldn't match, which goes back to them.
	Short int
	// Added is what a bet or raise put in, and Risk the part of it the other player could match.
	Added, Risk int
	// Random and Real are the mover's chances of winning against two random cards and against the other
	// player's actual cards, to two places so that sums shown with them add up.
	Random, Real float64
}

func pokerOddsOf(h *poker.Result, spot poker.Spot) pokerOdds {
	p, o := spot.Seat, 1-spot.Seat
	odds := pokerOdds{
		Spot:   spot,
		Short:  max(spot.Bets[o]-spot.Bets[p]-spot.ToCall, 0),
		Random: math.Round(100*poker.Chance(h.Cards[p], spot.Board)) / 100,
		Real:   math.Round(100*poker.Equity(h.Cards[p], h.Cards[o], spot.Board)) / 100,
	}
	if spot.Action == poker.Bet || spot.Action == poker.Raise {
		odds.Added = spot.Amount - spot.Bets[p]
		odds.Risk = odds.Added - max(spot.Amount-spot.Bets[o]-spot.Stacks[o], 0)
	}
	return odds
}

// Prize is the pot a call plays for.
func (o pokerOdds) Prize() int {
	return o.Pot - o.Short + o.ToCall
}

// Needed is the chance of winning a call needs to break even.
func (o pokerOdds) Needed() float64 {
	return float64(o.ToCall) / float64(o.Prize())
}

// CallEV is what calling wins on average compared with folding, if no more bets go in.
func (o pokerOdds) CallEV(chance float64) float64 {
	return chance*float64(o.Prize()) - float64(o.ToCall)
}

// Folds is how often a bet that never wins when called needs the other player to fold to break even.
func (o pokerOdds) Folds() float64 {
	return float64(o.Risk) / float64(o.Pot+o.Risk)
}

// pokerMathRow is one line of a move's arithmetic.
type pokerMathRow struct {
	Name, Tip string
	Terms     []pokerMathTerm
}

// pokerMathTerm is a sum worked through to its answer, and what the answer is about.
type pokerMathTerm struct {
	Work, Answer, Class, Note string
}

func pokerMathOf(odds pokerOdds, other string) []pokerMathRow {
	against := [2]string{"vs a random hand", "vs " + other + "'s actual cards"}
	chances := [2]float64{odds.Random, odds.Real}
	win := pokerMathRow{Name: "Win chance", Tip: fmt.Sprintf("How often this hand wins if both players stay in to the end, counting a split as half. Against a random hand is what the player could work out at the time. Against %s's actual cards is hindsight, since those were hidden.", other)}
	for n, chance := range chances {
		win.Terms = append(win.Terms, pokerMathTerm{Answer: fmt.Sprintf("%.0f%%", 100*chance), Note: against[n]})
	}
	var rows []pokerMathRow
	if odds.ToCall > 0 {
		work := fmt.Sprintf("%d ÷ (%d + %d) =", odds.ToCall, odds.Pot, odds.ToCall)
		tip := "What a call costs as a share of the pot it plays for: cost ÷ (pot + cost). Calling wins chips on average when the chance of winning is higher than this, if no more bets go in."
		if odds.Short > 0 {
			work = fmt.Sprintf("%d ÷ (%d − %d + %d) =", odds.ToCall, odds.Pot, odds.Short, odds.ToCall)
			tip += fmt.Sprintf(" The pot leaves out the %d chips of the bet this player couldn't match, which go back.", odds.Short)
		}
		rows = append(rows, pokerMathRow{"Pot odds", tip, []pokerMathTerm{{Work: work, Answer: fmt.Sprintf("%.1f%%", 100*odds.Needed()), Note: "needed to call"}}})
	}
	switch odds.Action {
	case poker.Check:
		rows = append(rows, win)
	case poker.Call, poker.Fold:
		ev := pokerMathRow{Name: "Call EV", Tip: "Chips the call wins on average compared with folding, if no more bets go in: chance of winning × the pot it plays for − the cost."}
		if odds.Action == poker.Fold {
			ev.Tip = "What calling instead would have won on average compared with this fold, if no more bets went in: chance of winning × the pot − the cost. Above zero, the fold gave those chips up."
		}
		for n, chance := range chances {
			value := math.Round(odds.CallEV(chance))
			term := pokerMathTerm{Work: fmt.Sprintf("%.2f × %d − %d =", chance, odds.Prize(), odds.ToCall), Answer: pokerSigned(value, 0), Note: against[n]}
			switch {
			case value > 0:
				term.Class = "up"
			case value < 0:
				term.Class = "down"
			}
			ev.Terms = append(ev.Terms, term)
		}
		rows = append(rows, win, ev)
	case poker.Bet, poker.Raise:
		rows = append(rows,
			pokerMathRow{"Size", "What this bet or raise put in, as a multiple of the pot before it.", []pokerMathTerm{{
				Work: fmt.Sprintf("%d ÷ %d =", odds.Added, odds.Pot), Answer: fmt.Sprintf("%.2f×", float64(odds.Added)/float64(odds.Pot)), Note: "the pot",
			}}},
			pokerMathRow{"Folds needed", "How often the other player has to fold for this bet to profit even if it never won when called: risk ÷ (pot + risk), where the risk is what it put in that the other player could match. The better its chance of winning, the fewer folds it needs.", []pokerMathTerm{{
				Work: fmt.Sprintf("%d ÷ (%d + %d) =", odds.Risk, odds.Pot, odds.Risk), Answer: fmt.Sprintf("%.0f%%", 100*odds.Folds()), Note: "to profit as a pure bluff",
			}}},
			win)
	}
	return rows
}
