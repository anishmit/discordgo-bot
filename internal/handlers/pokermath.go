package handlers

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/anishmit/discordgo-bot/internal/poker"
)

// pokerOdds is a move with how the mover's cards did against two random cards and against the other player's
// actual cards, and how it compares with the other choices against those cards.
type pokerOdds struct {
	poker.Spot
	Random, Real poker.Tally
	Judgment     poker.Judgment
	Judged       bool
}

func pokerOddsOf(h *poker.Result, spots []poker.Spot, k int) pokerOdds {
	s := spots[k]
	odds := pokerOdds{Spot: s, Random: poker.VersusRandom(h.Cards[s.Seat], s.Board), Real: poker.Versus(h.Cards[s.Seat], h.Cards[1-s.Seat], s.Board)}
	odds.Judgment, odds.Judged = poker.Judge(spots, k, pokerChance(odds.Real))
	return odds
}

// pokerChance is a tally's share of the pot to two places, so that the sums shown with it add up.
func pokerChance(t poker.Tally) float64 {
	return math.Round(100*t.Share()) / 100
}

// pokerGrades name how many big blinds a move gave up against the best choice, the way chess engines grade moves:
// each covers losses under its limit.
var pokerGrades = []struct {
	Name, Plural, Class string
	Under               float64
}{
	{"Good", "Good", "good", 0.5},
	{"Inaccuracy", "Inaccuracies", "inaccuracy", 3},
	{"Mistake", "Mistakes", "mistake", 10},
	{"Blunder", "Blunders", "blunder", math.Inf(1)},
}

type pokerGrade struct {
	Name, Class, Lost, Tip string
	// BigBlinds is what the move gave up.
	BigBlinds float64
}

func pokerGradeOf(odds pokerOdds, big int, other string) *pokerGrade {
	if !odds.Judged {
		return nil
	}
	lost, best := odds.Judgment.Lost(), odds.Judgment.Best()
	bb := lost / float64(big)
	if lost == 0 {
		return &pokerGrade{Name: "Correct", Class: "best", Tip: fmt.Sprintf("Nothing it was compared with was worth more against %s's actual cards.", other)}
	}
	g := pokerGrade{Lost: pokerSigned(-lost, 0), BigBlinds: bb}
	for n, level := range pokerGrades {
		if bb < level.Under {
			g.Name, g.Class = level.Name, level.Class
			from := 0.0
			if n > 0 {
				from = pokerGrades[n-1].Under
			}
			limit := fmt.Sprintf("from %s to %s big blinds", pokerTrim(from), pokerTrim(level.Under))
			if math.IsInf(level.Under, 1) {
				limit = fmt.Sprintf("%s big blinds or more", pokerTrim(from))
			}
			g.Tip = fmt.Sprintf("Against %s's actual cards, the best choice was to %s, worth %.0f chips more: %.0f ÷ %d = %.2f big blinds given up. %s: %s.",
				other, strings.ToLower(pokerActionName(best.Action)), lost, lost, big, bb, level.Name, limit)
			break
		}
	}
	return &g
}

func pokerTrim(v float64) string {
	return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0")
}

func pokerActionName(a poker.Action) string {
	return [...]string{"Fold", "Check", "Call", "Bet", "Raise"}[a]
}

// pokerMathRow is one line of a move's arithmetic.
type pokerMathRow struct {
	Name, Tip string
	Terms     []pokerMathTerm
}

// pokerMathTerm is a sum worked through to its answer, what the answer is about, and how it was counted. Tag marks
// the best choice and the one made.
type pokerMathTerm struct {
	Work, Answer, Class, Note, Tip, Tag string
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

// pokerCounted is how a tally was counted, worked through.
func pokerCounted(t poker.Tally, me string, board int, random bool) string {
	share := 100 * t.Share()
	deals := pokerThousands(t.Deals)
	sum := fmt.Sprintf("%s ÷ %s = %.1f%%", pokerThousands(t.Wins), deals, share)
	if t.Splits > 0 {
		sum = fmt.Sprintf("(%s + %d ÷ 2) ÷ %s = %.1f%%", pokerThousands(t.Wins), t.Splits, deals, share)
	}
	margin := fmt.Sprintf(", give or take %.1f points 95%% of the time, since it's a sample", 196*math.Sqrt(t.Share()*(1-t.Share())/float64(t.Deals)))
	switch {
	case random:
		return fmt.Sprintf("From %s random deals of the other player's two cards and the shared cards still to come, %s won %s and split %d: %s%s.", deals, me, pokerThousands(t.Wins), t.Splits, sum, margin)
	case t.Sampled:
		return fmt.Sprintf("From %s random boards, %s won %s and split %d: %s%s.", deals, me, pokerThousands(t.Wins), t.Splits, sum, margin)
	case board == 3:
		return fmt.Sprintf("Counted over all %d ways the turn and river can fall: %s wins %d and splits %d, so %s.", t.Deals, me, t.Wins, t.Splits, sum)
	case board == 4:
		return fmt.Sprintf("Counted over the %d cards the river can be: %d win for %s, the cards poker players call outs, and %d split, so %s.", t.Deals, t.Wins, me, t.Splits, sum)
	case t.Wins == 1:
		return fmt.Sprintf("Every card is out and %s has the better hand.", me)
	case t.Splits == 1:
		return "Every card is out and the hands tie, splitting the pot."
	}
	return fmt.Sprintf("Every card is out and %s has the worse hand.", me)
}

// pokerThousands writes a count with commas between its thousands.
func pokerThousands(n int) string {
	text := fmt.Sprint(n)
	for i := len(text) - 3; i > 0; i -= 3 {
		text = text[:i] + "," + text[i:]
	}
	return text
}

func pokerMathOf(odds pokerOdds, me, other string) []pokerMathRow {
	tallies := [2]poker.Tally{odds.Random, odds.Real}
	chances := [2]float64{pokerChance(odds.Random), pokerChance(odds.Real)}
	against := [2]string{"vs a random hand", "vs " + other + "'s actual cards"}
	win := pokerMathRow{Name: "Win chance", Tip: fmt.Sprintf("How often %s's cards win if both players stay in to the end, a split counting as half. Against a random hand is what %s could work out at the time. Against %s's actual cards is hindsight, since they were hidden. Tap a number to see how it was counted.", me, me, other)}
	for n, t := range tallies {
		win.Terms = append(win.Terms, pokerMathTerm{Answer: fmt.Sprintf("%.0f%%", 100*chances[n]), Note: against[n], Tip: pokerCounted(t, me, len(odds.Board), n == 0)})
	}
	pot, call, extra := odds.Pot, odds.ToCall, odds.Extra()
	prize := odds.Prize()
	var rows []pokerMathRow
	if call > 0 {
		work := fmt.Sprintf("%d ÷ (%d + %d) =", call, pot, call)
		tip := "What calling costs as a share of the pot it plays for: cost ÷ (pot + cost). Calling wins chips on average when the chance of winning is higher, if no more bets go in."
		if short := pot + call - prize; short > 0 {
			work = fmt.Sprintf("%d ÷ (%d + %d − %d) =", call, pot, call, short)
			tip += fmt.Sprintf(" %d chips of the bet are more than %s has, so they go back and aren't played for.", short, me)
		}
		rows = append(rows, pokerMathRow{"Pot odds", tip, []pokerMathTerm{{Work: work, Answer: fmt.Sprintf("%.1f%%", 100*float64(call)/float64(prize)), Note: "needed to call"}}})
	}
	switch odds.Action {
	case poker.Check:
		rows = append(rows, win)
	case poker.Call, poker.Fold:
		ev := pokerMathRow{Name: "Call EV", Tip: "Chips the call wins on average compared with folding, if no more bets go in: chance × (pot + cost) − cost."}
		if odds.Action == poker.Fold {
			ev.Tip = "What calling instead would have won on average compared with folding, if no more bets went in: chance × (pot + cost) − cost. Above zero, the fold gave those chips up."
		}
		for n, chance := range chances {
			value := math.Round(chance*float64(prize) - float64(call))
			ev.Terms = append(ev.Terms, pokerMathTerm{Work: fmt.Sprintf("%.2f × %d − %d =", chance, prize, call), Answer: pokerSigned(value, 0), Class: pokerSignClass(value), Note: against[n]})
		}
		rows = append(rows, win, ev)
	case poker.Bet, poker.Raise:
		passive, size := "checking", pokerMathRow{"Size", "The bet as a multiple of the pot before it.", []pokerMathTerm{{
			Work: fmt.Sprintf("%d ÷ %d =", extra, pot), Answer: fmt.Sprintf("%.2f×", float64(extra)/float64(pot)), Note: "the pot",
		}}}
		if call > 0 {
			passive = "just calling"
			size = pokerMathRow{"Size", fmt.Sprintf("How much more than calling the raise puts in, as a multiple of the pot after calling %d. A raise of 1× is the size of the pot.", call), []pokerMathTerm{{
				Work: fmt.Sprintf("%d ÷ %d =", extra, prize), Answer: fmt.Sprintf("%.2f×", float64(extra)/float64(prize)), Note: "the pot after calling",
			}}}
		}
		called := pokerMathRow{Name: "If called", Tip: fmt.Sprintf("What the %s gains over %s when %s calls, if no more bets go in: extra × (2 × chance − 1). It only gains when called by winning more than half the time. Someone who calls usually holds better than random cards, so against a real player the first number is usually lower.", strings.ToLower(pokerActionName(odds.Action)), passive, other)}
		folds := pokerMathRow{Name: "Folds needed", Tip: fmt.Sprintf("How often %s has to fold for this to beat %s: loss when called ÷ (gain when they fold + loss when called). A fold wins the share of the pot these cards wouldn't have: pot × (1 − chance). With no chance at all it's the classic bluff formula, bet ÷ (pot + bet).", other, passive)}
		for n, chance := range chances {
			gain := math.Round(float64(extra) * (2*chance - 1))
			called.Terms = append(called.Terms, pokerMathTerm{Work: fmt.Sprintf("%d × (2 × %.2f − 1) =", extra, chance), Answer: pokerSigned(gain, 0), Class: pokerSignClass(gain), Note: against[n]})
			if gain >= 0 {
				folds.Terms = append(folds.Terms, pokerMathTerm{Answer: "none", Note: against[n]})
				continue
			}
			loss, fold := -gain, math.Round(float64(prize)*(1-chance))
			folds.Terms = append(folds.Terms, pokerMathTerm{Work: fmt.Sprintf("%.0f ÷ (%.0f + %.0f) =", loss, fold, loss), Answer: fmt.Sprintf("%.0f%%", 100*loss/(fold+loss)), Note: against[n]})
		}
		rows = append(rows, size, win, called, folds)
	}
	if odds.Judged {
		rows = append(rows, pokerOptionsRow(odds, other))
	}
	return rows
}

// pokerOptionsRow lists what each choice the player had was worth against the other player's actual cards.
func pokerOptionsRow(odds pokerOdds, other string) pokerMathRow {
	j := odds.Judgment
	row := pokerMathRow{Name: "Options", Tip: fmt.Sprintf("What each choice was worth on average against %s's actual cards, in chips compared with folding, if no more bets went in after it: chance × the pot played for − chips put in. A bet or raise counts the way %s answered it. Judging play by what you'd do if you could see the other cards is Sklansky's fundamental theorem of poker.", other, other)}
	options := slices.Clone(j.Options)
	slices.SortFunc(options, func(a, b poker.Option) int { return cmp.Compare(a.Action, b.Action) })
	best := j.Best()
	for _, o := range options {
		worth := math.Round(o.Worth)
		term := pokerMathTerm{Work: pokerActionName(o.Action), Answer: pokerSigned(worth, 0), Class: pokerSignClass(worth)}
		if o.Action == odds.Action && (o.Action == poker.Bet || o.Action == poker.Raise) {
			term.Note = other + " called"
			if j.Folded {
				term.Note = other + " folded"
			}
		}
		switch {
		case o.Action == best.Action && o.Action == odds.Action:
			term.Tag = "made, best"
		case o.Action == best.Action:
			term.Tag = "best"
		case o.Action == odds.Action:
			term.Tag = "made"
		}
		row.Terms = append(row.Terms, term)
	}
	return row
}

// pokerDecisions adds up how a player's judged moves went.
type pokerDecisions struct {
	Judged, Good int
	// Lost is the big blinds given up on calls, on folds, and on bets and raises.
	Lost   [3]float64
	Grades map[string]int
}

func (d *pokerDecisions) add(action poker.Action, g *pokerGrade) {
	if g == nil {
		return
	}
	d.Judged++
	if g.BigBlinds < pokerGrades[0].Under {
		d.Good++
	}
	kind := 2
	switch action {
	case poker.Call:
		kind = 0
	case poker.Fold:
		kind = 1
	}
	d.Lost[kind] += g.BigBlinds
	if d.Grades == nil {
		d.Grades = map[string]int{}
	}
	d.Grades[g.Name]++
}

// pokerDecisionsOf judges every move of a match, without the rest of the arithmetic the match page shows.
func pokerDecisionsOf(game *pokerGame) [2]pokerDecisions {
	var decisions [2]pokerDecisions
	for n, start := range pokerStarts(game) {
		h := game.Hands[n]
		spots := poker.Spots(h, start)
		for k, s := range spots {
			j, ok := poker.Judge(spots, k, pokerChance(poker.Versus(h.Cards[s.Seat], h.Cards[1-s.Seat], s.Board)))
			decisions[s.Seat].add(s.Action, pokerGradeOf(pokerOdds{Spot: s, Judgment: j, Judged: ok}, h.Big, game.Players[1-s.Seat].Name))
		}
	}
	return decisions
}

func (d *pokerDecisions) merge(o pokerDecisions) {
	d.Judged += o.Judged
	d.Good += o.Good
	for n := range d.Lost {
		d.Lost[n] += o.Lost[n]
	}
	for name, n := range o.Grades {
		if d.Grades == nil {
			d.Grades = map[string]int{}
		}
		d.Grades[name] += n
	}
}

// pokerJudged keeps every saved match's decisions once worked out, since a finished match never changes.
var pokerJudged sync.Map

func pokerDecisionsCached(game *pokerGame) [2]pokerDecisions {
	if game.ID == 0 {
		return pokerDecisionsOf(game)
	}
	if d, ok := pokerJudged.Load(game.ID); ok {
		return d.([2]pokerDecisions)
	}
	d := pokerDecisionsOf(game)
	pokerJudged.Store(game.ID, d)
	return d
}

// pokerAccuracy is the share of a player's judged moves that were good.
var pokerAccuracy = pokerMetric{Name: "Accuracy", Title: "Good decisions",
	About: "Share of judged moves that gave up less than half a big blind against the best choice, measured against the other player's actual cards. Checks aren't judged."}

func pokerAccuracyOf(d *pokerDecisions) pokerValue {
	v := pokerShare(poker.Ratio{Did: d.Good, Could: d.Judged})
	if d.Judged > 0 {
		v.Tip = fmt.Sprintf("%d good of %d judged moves = %.0f%%\n95%% interval: %.0f%% to %.0f%% (Wilson)", d.Good, d.Judged, 100*v.Share, 100*v.Low, 100*v.High)
	}
	return v
}

// pokerDecisionTiles is a player's decisions over many hands, with what they gave up per 100 hands.
func pokerDecisionTiles(d *pokerDecisions, hands int) pokerTileGroup {
	group := pokerTileGroup{Name: "Decisions", Tiles: []pokerTile{{pokerAccuracy, pokerAccuracyOf(d)}}}
	per := func(bb float64, what string) pokerValue {
		v := pokerBigBlinds(-100*bb/float64(max(hands, 1)), "bb/100")
		v.Tip = fmt.Sprintf("%.1f big blinds given up %s over %d hands = %s per 100 hands", bb, what, hands, pokerSigned(-100*bb/float64(max(hands, 1)), 1))
		return v
	}
	group.Tiles = append(group.Tiles, pokerTile{pokerMetric{Name: "EV lost", Title: "Given up per 100 hands",
		About: "Big blinds given up against the best choice on every judged move, per 100 hands: what a player who could see the other cards would have saved or won on average."}, per(d.total(), "on every judged move")})
	for n, kind := range []string{"calls", "folds", "bets and raises"} {
		group.Tiles = append(group.Tiles, pokerTile{pokerMetric{Title: "Given up on " + kind, About: fmt.Sprintf("The part of the big blinds given up per 100 hands that came from %s.", kind)}, per(d.Lost[n], "on "+kind)})
	}
	return group
}

func (d *pokerDecisions) total() float64 {
	return d.Lost[0] + d.Lost[1] + d.Lost[2]
}

// pokerDecisionGroup compares two players' judged moves.
func pokerDecisionGroup(d [2]pokerDecisions) pokerCompareGroup {
	group := pokerCompareGroup{Name: "Decisions"}
	add := func(name, title, about string, value func(d *pokerDecisions) pokerValue) {
		group.Rows = append(group.Rows, pokerCompareRow{pokerMetric{Name: name, Title: title, About: about}, [2]pokerValue{value(&d[0]), value(&d[1])}})
	}
	lost := func(bb float64, what string) pokerValue {
		v := pokerBigBlinds(-bb, "big blinds")
		v.Tip = fmt.Sprintf("%.2f big blinds given up %s, against the best choice each time", bb, what)
		return v
	}
	add(pokerAccuracy.Name, pokerAccuracy.Title, pokerAccuracy.About, pokerAccuracyOf)
	add("EV lost", "Big blinds given up",
		"What every judged move gave up against the best choice, added up in big blinds: the chips a player who could see the other cards would have saved or won on average.",
		func(d *pokerDecisions) pokerValue { return lost(d.total(), "on every judged move") })
	for n, kind := range []string{"calls", "folds", "bets and raises"} {
		add("", "Given up on "+kind, fmt.Sprintf("The part of the big blinds given up that came from %s.", kind),
			func(d *pokerDecisions) pokerValue { return lost(d.Lost[n], "on "+kind) })
	}
	for _, level := range pokerGrades[1:] {
		add("", level.Plural, fmt.Sprintf("Moves that gave up %s.", pokerGradeRange(level.Name)),
			func(d *pokerDecisions) pokerValue {
				n := d.Grades[level.Name]
				return pokerValue{Text: fmt.Sprint(n), Tip: fmt.Sprintf("%d of %d judged moves", n, d.Judged)}
			})
	}
	return group
}

func pokerGradeRange(name string) string {
	for n, level := range pokerGrades {
		if level.Name != name {
			continue
		}
		if math.IsInf(level.Under, 1) {
			return fmt.Sprintf("%s big blinds or more", pokerTrim(pokerGrades[n-1].Under))
		}
		return fmt.Sprintf("from %s to %s big blinds", pokerTrim(pokerGrades[n-1].Under), pokerTrim(level.Under))
	}
	return ""
}
