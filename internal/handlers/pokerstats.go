package handlers

import (
	"fmt"
	"math"
	"slices"
	"strconv"

	"github.com/anishmit/discordgo-bot/internal/poker"
)

// pokerZ is the normal quantile for a 95% interval.
const pokerZ = 1.96

// A pokerStat is a stat poker trackers keep, under the name they give it, with its formula.
type pokerStat struct {
	Name, Formula string
	value         func(*poker.Stats) pokerValue
}

// A pokerValue is a stat for one player: the value, what it was counted from, and its 95% interval.
type pokerValue struct {
	Text, Count, Interval string
	Sign                  int
}

type pokerStatGroup struct {
	Name  string
	Stats []pokerStat
}

// pokerStatGroups are every stat the site shows: results per 100 hands across matches, or in chips within one.
func pokerStatGroups(perHundred bool) []pokerStatGroup {
	share := func(name, formula string, ratio func(*poker.Stats) poker.Ratio) pokerStat {
		return pokerStat{name, formula, func(s *poker.Stats) pokerValue { return pokerShare(ratio(s)) }}
	}
	results := []pokerStat{
		{"Chips won", "chips at the end − chips at the start", func(s *poker.Stats) pokerValue { return pokerChipsValue(s.Chips) }},
		{"All-in adj. chips", "chips won, counting each all-in called before the river as equity × pot − chips put in",
			func(s *poker.Stats) pokerValue { return pokerChipsValue(s.AllInChips) }},
	}
	if perHundred {
		rate := func(name, formula string, part func(*poker.Stats) (float64, float64, int)) pokerStat {
			return pokerStat{name, formula, func(s *poker.Stats) pokerValue { return pokerRate(part(s)) }}
		}
		results = []pokerStat{
			rate("bb/100", "100 × mean of net chips ÷ big blind, per hand", func(s *poker.Stats) (float64, float64, int) { return s.Won, s.WonSquares, s.Hands }),
			rate("All-in adj. bb/100", "bb/100 counting each all-in called before the river as equity × pot − chips put in",
				func(s *poker.Stats) (float64, float64, int) { return s.AllInWon, s.AllInSquares, s.Hands }),
			{"Showdown bb/100", "bb/100 from hands that reached a showdown", func(s *poker.Stats) pokerValue { return pokerPart(s.ShowdownWon, s.Hands) }},
			{"Non-showdown bb/100", "bb/100 from hands that ended in a fold", func(s *poker.Stats) pokerValue { return pokerPart(s.NoShowdownWon, s.Hands) }},
			rate("BTN bb/100", "bb/100 as the button", func(s *poker.Stats) (float64, float64, int) { return s.ButtonWon, s.ButtonSquares, s.ButtonHands }),
			rate("BB bb/100", "bb/100 as the big blind", func(s *poker.Stats) (float64, float64, int) { return s.BlindWon, s.BlindSquares, s.BlindHands }),
			{"SD bb/100", "standard deviation of bb per hand × √100", pokerDeviation},
		}
	}
	return []pokerStatGroup{
		{"Results", results},
		{"Preflop", []pokerStat{
			share("VPIP", "voluntary calls or raises ÷ hands", func(s *poker.Stats) poker.Ratio { return s.VPIP }),
			share("PFR", "raises ÷ hands", func(s *poker.Stats) poker.Ratio { return s.PFR }),
			share("3-bet", "re-raises ÷ chances to re-raise a raise", func(s *poker.Stats) poker.Ratio { return s.ThreeBet }),
			share("Fold to 3-bet", "folds ÷ times re-raised after raising", func(s *poker.Stats) poker.Ratio { return s.FoldToThreeBet }),
			share("Steal", "raises ÷ hands as the button, acting first", func(s *poker.Stats) poker.Ratio { return s.Steal }),
			share("Limp", "calls ÷ hands as the button, acting first", func(s *poker.Stats) poker.Ratio { return s.Limp }),
			share("Fold to steal", "folds ÷ button raises faced in the big blind", func(s *poker.Stats) poker.Ratio { return s.FoldToSteal }),
		}},
		{"Postflop", []pokerStat{
			{"AF", "(bets + raises) ÷ calls", pokerAF},
			share("AFq", "(bets + raises) ÷ (bets + raises + calls + folds)", func(s *poker.Stats) poker.Ratio {
				return poker.Ratio{Did: s.Bets + s.Raises, Could: s.Bets + s.Raises + s.Calls + s.Folds}
			}),
			share("C-bet", "flop bets ÷ chances as the last preflop raiser", func(s *poker.Stats) poker.Ratio { return s.CBet }),
			share("Fold to c-bet", "folds ÷ flop c-bets faced", func(s *poker.Stats) poker.Ratio { return s.FoldToCBet }),
			share("Check-raise", "flop check-raises ÷ chances", func(s *poker.Stats) poker.Ratio { return s.CheckRaise }),
			share("WTSD", "showdowns ÷ flops seen", func(s *poker.Stats) poker.Ratio { return s.WTSD }),
			share("W$SD", "showdowns won ÷ showdowns", func(s *poker.Stats) poker.Ratio { return s.WSD }),
			share("WWSF", "pots won ÷ flops seen", func(s *poker.Stats) poker.Ratio { return s.WWSF }),
		}},
	}
}

// pokerPick finds stats by name, in the order named.
func pokerPick(groups []pokerStatGroup, names ...string) []pokerStat {
	var picked []pokerStat
	for _, name := range names {
		for _, g := range groups {
			if n := slices.IndexFunc(g.Stats, func(s pokerStat) bool { return s.Name == name }); n >= 0 {
				picked = append(picked, g.Stats[n])
			}
		}
	}
	return picked
}

// pokerWilson is the 95% Wilson score interval for a share, which stays sensible for small samples and shares
// near 0 or 1.
func pokerWilson(did, could int) (float64, float64) {
	n, p := float64(could), float64(did)/float64(could)
	z2 := pokerZ * pokerZ
	center := (p + z2/(2*n)) / (1 + z2/n)
	half := pokerZ * math.Sqrt(p*(1-p)/n+z2/(4*n*n)) / (1 + z2/n)
	return max(center-half, 0), min(center+half, 1)
}

func pokerShare(r poker.Ratio) pokerValue {
	if r.Could == 0 {
		return pokerValue{Text: "–", Count: "0/0"}
	}
	low, high := pokerWilson(r.Did, r.Could)
	return pokerValue{
		Text:     fmt.Sprintf("%.0f%%", 100*float64(r.Did)/float64(r.Could)),
		Count:    fmt.Sprintf("%d/%d", r.Did, r.Could),
		Interval: fmt.Sprintf("%.0f–%.0f%%", 100*low, 100*high),
	}
}

func pokerAF(s *poker.Stats) pokerValue {
	aggressive := s.Bets + s.Raises
	v := pokerValue{Count: fmt.Sprintf("%d/%d", aggressive, s.Calls)}
	switch {
	case s.Calls > 0:
		v.Text = strconv.FormatFloat(float64(aggressive)/float64(s.Calls), 'f', 1, 64)
	case aggressive > 0:
		v.Text = "∞"
	default:
		v.Text = "–"
	}
	return v
}

// pokerSpread is the standard deviation of a hand's result, from the sum and the sum of squares.
func pokerSpread(sum, squares float64, hands int) float64 {
	n := float64(hands)
	return math.Sqrt(max(squares-sum*sum/n, 0) / (n - 1))
}

// pokerRate is a win rate per 100 hands with its 95% interval, from the normal approximation to the mean.
func pokerRate(sum, squares float64, hands int) pokerValue {
	if hands == 0 {
		return pokerValue{Text: "–", Count: "0 hands"}
	}
	mean := 100 * sum / float64(hands)
	v := pokerBigBlinds(mean)
	v.Count = fmt.Sprintf("%d hands", hands)
	if hands >= 2 {
		half := pokerZ * 100 * pokerSpread(sum, squares, hands) / math.Sqrt(float64(hands))
		v.Interval = fmt.Sprintf("%s to %s", pokerSigned(mean-half, 0), pokerSigned(mean+half, 0))
	}
	return v
}

func pokerPart(sum float64, hands int) pokerValue {
	v := pokerBigBlinds(100 * sum / float64(max(hands, 1)))
	v.Count = fmt.Sprintf("%d hands", hands)
	return v
}

func pokerDeviation(s *poker.Stats) pokerValue {
	if s.Hands < 2 {
		return pokerValue{Text: "–", Count: fmt.Sprintf("%d hands", s.Hands)}
	}
	return pokerValue{Text: strconv.FormatFloat(10*pokerSpread(s.Won, s.WonSquares, s.Hands), 'f', 1, 64), Count: fmt.Sprintf("%d hands", s.Hands)}
}

func pokerBigBlinds(bb float64) pokerValue {
	if math.Abs(bb) < 0.05 {
		return pokerValue{Text: "0.0"}
	}
	return pokerValue{Text: pokerSigned(bb, 1), Sign: int(math.Copysign(1, bb))}
}

func pokerChipsValue(chips float64) pokerValue {
	chips = math.Round(chips)
	v := pokerValue{Text: pokerSigned(chips, 0)}
	if chips != 0 {
		v.Sign = int(math.Copysign(1, chips))
	}
	return v
}

// pokerSigned writes a number with its sign, using a real minus sign so it lines up with the plus.
func pokerSigned(v float64, decimals int) string {
	text := strconv.FormatFloat(math.Abs(v), 'f', decimals, 64)
	if text == strconv.FormatFloat(0, 'f', decimals, 64) {
		return text
	}
	if v < 0 {
		return "−" + text
	}
	return "+" + text
}
