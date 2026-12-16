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

// A pokerMetric is one of the stats poker trackers show, explained for someone who knows maths but not poker.
// Key metrics are the few that matter most to them, and the rest are tucked away.
type pokerMetric struct {
	Name, Title, About string
	Key                bool
	value              func(*poker.Stats) pokerValue
}

// A pokerValue is a stat as shown for one player, and Tip is the working behind it. A share also gets a bar,
// with its 95% interval running from Low to High, and winnings are coloured by Sign.
type pokerValue struct {
	Text, Sample, Tip string
	Share, Low, High  float64
	Bar               bool
	Sign              int
}

func (v pokerValue) Width() string { return pokerWidth(v.Share) }
func (v pokerValue) From() string  { return pokerWidth(v.Low) }
func (v pokerValue) Span() string  { return pokerWidth(v.High - v.Low) }

// Interval is the share's 95% interval, written out.
func (v pokerValue) Interval() string {
	return fmt.Sprintf("%.0f–%.0f%%", v.Low*100, v.High*100)
}

func pokerWidth(share float64) string {
	return strconv.FormatFloat(share*100, 'f', 1, 64)
}

type pokerGroup struct {
	Name    string
	Metrics []pokerMetric
}

// pokerColumns are the stats the leaderboard shows.
var pokerColumns = []string{"bb/100", "All-in adj bb/100", "VPIP", "PFR", "AFq", "WTSD", "W$SD"}

// pokerGroups are every stat the site shows, grouped the way trackers group them. Winnings are per 100 hands
// across many hands, and plain big blinds within one match.
func pokerGroups(perHundred bool) []pokerGroup {
	share := func(ratio func(*poker.Stats) poker.Ratio) func(*poker.Stats) pokerValue {
		return func(s *poker.Stats) pokerValue { return pokerShare(ratio(s)) }
	}
	won := pokerMetric{"Won", "Big blinds won",
		"Chips won over the match, with each hand measured in its big blind, the larger of the two forced bets, " +
			"since the blinds grow as a match goes on. So the winner of a match can show less than zero, when their " +
			"big wins came at higher blinds than their losses.", true,
		func(s *poker.Stats) pokerValue { return pokerTotal(s.Won, s.WonSquares, s.Hands) }}
	ev := pokerMetric{"All-in adj", "All-in adjusted winnings",
		"Big blinds won, with every hand where both players were all in before the river counted at its share of " +
			"the pot by equity instead of how the remaining cards fell: the pot times the chance of winning it at the " +
			"moment the last chips went in. Poker trackers call this all-in equity adjusted winnings.", true,
		func(s *poker.Stats) pokerValue { return pokerTotal(s.AllInWon, s.AllInSquares, s.Hands) }}
	if perHundred {
		won = pokerMetric{"bb/100", "Win rate",
			"Big blinds won per 100 hands: the mean result of a hand, times 100. A big blind is the larger of the " +
				"two forced bets, and measuring in it makes hands comparable as the blinds grow.", true,
			func(s *poker.Stats) pokerValue { return pokerRate(s.Won, s.WonSquares, s.Hands) }}
		ev = pokerMetric{"All-in adj bb/100", "All-in adjusted win rate",
			"The win rate with every hand where both players were all in before the river counted at its share of " +
				"the pot by equity instead of how the remaining cards fell. Poker trackers call this the all-in " +
				"equity adjusted win rate.", true,
			func(s *poker.Stats) pokerValue { return pokerRate(s.AllInWon, s.AllInSquares, s.Hands) }}
	}
	return []pokerGroup{
		{"Results", []pokerMetric{
			won,
			ev,
			{"", "Showdown winnings",
				"The part of the result from hands that ended with the cards revealed.", false,
				func(s *poker.Stats) pokerValue { return pokerPart(s.ShowdownWon, s.Hands, perHundred) }},
			{"", "Non-showdown winnings",
				"The part of the result from hands that ended with a fold.", false,
				func(s *poker.Stats) pokerValue { return pokerPart(s.NoShowdownWon, s.Hands, perHundred) }},
			{"BTN", "On the button",
				"The result from hands on the button, which posts the small blind, acts first before the flop and " +
					"last after it.", false,
				func(s *poker.Stats) pokerValue {
					return pokerResult(s.ButtonWon, s.ButtonSquares, s.ButtonHands, perHundred)
				}},
			{"BB", "In the big blind",
				"The result from hands in the big blind, which acts last before the flop and first after it.", false,
				func(s *poker.Stats) pokerValue {
					return pokerResult(s.BlindWon, s.BlindSquares, s.BlindHands, perHundred)
				}},
			{"Std dev", "Standard deviation",
				"How far a hand's result typically lands from the average, the usual measure of variance. Per 100 " +
					"hands it's the standard deviation of one hand times √100.", false,
				func(s *poker.Stats) pokerValue { return pokerDeviation(s, perHundred) }},
		}},
		{"Style", []pokerMetric{
			{"VPIP", "Hands played",
				"Share of hands where they chose to put chips in before the flop, by calling or raising rather than " +
					"folding or checking. The forced bets don't count.", true, share(func(s *poker.Stats) poker.Ratio { return s.VPIP })},
			{"PFR", "Raised before the flop",
				"Share of hands where they raised before the flop, making the other player match the bet, raise " +
					"again or give up.", true, share(func(s *poker.Stats) poker.Ratio { return s.PFR })},
			{"AFq", "Aggression",
				"Share of their decisions after the flop that were bets or raises rather than calls or folds. " +
					"Checks, which pass without betting, aren't counted.", true, pokerAFq},
			{"WTSD", "Went to showdown",
				"Of the hands where they saw the flop, the share that reached a showdown, with nobody folding.", true,
				share(func(s *poker.Stats) poker.Ratio { return s.WTSD })},
			{"W$SD", "Won at showdown",
				"Of the hands that reached a showdown, the share where they won chips. A tie splits the pot and " +
					"counts as a win.", true, share(func(s *poker.Stats) poker.Ratio { return s.WSD })},
			{"WWSF", "Won after the flop",
				"Of the hands where they saw the flop, the share where they won chips, at a showdown or because " +
					"the other player folded.", false, share(func(s *poker.Stats) poker.Ratio { return s.WWSF })},
			{"AF", "Aggression factor",
				"Bets and raises divided by calls, after the flop. A ratio rather than a share: 2.0 means two bets " +
					"or raises for every call.", false, pokerAF},
			{"Flop AFq", "Aggression on the flop",
				"Aggression frequency on the flop alone: bets and raises among bets, raises, calls and folds.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.FlopAggression })},
			{"Turn AFq", "Aggression on the turn",
				"Aggression frequency on the turn alone.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.TurnAggression })},
			{"River AFq", "Aggression on the river",
				"Aggression frequency on the river alone.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.RiverAggression })},
		}},
		{"Push/fold", []pokerMetric{
			{"Nash shove", "Shoved or folded with the chart",
				"With 20 big blinds or less, the share of times they shoved or folded first on the button the way the " +
					"heads-up push/fold Nash equilibrium does with their hand.", true,
				share(func(s *poker.Stats) poker.Ratio { return s.NashShove })},
			{"Nash call", "Called or folded with the chart",
				"With 20 big blinds or less, the share of times they called or folded against a shove in the big blind " +
					"the way the heads-up push/fold Nash equilibrium does with their hand.", true,
				share(func(s *poker.Stats) poker.Ratio { return s.NashCall })},
		}},
		{"Before the flop", []pokerMetric{
			{"3-Bet", "Re-raised",
				"When the other player raised before the flop, the share of times they raised again. The big blind " +
					"counts as the first bet, so this raise is the third.", false, share(func(s *poker.Stats) poker.Ratio { return s.ThreeBet })},
			{"Fold to 3-Bet", "Folded to a re-raise",
				"When they raised before the flop and got re-raised, the share of times they gave up.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.FoldToThreeBet })},
			{"4-Bet", "Re-raised a re-raise",
				"When they raised, got re-raised and could raise again, the share of times they did.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.FourBet })},
			{"Fold to 4-Bet", "Folded to a 4-bet",
				"When they re-raised before the flop and got raised again, the share of times they gave up.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.FoldToFourBet })},
			{"Steal", "Opened with a raise",
				"On the button, which posts the small blind and acts first before the flop, the share of hands " +
					"they started with a raise.", false, share(func(s *poker.Stats) poker.Ratio { return s.Steal })},
			{"Fold to Steal", "Folded to an opening raise",
				"In the big blind, the share of times they gave up when the button started with a raise.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.FoldToSteal })},
			{"Call Steal", "Called an opening raise",
				"In the big blind, the share of times they just called when the button started with a raise.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.CallSteal })},
			{"Limp", "Just called to start",
				"On the button, the share of hands they started by only matching the big blind, neither raising " +
					"nor folding.", false, share(func(s *poker.Stats) poker.Ratio { return s.Limp })},
			{"Raise Limp", "Raised a limp",
				"In the big blind, the share of times they raised when the button only called to start.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.RaiseLimp })},
			{"Limp-Fold", "Limped, then folded",
				"On the button, when they only called to start and the big blind raised, the share of times they " +
					"gave up.", false, share(func(s *poker.Stats) poker.Ratio { return s.LimpFold })},
			{"Limp-Call", "Limped, then called",
				"On the button, when they only called to start and the big blind raised, the share of times they " +
					"called.", false, share(func(s *poker.Stats) poker.Ratio { return s.LimpCall })},
			{"Limp-Raise", "Limped, then re-raised",
				"On the button, when they only called to start and the big blind raised, the share of times they " +
					"raised again.", false, share(func(s *poker.Stats) poker.Ratio { return s.LimpRaise })},
		}},
		{"Flop", []pokerMetric{
			{"C-Bet", "Continuation bet",
				"When they made the last raise before the flop and could bet first on it, the share of times they " +
					"bet.", false, share(func(s *poker.Stats) poker.Ratio { return s.CBet })},
			{"Fold to C-Bet", "Folded to a continuation bet",
				"When the other player made the last raise before the flop and then bet on it, the share of times " +
					"they gave up.", false, share(func(s *poker.Stats) poker.Ratio { return s.FoldToCBet })},
			{"Raise C-Bet", "Raised a continuation bet",
				"When the other player made a continuation bet and they could raise, the share of times they did.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.RaiseCBet })},
			{"Donk Bet", "Bet first into the raiser",
				"When they acted first on the flop against the player who made the last raise before it, the share " +
					"of times they bet instead of checking.", false, share(func(s *poker.Stats) poker.Ratio { return s.DonkBet })},
			{"Fold to Donk", "Folded to a donk bet",
				"When they made the last raise before the flop and the other player bet into them first on it, the " +
					"share of times they gave up.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.FoldToDonk })},
			{"Raise Donk", "Raised a donk bet",
				"When the other player bet into them first on the flop after they raised before it, the share of " +
					"times they raised.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.RaiseDonk })},
			{"Check-Raise", "Checked, then raised",
				"When they checked on the flop and the other player bet, the share of times they raised.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.CheckRaise })},
			{"Fold to Check-Raise", "Folded to a check-raise",
				"When they bet the flop and the other player, having checked, raised, the share of times they gave up.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.FoldToCheckRaise })},
		}},
		{"Turn and river", []pokerMetric{
			{"Turn C-Bet", "Turn continuation bet",
				"When their continuation bet on the flop was called and they could bet first on the turn, the share " +
					"of times they bet again. Also called a second barrel.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.TurnCBet })},
			{"Fold to Turn C-Bet", "Folded to a turn continuation bet",
				"When the other player bet the turn after their called continuation bet on the flop, the share of " +
					"times they gave up.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.FoldToTurnCBet })},
			{"River C-Bet", "River continuation bet",
				"When their continuation bet on the turn was called and they could bet first on the river, the share " +
					"of times they bet again. Also called a third barrel.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.RiverCBet })},
			{"Fold to River C-Bet", "Folded to a river continuation bet",
				"When the other player bet the river after their called continuation bet on the turn, the share of " +
					"times they gave up.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.FoldToRiverCBet })},
			{"Delayed C-Bet", "Delayed continuation bet",
				"When they made the last raise before the flop, the flop was checked through and they could bet " +
					"first on the turn, the share of times they bet.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.DelayedCBet })},
			{"Probe", "Probe bet",
				"When the other player made the last raise before the flop but checked the flop through, and they " +
					"acted first on the turn, the share of times they bet.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.ProbeBet })},
			{"Float", "Float",
				"When they called a continuation bet on the flop and the other player checked the turn to them, the " +
					"share of times they bet.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.Float })},
		}},
	}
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

// pokerKey splits the stats into the key ones and the groups of everything else.
func pokerKey(groups []pokerGroup) ([]pokerMetric, []pokerGroup) {
	var key []pokerMetric
	var rest []pokerGroup
	for _, g := range groups {
		more := pokerGroup{Name: g.Name}
		for _, m := range g.Metrics {
			if m.Key {
				key = append(key, m)
			} else {
				more.Metrics = append(more.Metrics, m)
			}
		}
		if len(more.Metrics) > 0 {
			rest = append(rest, more)
		}
	}
	return key, rest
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
		return pokerValue{Text: "–", Sample: "hasn't come up", Tip: "This situation hasn't come up yet."}
	}
	share := float64(r.Did) / float64(r.Could)
	low, high := pokerWilson(r.Did, r.Could)
	return pokerValue{
		Text:   fmt.Sprintf("%.0f%%", share*100),
		Sample: fmt.Sprintf("%d of %d", r.Did, r.Could),
		Tip:    fmt.Sprintf("%d ÷ %d = %.1f%%\n95%% interval: %.0f%% to %.0f%% (Wilson)", r.Did, r.Could, share*100, low*100, high*100),
		Share:  share, Low: low, High: high, Bar: true,
	}
}

func pokerAFq(s *poker.Stats) pokerValue {
	return pokerShare(poker.Ratio{Did: s.Bets + s.Raises, Could: s.Bets + s.Raises + s.Calls + s.Folds})
}

func pokerAF(s *poker.Stats) pokerValue {
	aggressive := s.Bets + s.Raises
	v := pokerValue{Text: "–", Sample: fmt.Sprintf("%d bets and raises, %d calls", aggressive, s.Calls),
		Tip: fmt.Sprintf("%d bets and raises, but no calls to divide by.", aggressive)}
	if s.Calls > 0 {
		af := float64(aggressive) / float64(s.Calls)
		v.Text, v.Tip = strconv.FormatFloat(af, 'f', 1, 64), fmt.Sprintf("%d bets and raises ÷ %d calls = %.2f", aggressive, s.Calls, af)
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
		return pokerValue{Text: "–", Sample: "no hands yet", Tip: "No hands played yet."}
	}
	mean := sum / float64(hands)
	v := pokerBigBlinds(100*mean, "bb/100")
	v.Tip = fmt.Sprintf("%s bb per hand on average over %d hands = %s bb/100", pokerSigned(mean, 2), hands, pokerSigned(100*mean, 1))
	if hands < 2 {
		v.Tip += "\nAn interval needs at least two hands."
		return v
	}
	sd := pokerSpread(sum, squares, hands)
	half := pokerZ * 100 * sd / math.Sqrt(float64(hands))
	v.Tip += fmt.Sprintf("\nStandard deviation %.1f bb per hand\n95%% interval: %s to %s bb/100", sd, pokerSigned(100*mean-half, 0), pokerSigned(100*mean+half, 0))
	return v
}

// pokerTotal is big blinds won over a match, with the interval for that total.
func pokerTotal(sum, squares float64, hands int) pokerValue {
	v := pokerBigBlinds(sum, "big blinds")
	v.Tip = fmt.Sprintf("%s big blinds over %d hands", pokerSigned(sum, 1), hands)
	if hands >= 2 {
		half := pokerZ * pokerSpread(sum, squares, hands) * math.Sqrt(float64(hands))
		v.Tip += fmt.Sprintf("\nA rerun of these %d hands would land between %s and %s about 95%% of the time", hands, pokerSigned(sum-half, 0), pokerSigned(sum+half, 0))
	}
	return v
}

// pokerResult is a part of the result with its own hands, as a win rate or a total.
func pokerResult(sum, squares float64, hands int, perHundred bool) pokerValue {
	if perHundred {
		return pokerRate(sum, squares, hands)
	}
	return pokerTotal(sum, squares, hands)
}

// pokerDeviation is the standard deviation of a hand's result, per 100 hands or per hand.
func pokerDeviation(s *poker.Stats, perHundred bool) pokerValue {
	if s.Hands < 2 {
		return pokerValue{Text: "–", Sample: "needs two hands", Tip: "A standard deviation needs at least two hands."}
	}
	sd := pokerSpread(s.Won, s.WonSquares, s.Hands)
	if perHundred {
		return pokerValue{Text: strconv.FormatFloat(10*sd, 'f', 1, 64), Sample: "bb/100", Tip: fmt.Sprintf("%.2f big blinds per hand × √100 = %.1f bb/100, over %d hands", sd, 10*sd, s.Hands)}
	}
	return pokerValue{Text: strconv.FormatFloat(sd, 'f', 1, 64), Sample: "big blinds per hand", Tip: fmt.Sprintf("√(Σ(result − mean)² ÷ (hands − 1)) = %.2f big blinds, over %d hands", sd, s.Hands)}
}

func pokerPart(sum float64, hands int, perHundred bool) pokerValue {
	if perHundred {
		v := pokerBigBlinds(100*sum/float64(max(hands, 1)), "bb/100")
		v.Tip = fmt.Sprintf("%s big blinds over %d hands", pokerSigned(sum, 1), hands)
		return v
	}
	v := pokerBigBlinds(sum, "big blinds")
	v.Tip = fmt.Sprintf("%s big blinds over %d hands", pokerSigned(sum, 1), hands)
	return v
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
	if text == strconv.FormatFloat(0, 'f', decimals, 64) {
		return text
	}
	if v < 0 {
		return "−" + text
	}
	return "+" + text
}
