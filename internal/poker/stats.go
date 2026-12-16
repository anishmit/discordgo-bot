package poker

// A Ratio is how often something happened out of the times it could have.
type Ratio struct {
	Did, Could int
}

func (r *Ratio) count(did bool) {
	r.Could++
	if did {
		r.Did++
	}
}

// Stats are the numbers poker trackers keep on a player, added up over any number of hands. Winnings are in big
// blinds of the hand they were won in, so hands at different blinds add up fairly.
type Stats struct {
	Hands int
	Won   float64
	// AllInWon is Won with the luck taken out of all-ins: a hand whose chips all went in before the river counts
	// as winning the share of the pot the player's chance was worth at that moment.
	AllInWon float64
	// ShowdownWon and NoShowdownWon split Won by whether the hand reached showdown.
	ShowdownWon, NoShowdownWon float64
	// WonSquares and AllInSquares add up each hand's result squared, for how widely results vary.
	WonSquares, AllInSquares float64

	VPIP, PFR, ThreeBet, FoldToThreeBet, FourBet, FoldToFourBet, Steal, FoldToSteal, Limp Ratio
	CBet, FoldToCBet, RaiseCBet, DonkBet, CheckRaise                                      Ratio
	TurnCBet, FoldToTurnCBet, RiverCBet, FoldToRiverCBet                                  Ratio
	WTSD, WSD, WWSF                                                                       Ratio
	// Bets, Raises, Calls and Folds count actions after the flop, where aggression is measured.
	Bets, Raises, Calls, Folds int
}

// Add counts one hand for the player in seat, given the stacks both seats started it with.
func (s *Stats) Add(r *Result, seat int, start [2]int) {
	s.Hands++
	big := float64(r.Big)
	won := float64(r.Stacks[seat]-start[seat]) / big
	s.Won += won
	s.WonSquares += won * won
	if r.Showdown {
		s.ShowdownWon += won
	} else {
		s.NoShowdownWon += won
	}
	if all, ok := AllInOf(r); ok {
		pot, chance := float64(r.Won[0]+r.Won[1])/big, all.Chances[seat]
		won += chance*pot - float64(r.Won[seat])/big
	}
	s.AllInWon += won
	s.AllInSquares += won * won

	var (
		raises      = 1  // bets before the flop, counting the big blind
		aggressor   = -1 // the last player to raise before the flop
		threeBettor = -1 // who made the third bet before the flop
		opened      bool // the player made the first raise before the flop
		flopBet     = -1 // who bet first on the flop
		cbet        bool // that first flop bet was a continuation bet
		checked     bool // the player checked the flop before anyone bet
		answered    bool // the player has acted on the first flop bet
		// From the flop on: who can make a continuation bet on this street, who bet first on it, whether that was a
		// continuation bet, and whether the other player has answered it and called.
		lead, opener          = -1, -1
		continuation, replied bool
		kept                  bool
		vpip, pfr             bool
		folded                bool
		acted                 [2]bool
		street                = Preflop
	)
	replay(r, start, func(m Move, stack, bet [2]int) {
		if m.Street != street {
			switch {
			case m.Street == Flop:
				lead = aggressor
			case continuation && kept:
				lead = opener
			default:
				lead = -1
			}
			opener, continuation, replied, kept = -1, false, false, false
			street, acted = m.Street, [2]bool{}
		}
		p, o := m.Seat, 1-m.Seat
		aggressive := m.Action == Bet || m.Action == Raise
		canRaise := stack[o] > 0 && stack[p]+bet[p] > bet[o]
		mine := p == seat
		switch {
		case mine && m.Street == Preflop:
			if !acted[p] {
				s.VPIP.Could++
				s.PFR.Could++
				if p == r.Button {
					s.Steal.count(aggressive)
					s.Limp.count(m.Action == Call)
				} else if raises == 2 {
					s.FoldToSteal.count(m.Action == Fold)
				}
			}
			switch {
			case raises == 2 && aggressor == o && canRaise:
				s.ThreeBet.count(aggressive)
			case raises == 3 && opened:
				s.FoldToThreeBet.count(m.Action == Fold)
				if canRaise {
					s.FourBet.count(aggressive)
				}
			case raises == 4 && threeBettor == p:
				s.FoldToFourBet.count(m.Action == Fold)
			}
			vpip = vpip || m.Action == Call || aggressive
			pfr = pfr || aggressive
			folded = folded || m.Action == Fold
		case mine && m.Street == Flop:
			switch {
			case !acted[p] && flopBet < 0 && aggressor == p:
				s.CBet.count(aggressive)
			case !acted[p] && flopBet < 0 && aggressor == o && !acted[o]:
				s.DonkBet.count(aggressive)
			}
			if flopBet == o && !answered {
				answered = true
				if cbet {
					s.FoldToCBet.count(m.Action == Fold)
					if canRaise {
						s.RaiseCBet.count(m.Action == Raise)
					}
				}
				if checked && canRaise {
					s.CheckRaise.count(m.Action == Raise)
				}
			}
			checked = checked || !acted[p] && flopBet < 0 && m.Action == Check
		case mine && m.Street >= Turn:
			bets, folds := &s.TurnCBet, &s.FoldToTurnCBet
			if m.Street == River {
				bets, folds = &s.RiverCBet, &s.FoldToRiverCBet
			}
			if !acted[p] && opener < 0 && lead == p {
				bets.count(aggressive)
			}
			if opener == o && continuation && !replied {
				folds.count(m.Action == Fold)
			}
		}
		if opener == o && continuation && !replied {
			replied, kept = true, m.Action == Call
		}
		if m.Action == Bet && opener < 0 && m.Street >= Flop {
			opener, continuation = p, p == lead && !acted[p]
		}
		if aggressive && m.Street == Preflop {
			raises++
			aggressor = p
			opened = opened || mine && raises == 2
			if raises == 3 {
				threeBettor = p
			}
		}
		if m.Action == Bet && m.Street == Flop {
			flopBet, cbet = p, p == aggressor && !acted[p]
		}
		acted[p] = true
	})
	if vpip {
		s.VPIP.Did++
	}
	if pfr {
		s.PFR.Did++
	}

	for _, m := range r.Moves {
		if m.Seat != seat || m.Street == Preflop {
			continue
		}
		switch m.Action {
		case Bet:
			s.Bets++
		case Raise:
			s.Raises++
		case Call:
			s.Calls++
		case Fold:
			s.Folds++
		}
	}
	if len(r.Board) >= 3 && !folded {
		s.WTSD.count(r.Showdown)
		s.WWSF.count(r.Won[seat] > 0)
	}
	if r.Showdown {
		s.WSD.count(r.Won[seat] > 0)
	}
}

// A Spot is a move with what the player could see when they made it.
type Spot struct {
	Move
	// Board is the shared cards that were out.
	Board []Card
	// Pot is every chip put in so far, ToCall what staying in cost, Stacks the chips each seat had behind, and
	// Bets what each seat had put in on this street.
	Pot, ToCall int
	Stacks      [2]int
	Bets        [2]int
}

// Prize is the pot a call plays for: the pot and the call, without the part of the bet the caller can't match,
// which goes back.
func (s Spot) Prize() int {
	return s.Pot + s.ToCall - max(s.Bets[1-s.Seat]-s.Bets[s.Seat]-s.ToCall, 0)
}

// Spots replays a hand's moves, given the stacks the seats started it with.
func Spots(r *Result, start [2]int) []Spot {
	var spots []Spot
	shown := [...]int{0, 3, 4, 5}
	replay(r, start, func(m Move, stack, bet [2]int) {
		spots = append(spots, Spot{
			Move:   m,
			Board:  r.Board[:min(shown[m.Street], len(r.Board))],
			Pot:    start[0] + start[1] - stack[0] - stack[1],
			ToCall: max(min(bet[1-m.Seat]-bet[m.Seat], stack[m.Seat]), 0),
			Stacks: stack,
			Bets:   bet,
		})
	})
	return spots
}

// replay walks a hand's moves, showing what each seat had behind and had bet on the street before each one.
func replay(r *Result, start [2]int, visit func(m Move, stack, bet [2]int)) {
	stack, bet := start, [2]int{}
	post := func(seat, blind int) {
		bet[seat] = min(blind, stack[seat])
		stack[seat] -= bet[seat]
	}
	post(r.Button, r.Small)
	post(1-r.Button, r.Big)
	street := Preflop
	for _, m := range r.Moves {
		if m.Street != street {
			street, bet = m.Street, [2]int{}
		}
		visit(m, stack, bet)
		switch m.Action {
		case Call:
			stack[m.Seat] -= m.Amount
			bet[m.Seat] += m.Amount
		case Bet, Raise:
			stack[m.Seat] -= m.Amount - bet[m.Seat]
			bet[m.Seat] = m.Amount
		}
	}
}
