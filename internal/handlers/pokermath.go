package handlers

import (
	"fmt"

	"github.com/anishmit/discordgo-bot/internal/poker"
)

// A pokerFact is one line of a move's math: what it is, the working, and the answer.
type pokerFact struct {
	Label, Work, Result, Class string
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

// pokerMathOf works out the math of move k of a hand: for a call or fold facing a bet, the pot odds, the equity
// against the other player's actual cards, the call's EV and any outs; for a bet or raise, its size, the fold rate
// a bluff needs (alpha) and the defense the other player needs (MDF); and with 20 big blinds or less, the push/fold
// Nash chart.
func pokerMathOf(h *poker.Result, spots []poker.Spot, k int) []pokerFact {
	s := spots[k]
	me, other := h.Cards[s.Seat], h.Cards[1-s.Seat]
	var facts []pokerFact
	if chart, facing, ok := pokerChartOf(h, spots, k); ok {
		facts = append(facts, pokerChartFact(s, chart, facing))
	}
	limp := s.Street == poker.Preflop && k == 0
	switch s.Action {
	case poker.Call, poker.Fold:
		if s.ToCall == 0 || limp {
			break
		}
		prize := s.Prize()
		equity := poker.Versus(me, other, s.Board).Share()
		facts = append(facts,
			pokerFact{"Pot odds", fmt.Sprintf("%d ÷ (%d + %d)", s.ToCall, prize-s.ToCall, s.ToCall), fmt.Sprintf("%.0f%%", 100*float64(s.ToCall)/float64(prize)), ""},
			pokerFact{"Equity vs " + pokerCardsText(other), "", fmt.Sprintf("%.0f%%", 100*equity), ""},
		)
		ev := equity*float64(prize) - float64(s.ToCall)
		facts = append(facts, pokerFact{"Call EV", fmt.Sprintf("%.3f × %d − %d", equity, prize, s.ToCall), pokerSigned(ev, 0), pokerSignClass(ev)})
		if outs, unseen := poker.Outs(me, other, s.Board); outs > 0 {
			facts = append(facts, pokerFact{"Outs", fmt.Sprintf("%d ÷ %d", outs, unseen), fmt.Sprintf("%.0f%%", 100*float64(outs)/float64(unseen)), ""})
		}
	case poker.Bet, poker.Raise:
		risk := s.Amount - s.Bets[s.Seat]
		if s.Action == poker.Bet {
			facts = append(facts, pokerFact{"Size", fmt.Sprintf("%d ÷ %d", s.Amount, s.Pot), fmt.Sprintf("%.0f%% pot", 100*float64(s.Amount)/float64(s.Pot)), ""})
		} else if faced := s.Bets[1-s.Seat]; faced > 0 {
			facts = append(facts, pokerFact{"Size", fmt.Sprintf("%d ÷ %d", s.Amount, faced), fmt.Sprintf("%.1f×", float64(s.Amount)/float64(faced)), ""})
		}
		alpha := float64(risk) / float64(risk+s.Pot)
		facts = append(facts,
			pokerFact{"α", fmt.Sprintf("%d ÷ (%d + %d)", risk, risk, s.Pot), fmt.Sprintf("%.0f%%", 100*alpha), ""},
			pokerFact{"MDF", "1 − α", fmt.Sprintf("%.0f%%", 100*(1-alpha)), ""},
		)
	}
	return facts
}

// pokerChartOf finds the push/fold Nash chart's answer for move k, with 20 big blinds or less: the button going all
// in or folding first, or the big blind calling or folding against that shove.
func pokerChartOf(h *poker.Result, spots []poker.Spot, k int) (poker.PushFold, bool, bool) {
	first := spots[0]
	effective := min(first.Stacks[0]+first.Bets[0], first.Stacks[1]+first.Bets[1])
	shoved := first.Action == poker.Raise && first.Amount == effective
	switch {
	case k == 0 && (shoved || first.Action == poker.Fold):
	case k == 1 && shoved && spots[1].Action != poker.Raise:
	default:
		return poker.PushFold{}, false, false
	}
	chart, ok := poker.PushFoldOf(h.Cards[spots[k].Seat], float64(effective)/float64(h.Big))
	return chart, k == 1, ok
}

// pokerChartFact compares a push/fold decision with the chart: what it does with the hand, at what share of hands,
// and how many big blinds that's worth over folding against the chart's play on the other side.
func pokerChartFact(s poker.Spot, c poker.PushFold, facing bool) pokerFact {
	play, share, gain, verb, did := "fold", c.ShoveRange, c.ShoveGain, "shove", s.Action == poker.Raise
	if c.Shove {
		play = "shove"
	}
	if facing {
		play, share, gain, verb, did = "fold", c.CallRange, c.CallGain, "call", s.Action == poker.Call
		if c.Call {
			play = "call"
		}
	}
	class := "down"
	if (play != "fold") == did {
		class = "up"
	}
	return pokerFact{
		Label:  fmt.Sprintf("Nash at %.1f bb", c.Stack),
		Work:   fmt.Sprintf("%ss %.0f%% of hands; EV %s − fold = %s bb", verb, 100*share, verb, pokerSigned(gain, 2)),
		Result: play,
		Class:  class,
	}
}

func pokerCardsText(cards [2]poker.Card) string {
	return cards[0].String() + cards[1].String()
}
