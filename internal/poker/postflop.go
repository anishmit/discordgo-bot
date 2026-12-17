package poker

import (
	"math/rand/v2"
	"slices"
)

// A comboSpace is every two-card hand that doesn't use a card on the board.
type comboSpace struct {
	board []Card
	cards [][2]Card
	// at finds a hand's place in cards by its cards, lower card first, or -1.
	at [52][52]int32
}

func newComboSpace(board []Card) *comboSpace {
	s := &comboSpace{board: slices.Clone(board)}
	var dead [52]bool
	for _, c := range board {
		dead[c] = true
	}
	for a := range Card(52) {
		for b := range Card(52) {
			s.at[a][b] = -1
		}
	}
	for a := range Card(52) {
		for b := a + 1; b < 52; b++ {
			if !dead[a] && !dead[b] {
				s.at[a][b] = int32(len(s.cards))
				s.at[b][a] = int32(len(s.cards))
				s.cards = append(s.cards, [2]Card{a, b})
			}
		}
	}
	return s
}

// A runout is one way the board can finish: the hands it leaves possible, weakest first, with where each run of
// hands of equal strength ends.
type runout struct {
	order []int32
	end   []int32
}

// runouts lists the ways the board can finish that a betting round's end is valued over: the board itself on the
// river, and otherwise up to samples cards or pairs of cards to come, drawn the same way for the same board.
func (s *comboSpace) runouts(samples int) []runout {
	missing := 5 - len(s.board)
	var deck []Card
	var dead [52]bool
	for _, c := range s.board {
		dead[c] = true
	}
	for c := range Card(52) {
		if !dead[c] {
			deck = append(deck, c)
		}
	}
	var boards [][]Card
	switch missing {
	case 0:
		boards = [][]Card{s.board}
	case 1:
		for _, c := range deck {
			boards = append(boards, append(slices.Clone(s.board), c))
		}
	default:
		for i, c := range deck {
			for _, d := range deck[i+1:] {
				boards = append(boards, append(slices.Clone(s.board), c, d))
			}
		}
	}
	if len(boards) > samples {
		var seed uint64
		for _, c := range s.board {
			seed = seed*53 + uint64(c) + 1
		}
		rng := rand.New(rand.NewPCG(seed, 99))
		rng.Shuffle(len(boards), func(i, j int) { boards[i], boards[j] = boards[j], boards[i] })
		boards = boards[:samples]
	}
	outs := make([]runout, len(boards))
	scores := make([]uint32, len(s.cards))
	cards := make([]Card, 7)
	for r, board := range boards {
		var gone [52]bool
		for _, c := range board[len(s.board):] {
			gone[c] = true
		}
		copy(cards[2:], board)
		var order []int32
		for i, c := range s.cards {
			if gone[c[0]] || gone[c[1]] {
				continue
			}
			cards[0], cards[1] = c[0], c[1]
			scores[i] = strength(cards)
			order = append(order, int32(i))
		}
		slices.SortFunc(order, func(a, b int32) int {
			switch {
			case scores[a] < scores[b]:
				return -1
			case scores[a] > scores[b]:
				return 1
			}
			return 0
		})
		end := make([]int32, len(order))
		for i := len(order) - 1; i >= 0; i-- {
			if i == len(order)-1 || scores[order[i]] != scores[order[i+1]] {
				end[i] = int32(i + 1)
			} else {
				end[i] = end[i+1]
			}
		}
		outs[r] = runout{order, end}
	}
	return outs
}

// showdownShares adds to share each hand's winnings against opp's weights on one runout, counting a win as 1 and a
// tie as a half, and to seen the weight of opp's hands it could be up against. A hand can't be up against one that
// shares a card with it, so each sum takes out the weight holding either of its cards, which counts the hand itself
// twice, and puts that back once.
func (s *comboSpace) showdownShares(r runout, opp, share, seen []float64) {
	var card, group [52]float64
	below := 0.0
	for i := 0; i < len(r.order); {
		j := int(r.end[i])
		members := r.order[i:j]
		sum := 0.0
		for _, x := range members {
			c, w := s.cards[x], opp[x]
			share[x] += below - card[c[0]] - card[c[1]]
			sum += w
			group[c[0]] += w
			group[c[1]] += w
		}
		for _, x := range members {
			c := s.cards[x]
			share[x] += (sum - group[c[0]] - group[c[1]] + opp[x]) / 2
		}
		for _, x := range members {
			c, w := s.cards[x], opp[x]
			group[c[0]], group[c[1]] = 0, 0
			below += w
			card[c[0]] += w
			card[c[1]] += w
		}
		i = j
	}
	for _, x := range r.order {
		c := s.cards[x]
		seen[x] += below - card[c[0]] - card[c[1]] + opp[x]
	}
}

// postflopEval values the ends of a betting round after the flop over its runouts. A round that ends with chips
// behind gives the player in position a little of the pot for acting last on the streets to come, more the more
// chips are left to bet.
func postflopEval(s *comboSpace, outs []runout, stack float64) func(n *tnode, p int, opp, out []float64) {
	share := make([]float64, len(s.cards))
	seen := make([]float64, len(s.cards))
	streetsLeft := 5 - len(s.board)
	return func(n *tnode, p int, opp, out []float64) {
		if n.kind == folded {
			win := n.pot - n.put[p]
			if n.folder == p {
				win = -n.put[p]
			}
			var card [52]float64
			total := 0.0
			for x, c := range s.cards {
				w := opp[x]
				total += w
				card[c[0]] += w
				card[c[1]] += w
			}
			for x, c := range s.cards {
				out[x] = win * (total - card[c[0]] - card[c[1]] + opp[x])
			}
			return
		}
		clear(share)
		clear(seen)
		for _, r := range outs {
			s.showdownShares(r, opp, share, seen)
		}
		edge := 0.0
		if n.kind == leaf {
			behind := stack - n.put[0]
			spr := behind / n.pot
			edge = 0.03 * float64(streetsLeft) * spr / (spr + 3)
			if p == 1 {
				edge = -edge
			}
		}
		k := float64(len(outs))
		for x := range out {
			out[x] = (share[x]*n.pot - seen[x]*n.put[p] + edge*n.pot*seen[x]) / k
		}
	}
}

// postflopSizes are the bets the solution considers after the flop besides all in, in chips: two thirds of the pot
// on the flop and turn, half the pot and the whole pot on the river, and raises to three times the bet faced, once
// a round on the flop and turn and twice on the river. A size that would put in 60% of the most that can go in is
// left to all in.
func postflopSizes(river bool) func(bet, faced, behind, pot float64, raises int) []float64 {
	return func(bet, faced, behind, pot float64, raises int) []float64 {
		most := bet + behind
		var sizes []float64
		switch {
		case faced == 0 && river:
			sizes = []float64{pot / 2, pot}
		case faced == 0:
			sizes = []float64{2 * pot / 3}
		case raises < 2 || river && raises < 3:
			sizes = []float64{3 * faced}
		}
		var keep []float64
		for _, to := range sizes {
			if to < 0.6*most {
				keep = append(keep, to)
			}
		}
		return keep
	}
}

// postflopTree is a betting round after the flop from state s, ending in a showdown on the river.
func postflopTree(s bettingState, river bool) []tnode {
	end := leaf
	if river {
		end = showdown
	}
	b := &betting{sizes: postflopSizes(river), end: end}
	b.build(s)
	return b.nodes
}

// subset is the space of only the hands in keep, in order.
func (s *comboSpace) subset(keep []int32) *comboSpace {
	sub := &comboSpace{board: s.board}
	for a := range Card(52) {
		for b := range Card(52) {
			sub.at[a][b] = -1
		}
	}
	for _, x := range keep {
		c := s.cards[x]
		sub.at[c[0]][c[1]] = int32(len(sub.cards))
		sub.at[c[1]][c[0]] = int32(len(sub.cards))
		sub.cards = append(sub.cards, c)
	}
	return sub
}
