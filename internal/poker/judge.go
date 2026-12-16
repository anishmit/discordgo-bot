package poker

// An Option is a choice a player had and what it was worth on average, in chips compared with folding.
type Option struct {
	Action Action
	Worth  float64
}

// A Judgment compares a move with the other choices its player had, against the other player's actual cards:
// the hindsight that Sklansky's fundamental theorem of poker measures play by. Each choice is worth its share of
// the pot, less what it put in, if no more bets go in after it and the other player answers a bet or raise the
// way they did.
type Judgment struct {
	// Options are the choices compared, the move made first.
	Options []Option
	// Folded is whether the other player folded to the bet or raise.
	Folded bool
}

// Best is the option worth the most, the move made if nothing was worth more.
func (j Judgment) Best() Option {
	best := j.Options[0]
	for _, o := range j.Options[1:] {
		if o.Worth > best.Worth {
			best = o
		}
	}
	return best
}

// Lost is what the move made gave up against the best option.
func (j Judgment) Lost() float64 {
	return j.Best().Worth - j.Options[0].Worth
}

// Judge compares the move at spots[k] with the other choices its player had, given chance, their share of the pot
// against the other player's cards as Versus counts it. Checks aren't judged, since nobody can know how the other
// player would have answered a bet instead.
func Judge(spots []Spot, k int, chance float64) (Judgment, bool) {
	s := spots[k]
	stay := Option{Check, chance*float64(s.Prize()) - float64(s.ToCall)}
	if s.ToCall > 0 {
		stay.Action = Call
	}
	var j Judgment
	switch s.Action {
	case Check:
		return j, false
	case Fold:
		j.Options = []Option{{Fold, 0}, stay}
	case Call:
		j.Options = []Option{stay, {Fold, 0}}
	default:
		j.Folded = k+1 < len(spots) && spots[k+1].Seat != s.Seat && spots[k+1].Action == Fold
		gain := float64(s.Extra()) * (2*chance - 1)
		if j.Folded {
			gain = float64(s.Prize()) * (1 - chance)
		}
		j.Options = []Option{{s.Action, stay.Worth + gain}, stay}
		if s.ToCall > 0 {
			j.Options = append(j.Options, Option{Fold, 0})
		}
	}
	return j, true
}
