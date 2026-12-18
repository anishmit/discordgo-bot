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
// river, every river card on the turn, and on the flop every turn card with rivers river cards each, drawn the same
// way for the same board, so the turn, which settles most draws, is never left to chance.
func (s *comboSpace) runouts(rivers int) []runout {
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
	switch len(s.board) {
	case 5:
		boards = [][]Card{s.board}
	case 4:
		for _, c := range deck {
			boards = append(boards, append(slices.Clone(s.board), c))
		}
	default:
		var seed uint64
		for _, c := range s.board {
			seed = seed*53 + uint64(c) + 1
		}
		rng := rand.New(rand.NewPCG(seed, 99))
		for i, turn := range deck {
			rest := slices.Concat(deck[:i], deck[i+1:])
			rng.Shuffle(len(rest), func(a, b int) { rest[a], rest[b] = rest[b], rest[a] })
			for _, river := range rest[:rivers] {
				boards = append(boards, append(slices.Clone(s.board), turn, river))
			}
		}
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

// postflopBets are the bets the solution considers on each street after the flop, as shares of the pot, by the
// number of shared cards, and postflopAllIn how many times the pot, after calling, going all in may risk.
var (
	postflopBets  = [...][]float64{3: {0.33, 0.75}, 4: {0.6, 1.2}, 5: {0.4, 0.8, 1.5}}
	postflopAllIn = [...]float64{3: 1.2, 4: 1.8, 5: 2.5}
)

// postflopSizes are the totals the solution considers betting or raising to after the flop with cards shared cards:
// the street's bets, and a raise to three times the bet faced, which can be raised once more. A size that would put in 60% of the most that can go in goes all in instead. Going all in is left out where
// it risks much more than the pot, since a player only gets called there by hands that beat them.
func postflopSizes(cards int) func(s bettingState, most float64) []float64 {
	return func(s bettingState, most float64) []float64 {
		bet, faced := s.bets[s.actor], s.bets[1-s.actor]
		var sizes []float64
		switch {
		case faced == 0:
			for _, share := range postflopBets[cards] {
				sizes = append(sizes, share*s.pot)
			}
		case s.raises < 3:
			sizes = append(sizes, 3*faced-2*bet)
		}
		var keep []float64
		allIn := most-faced <= postflopAllIn[cards]*(s.pot+faced-bet)
		for _, to := range sizes {
			if to >= 0.6*most {
				allIn = true
				continue
			}
			keep = append(keep, to)
		}
		if allIn {
			keep = append(keep, most)
		}
		return keep
	}
}

// postflopTree is a betting round after the flop from state s with cards shared cards, ending in a showdown on the
// river.
func postflopTree(s bettingState, cards int) []tnode {
	end := leaf
	if cards == 5 {
		end = showdown
	}
	b := &betting{sizes: postflopSizes(cards), end: end}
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
