package poker

import (
	"cmp"
	"fmt"
	"math/bits"
	"math/rand/v2"
	"slices"
	"strings"
)

type Card uint8

const (
	five = 3
	ace  = 12
)

var (
	rankSymbols = [...]string{"2", "3", "4", "5", "6", "7", "8", "9", "10", "J", "Q", "K", "A"}
	suitSymbols = [...]string{"♠", "♥", "♦", "♣"}
	rankNames   = [...]string{"two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "jack", "queen", "king", "ace"}
	rankPlurals = [...]string{"twos", "threes", "fours", "fives", "sixes", "sevens", "eights", "nines", "tens", "jacks", "queens", "kings", "aces"}
)

func newCard(rank, suit int) Card {
	return Card(rank*4 + suit)
}

func (c Card) rank() int {
	return int(c) / 4
}

func (c Card) suit() int {
	return int(c) % 4
}

func (c Card) String() string {
	return rankSymbols[c.rank()] + suitSymbols[c.suit()]
}

// Face is the rank as printed on the card, like "10", and the suit's letter: s, h, d or c.
func (c Card) Face() (rank, suit string) {
	return rankSymbols[c.rank()], string("shdc"[c.suit()])
}

func (c Card) MarshalText() ([]byte, error) {
	rank, suit := c.Face()
	return []byte(rank + suit), nil
}

func (c *Card) UnmarshalText(text []byte) error {
	if len(text) < 2 {
		return fmt.Errorf("poker: bad card %q", text)
	}
	rank := slices.Index(rankSymbols[:], string(text[:len(text)-1]))
	suit := strings.IndexByte("shdc", text[len(text)-1])
	if rank < 0 || suit < 0 {
		return fmt.Errorf("poker: bad card %q", text)
	}
	*c = newCard(rank, suit)
	return nil
}

// Describe names what hole makes with the board, or before the flop what the two cards are, like "ace-king suited".
func Describe(hole [2]Card, board []Card) string {
	if len(board) > 0 {
		return Best(append(hole[:], board...)).String()
	}
	high, low := hole[0], hole[1]
	if high.rank() < low.rank() {
		high, low = low, high
	}
	if high.rank() == low.rank() {
		return "a pair of " + rankPlurals[high.rank()]
	}
	text := rankNames[high.rank()] + "-" + rankNames[low.rank()]
	if high.suit() == low.suit() {
		return text + " suited"
	}
	return text + " offsuit"
}

func shuffledDeck() []Card {
	deck := make([]Card, 52)
	for i, n := range rand.Perm(len(deck)) {
		deck[i] = Card(n)
	}
	return deck
}

type category int

const (
	highCard category = iota
	pair
	twoPair
	threeOfAKind
	straight
	flush
	fullHouse
	fourOfAKind
	straightFlush
)

type Hand struct {
	category category
	// cards are ordered by how many share a rank and then by rank, so hands compare card by card.
	cards [5]Card
}

// Best takes five to seven cards.
func Best(cards []Card) Hand {
	var best Hand
	found := false
	for mask := range 1 << len(cards) {
		if bits.OnesCount(uint(mask)) != 5 {
			continue
		}
		chosen := make([]Card, 0, 5)
		for i, c := range cards {
			if mask>>i&1 == 1 {
				chosen = append(chosen, c)
			}
		}
		if h := evaluate(chosen); !found || h.Compare(best) > 0 {
			best, found = h, true
		}
	}
	return best
}

func evaluate(cards []Card) Hand {
	var counts [13]int
	isFlush := true
	for _, c := range cards {
		counts[c.rank()]++
		isFlush = isFlush && c.suit() == cards[0].suit()
	}
	slices.SortFunc(cards, func(a, b Card) int {
		return cmp.Or(cmp.Compare(counts[b.rank()], counts[a.rank()]), cmp.Compare(b.rank(), a.rank()))
	})
	h := Hand{cards: [5]Card(cards)}
	top := cards[0].rank()
	distinct := counts[top] == 1
	isStraight := distinct && top-cards[4].rank() == 4
	if distinct && top == ace && cards[1].rank() == five {
		isStraight = true
		h.cards = [5]Card{cards[1], cards[2], cards[3], cards[4], cards[0]}
	}
	switch {
	case isStraight && isFlush:
		h.category = straightFlush
	case counts[top] == 4:
		h.category = fourOfAKind
	case counts[top] == 3 && counts[cards[3].rank()] == 2:
		h.category = fullHouse
	case isFlush:
		h.category = flush
	case isStraight:
		h.category = straight
	case counts[top] == 3:
		h.category = threeOfAKind
	case counts[top] == 2 && counts[cards[2].rank()] == 2:
		h.category = twoPair
	case counts[top] == 2:
		h.category = pair
	}
	return h
}

func (h Hand) Compare(o Hand) int {
	if c := cmp.Compare(h.category, o.category); c != 0 {
		return c
	}
	for i := range h.cards {
		if c := cmp.Compare(h.cards[i].rank(), o.cards[i].rank()); c != 0 {
			return c
		}
	}
	return 0
}

func (h Hand) String() string {
	top := h.cards[0].rank()
	switch h.category {
	case straightFlush:
		if top == ace {
			return "a royal flush"
		}
		return "a straight flush, " + rankNames[top] + " high"
	case fourOfAKind:
		return "four of a kind, " + rankPlurals[top]
	case fullHouse:
		return "a full house, " + rankPlurals[top] + " full of " + rankPlurals[h.cards[3].rank()]
	case flush:
		return "a flush, " + rankNames[top] + " high"
	case straight:
		return "a straight, " + rankNames[top] + " high"
	case threeOfAKind:
		return "three of a kind, " + rankPlurals[top]
	case twoPair:
		return "two pair, " + rankPlurals[top] + " and " + rankPlurals[h.cards[2].rank()]
	case pair:
		return "a pair of " + rankPlurals[top]
	}
	return rankNames[top] + " high"
}

// Kicker is only for hands that read the same, naming the card that breaks the tie, like "ace kicker".
func (h Hand) Kicker(o Hand) string {
	if h.String() != o.String() {
		return ""
	}
	for i := range h.cards {
		if h.cards[i].rank() != o.cards[i].rank() {
			return rankNames[h.cards[i].rank()] + " kicker"
		}
	}
	return ""
}
