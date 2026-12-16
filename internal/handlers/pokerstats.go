package handlers

import (
	"fmt"
	"math"
	"slices"
	"strconv"

	"github.com/anishmit/discordgo-bot/internal/poker"
)

// A pokerMetric is one of the stats poker trackers show, with what it means and how to read it off a player's
// numbers.
type pokerMetric struct {
	Name, About string
	value       func(*poker.Stats) pokerValue
}

// A pokerValue is a stat as shown for one player. Stats that are a share of chances get a bar, and winnings are
// coloured by Sign.
type pokerValue struct {
	Text, Sample string
	Share        float64
	Bar          bool
	Sign         int
}

type pokerGroup struct {
	Name    string
	Metrics []pokerMetric
}

// pokerColumns are the stats the leaderboard shows, which are the ones trackers put on their HUDs.
var pokerColumns = []string{"bb/100", "EV bb/100", "VPIP", "PFR", "3-Bet", "C-Bet", "AF", "WTSD", "W$SD"}

// pokerGroups are every stat the site shows, grouped the way trackers group them. Winnings are per 100 hands
// across many hands, and plain big blinds within one match.
func pokerGroups(perHundred bool) []pokerGroup {
	won := func(bb func(*poker.Stats) float64) func(*poker.Stats) pokerValue {
		return func(s *poker.Stats) pokerValue {
			if perHundred {
				return pokerBigBlinds(bb(s)*100/float64(max(s.Hands, 1)), "bb/100")
			}
			return pokerBigBlinds(bb(s), "big blinds")
		}
	}
	share := func(ratio func(*poker.Stats) poker.Ratio) func(*poker.Stats) pokerValue {
		return func(s *poker.Stats) pokerValue { return pokerShare(ratio(s)) }
	}
	rate, rateAbout, ev := "bb/100", "Big blinds won per 100 hands, the standard win rate", "EV bb/100"
	if !perHundred {
		rate, rateAbout, ev = "Won", "Big blinds won", "All-in EV"
	}
	return []pokerGroup{
		{"Winnings", []pokerMetric{
			{rate, rateAbout, won(func(s *poker.Stats) float64 { return s.Won })},
			{ev, "Winnings with the luck taken out of all-ins, each counted as your share of the pot by your odds", won(func(s *poker.Stats) float64 { return s.AllInWon })},
			{"At showdown", "Won in hands that reached showdown", won(func(s *poker.Stats) float64 { return s.ShowdownWon })},
			{"Without showdown", "Won when someone folded", won(func(s *poker.Stats) float64 { return s.NoShowdownWon })},
		}},
		{"Before the flop", []pokerMetric{
			{"VPIP", "Put chips in by calling or raising", share(func(s *poker.Stats) poker.Ratio { return s.VPIP })},
			{"PFR", "Raised", share(func(s *poker.Stats) poker.Ratio { return s.PFR })},
			{"3-Bet", "Re-raised a raise", share(func(s *poker.Stats) poker.Ratio { return s.ThreeBet })},
			{"Fold to 3-Bet", "Folded after raising and getting re-raised", share(func(s *poker.Stats) poker.Ratio { return s.FoldToThreeBet })},
			{"4-Bet", "Re-raised a 3-bet", share(func(s *poker.Stats) poker.Ratio { return s.FourBet })},
			{"Steal", "Raised first in from the button", share(func(s *poker.Stats) poker.Ratio { return s.Steal })},
			{"Fold to Steal", "Folded the big blind to a raise from the button", share(func(s *poker.Stats) poker.Ratio { return s.FoldToSteal })},
			{"Limp", "Just called from the button", share(func(s *poker.Stats) poker.Ratio { return s.Limp })},
		}},
		{"After the flop", []pokerMetric{
			{"C-Bet", "Bet the flop after raising before it", share(func(s *poker.Stats) poker.Ratio { return s.CBet })},
			{"Fold to C-Bet", "Folded to a continuation bet", share(func(s *poker.Stats) poker.Ratio { return s.FoldToCBet })},
			{"Raise C-Bet", "Raised a continuation bet", share(func(s *poker.Stats) poker.Ratio { return s.RaiseCBet })},
			{"Donk Bet", "Bet into the preflop raiser before they could continuation bet", share(func(s *poker.Stats) poker.Ratio { return s.DonkBet })},
			{"Check-Raise", "Checked the flop, then raised a bet", share(func(s *poker.Stats) poker.Ratio { return s.CheckRaise })},
			{"AF", "Bets and raises for each call", pokerAF},
			{"AFq", "Share of actions that were bets or raises", func(s *poker.Stats) pokerValue {
				return pokerShare(poker.Ratio{Did: s.Bets + s.Raises, Could: s.Bets + s.Raises + s.Calls + s.Folds})
			}},
			{"WTSD", "Went to showdown after seeing the flop", share(func(s *poker.Stats) poker.Ratio { return s.WTSD })},
			{"W$SD", "Won at showdown", share(func(s *poker.Stats) poker.Ratio { return s.WSD })},
			{"WWSF", "Won the pot after seeing the flop", share(func(s *poker.Stats) poker.Ratio { return s.WWSF })},
		}},
	}
}

// Width is how full the value's bar is, as a percentage.
func (v pokerValue) Width() string {
	return strconv.FormatFloat(v.Share*100, 'f', 1, 64)
}

func pokerPick(groups []pokerGroup, names ...string) []pokerMetric {
	var picked []pokerMetric
	for _, name := range names {
		for _, g := range groups {
			if n := slices.IndexFunc(g.Metrics, func(m pokerMetric) bool { return m.Name == name }); n >= 0 {
				picked = append(picked, g.Metrics[n])
			}
		}
	}
	return picked
}

func pokerShare(r poker.Ratio) pokerValue {
	if r.Could == 0 {
		return pokerValue{Text: "–", Sample: "hasn't come up"}
	}
	share := float64(r.Did) / float64(r.Could)
	return pokerValue{Text: fmt.Sprintf("%.0f%%", share*100), Sample: fmt.Sprintf("%d of %d", r.Did, r.Could), Share: share, Bar: true}
}

func pokerAF(s *poker.Stats) pokerValue {
	aggressive := s.Bets + s.Raises
	sample := fmt.Sprintf("%d bets and raises, %d calls", aggressive, s.Calls)
	if s.Calls == 0 {
		return pokerValue{Text: "–", Sample: sample}
	}
	return pokerValue{Text: strconv.FormatFloat(float64(aggressive)/float64(s.Calls), 'f', 1, 64), Sample: sample}
}

func pokerBigBlinds(bb float64, unit string) pokerValue {
	if math.Abs(bb) < 0.05 {
		return pokerValue{Text: "0.0", Sample: unit}
	}
	return pokerValue{Text: pokerSigned(bb, 1), Sample: unit, Sign: int(math.Copysign(1, bb))}
}

// pokerSigned writes a number with its sign, using a real minus sign so it lines up with the plus.
func pokerSigned(v float64, decimals int) string {
	text := strconv.FormatFloat(math.Abs(v), 'f', decimals, 64)
	switch {
	case v > 0:
		return "+" + text
	case v < 0:
		return "−" + text
	}
	return text
}
