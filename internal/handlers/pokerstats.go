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

// pokerGroups are every stat the site shows, named for someone new to poker, with the name poker players use at
// the end of each explanation. Name is how the code picks a stat. Winnings are per 100 hands across many hands,
// and plain big blinds within one match.
func pokerGroups(perHundred bool) []pokerGroup {
	share := func(ratio func(*poker.Stats) poker.Ratio) func(*poker.Stats) pokerValue {
		return func(s *poker.Stats) pokerValue { return pokerShare(ratio(s)) }
	}
	won := pokerMetric{"Won", "Big blinds won",
		"Chips won over the match, with each hand counted in its big blind, the larger of the two forced bets, " +
			"since the blinds grow as a match goes on. So the winner of a match can show less than zero when their " +
			"big wins came at higher blinds than their losses.", true,
		func(s *poker.Stats) pokerValue { return pokerTotal(s.Won, s.WonSquares, s.Hands) }}
	ev := pokerMetric{"All-in adj", "Won, with all-ins at their odds",
		"Big blinds won, but every hand where both players were all in before the last card counts as the pot " +
			"times the chance of winning it at that moment, instead of how the remaining cards fell. Poker " +
			"trackers call this all-in adjusted winnings.", true,
		func(s *poker.Stats) pokerValue { return pokerTotal(s.AllInWon, s.AllInSquares, s.Hands) }}
	button, blind := "Won as the button", "Won as the big blind"
	if perHundred {
		won = pokerMetric{"bb/100", "Win rate",
			"Big blinds won per 100 hands: the average result of a hand, times 100. Counting in big blinds keeps " +
				"hands comparable as the blinds grow. Poker players write it bb/100.", true,
			func(s *poker.Stats) pokerValue { return pokerRate(s.Won, s.WonSquares, s.Hands) }}
		ev = pokerMetric{"All-in adj bb/100", "Win rate, with all-ins at their odds",
			"The win rate, but every hand where both players were all in before the last card counts as the pot " +
				"times the chance of winning it at that moment, instead of how the remaining cards fell. Poker " +
				"trackers call this the all-in adjusted win rate.", true,
			func(s *poker.Stats) pokerValue { return pokerRate(s.AllInWon, s.AllInSquares, s.Hands) }}
		button, blind = "Win rate as the button", "Win rate as the big blind"
	}
	return []pokerGroup{
		{"Results", []pokerMetric{
			won,
			ev,
			{"", "Won when cards were shown",
				"The part of the result from hands that ended with both players showing their cards.", false,
				func(s *poker.Stats) pokerValue { return pokerPart(s.ShowdownWon, s.Hands, perHundred) }},
			{"", "Won when someone folded",
				"The part of the result from hands that ended with a player giving up.", false,
				func(s *poker.Stats) pokerValue { return pokerPart(s.NoShowdownWon, s.Hands, perHundred) }},
			{"", button,
				"The result from hands on the button, which posts the small blind, acts first before the flop and " +
					"last after it. The players take turns being the button.", false,
				func(s *poker.Stats) pokerValue {
					return pokerResult(s.ButtonWon, s.ButtonSquares, s.ButtonHands, perHundred)
				}},
			{"", blind,
				"The result from hands in the big blind, which acts last before the flop and first after it.", false,
				func(s *poker.Stats) pokerValue {
					return pokerResult(s.BlindWon, s.BlindSquares, s.BlindHands, perHundred)
				}},
			{"", "Standard deviation",
				"How far a hand's result typically lands from the average. Per 100 hands it's the standard " +
					"deviation of one hand times √100.", false,
				func(s *poker.Stats) pokerValue { return pokerDeviation(s, perHundred) }},
		}},
		{"How they played", []pokerMetric{
			{"VPIP", "Hands played",
				"Share of hands where they chose to put chips in before the flop, by calling or raising. The forced " +
					"bets don't count. Poker trackers call this VPIP.", true,
				share(func(s *poker.Stats) poker.Ratio { return s.VPIP })},
			{"PFR", "Hands raised before the flop",
				"Share of hands where they raised before the flop. Poker trackers call this PFR.", true,
				share(func(s *poker.Stats) poker.Ratio { return s.PFR })},
			{"AFq", "Bets and raises after the flop",
				"After the flop, the share of their decisions that were bets or raises rather than calls or folds. " +
					"Checks don't count. Poker trackers call this aggression frequency.", true, pokerAFq},
			{"WTSD", "Reached showdown",
				"Of the hands where they saw the flop, the share that went on until both players showed their cards. " +
					"Poker trackers call this WTSD.", true,
				share(func(s *poker.Stats) poker.Ratio { return s.WTSD })},
			{"W$SD", "Won at showdown",
				"Of the hands that went to showing cards, the share they won chips in, a split pot counting as a win. " +
					"Poker trackers call this W$SD.", true,
				share(func(s *poker.Stats) poker.Ratio { return s.WSD })},
		}},
		{"Short-stack all-ins", []pokerMetric{
			{"Nash", "Matched the Nash chart",
				"With 20 big blinds or less, the share of their all-in-or-fold decisions that matched the heads-up " +
					"push/fold Nash equilibrium: shoving or folding first as the button, and calling or folding " +
					"against that shove as the big blind.", true,
				share(func(s *poker.Stats) poker.Ratio {
					return poker.Ratio{Did: s.NashShove.Did + s.NashCall.Did, Could: s.NashShove.Could + s.NashCall.Could}
				})},
		}},
		{"Before the flop", []pokerMetric{
			{"", "Raised first, as the button",
				"As the button, the share of hands they started with a raise. Poker trackers call this a steal.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.Steal })},
			{"", "Called first, as the button",
				"As the button, the share of hands they started by just matching the big blind. Poker players call " +
					"this limping.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.Limp })},
			{"", "Folded to a raise, as the big blind",
				"As the big blind, when the button started with a raise, the share of times they gave up.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.FoldToSteal })},
			{"", "Called a raise, as the big blind",
				"As the big blind, when the button started with a raise, the share of times they called.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.CallSteal })},
			{"", "Re-raised a raise",
				"When facing a single raise before the flop, the share of times they raised again. Poker players call " +
					"this a 3-bet, the big blind counting as the first bet.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.ThreeBet })},
			{"", "Folded to a re-raise",
				"When they raised before the flop and got re-raised, the share of times they gave up. Poker trackers " +
					"call this fold to 3-bet.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.FoldToThreeBet })},
		}},
		{"After the flop", []pokerMetric{
			{"", "Bet the flop after raising before it",
				"When they made the last raise before the flop and could bet first on it, the share of times they bet " +
					"again. Poker players call this a continuation bet.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.CBet })},
			{"", "Folded to that bet",
				"When the other player raised before the flop and then bet first on it, the share of times they gave " +
					"up. Poker trackers call this fold to continuation bet.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.FoldToCBet })},
			{"", "Checked, then raised",
				"When they checked on the flop and the other player bet, the share of times they raised. Poker players " +
					"call this a check-raise.", false,
				share(func(s *poker.Stats) poker.Ratio { return s.CheckRaise })},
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
	v := pokerBigBlinds(100*mean, "big blinds per 100 hands")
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
		return pokerValue{Text: strconv.FormatFloat(10*sd, 'f', 1, 64), Sample: "big blinds per 100 hands", Tip: fmt.Sprintf("%.2f big blinds per hand × √100 = %.1f bb/100, over %d hands", sd, 10*sd, s.Hands)}
	}
	return pokerValue{Text: strconv.FormatFloat(sd, 'f', 1, 64), Sample: "big blinds per hand", Tip: fmt.Sprintf("√(Σ(result − mean)² ÷ (hands − 1)) = %.2f big blinds, over %d hands", sd, s.Hands)}
}

func pokerPart(sum float64, hands int, perHundred bool) pokerValue {
	if perHundred {
		v := pokerBigBlinds(100*sum/float64(max(hands, 1)), "big blinds per 100 hands")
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
