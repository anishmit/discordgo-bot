package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"google.golang.org/genai"
	"google.golang.org/genai/interactions/models/interactions"

	"github.com/anishmit/discordgo-bot/internal/clients"
	"github.com/anishmit/discordgo-bot/internal/database"
	"github.com/anishmit/discordgo-bot/internal/poker"
)

const (
	pokerCoachModel    = interactions.ModelGemini38Flash
	pokerCoachThinking = genai.ThinkingLevelHigh
	pokerCoachTimeout  = 15 * time.Minute
)

const (
	addPokerReviewSQL   = `ALTER TABLE poker_games ADD COLUMN IF NOT EXISTS analysis jsonb`
	claimPokerReviewSQL = `UPDATE poker_games SET analysis = jsonb_build_object('status', 'pending', 'since', $2::bigint) WHERE id = $1 AND analysis IS NULL`
	savePokerReviewSQL  = `UPDATE poker_games SET analysis = $2 WHERE id = $1`
	selectUnreviewedSQL = `SELECT id, game FROM poker_games WHERE analysis IS NULL ORDER BY id`
)

// pokerReview is a coach's written review of a match. Until it's written, or if writing it failed, it has only
// a Status.
type pokerReview struct {
	Status string `json:"status,omitempty"`
	// Since is when a pending review started, in Unix milliseconds.
	Since   int64              `json:"since,omitempty"`
	Summary string             `json:"summary,omitempty"`
	Players []pokerPlayerNotes `json:"players,omitempty"`
	Hands   []pokerHandNotes   `json:"hands,omitempty"`
}

type pokerPlayerNotes struct {
	Seat         int      `json:"seat"`
	Summary      string   `json:"summary"`
	Strengths    []string `json:"strengths"`
	Improvements []string `json:"improvements"`
}

type pokerHandNotes struct {
	Hand    int              `json:"hand"`
	Summary string           `json:"summary"`
	Moves   []pokerMoveNotes `json:"moves"`
}

// pokerMoveNotes is the coach's take on one move, which is its place in the hand's moves.
type pokerMoveNotes struct {
	Move    int    `json:"move"`
	Verdict string `json:"verdict"`
	Comment string `json:"comment"`
	Better  string `json:"better,omitempty"`
}

const pokerCoachPrompt = `You are a poker coach reviewing a heads-up no-limit Texas hold'em match between two friends who play on Discord. Your readers know mathematics well but almost nothing about poker, so write plainly, reason with probabilities, pot odds and expected value, and say what any poker term means the first time you use it.

Judge every decision only by what the player could know when they made it: their own two cards, the shared cards out so far, the pot, the bets, and how the other player had acted. You're also told the other player's actual cards and each player's real chance of winning at every point. Use those only to explain how a hand turned out, never to call a decision right or wrong.

The numbers you're given are exact, so use them rather than working out your own. "Chance against a random hand" is the probability of winning at showdown against two unknown cards, a rough guide to strength; someone who bets or raises usually holds better than random cards, so discount it against aggression. "Pot odds" is the share of the pot a call plays for that the call costs: a call pays off on average when the chance of winning beats it. A call's worth is the chance of winning times that pot, less the cost, if no more bets go in. "Folds needed" is how often a bet must make the other player fold to profit if it never wins when called.

Keep heads-up play in mind. With only two players, average hands are strong, so the button should play most hands and the big blind should defend often. As the blinds grow and stacks fall under about 15 big blinds, going all in or folding before the flop becomes the main strategy.

For every move give a verdict: "good" for a strong decision, "fine" for a reasonable one, "mistake" for one clearly worse than an alternative, or "blunder" for a costly error. Readers see every move's arithmetic beside your comment: the pot odds, both chances of winning, what calling was worth, a bet's size and the folds it needed. So don't recite those numbers; in one sentence, say what they mean for the decision, or what else decided it, like position, stack sizes or what the other player's betting suggested. For a mistake or a blunder, or whenever there was a clearly better choice, put what would have been better in "better". Number moves exactly as given, but readers never see those numbers, so in your writing describe a move in words, like "the river call in hand 6", never by its number. Summarise each hand in one sentence. For each player, by seat, write an overall assessment, two or three strengths, and three specific things to work on that cite hands by number. Finish with a short story of the match in the summary.`

var pokerReviewSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"hands": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"hand":    map[string]any{"type": "integer"},
					"summary": map[string]any{"type": "string"},
					"moves": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"move":    map[string]any{"type": "integer"},
								"verdict": map[string]any{"type": "string", "enum": []string{"good", "fine", "mistake", "blunder"}},
								"comment": map[string]any{"type": "string"},
								"better":  map[string]any{"type": "string"},
							},
							"required": []string{"move", "verdict", "comment"},
						},
					},
				},
				"required": []string{"hand", "summary", "moves"},
			},
		},
		"players": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"seat":         map[string]any{"type": "integer"},
					"summary":      map[string]any{"type": "string"},
					"strengths":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"improvements": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
				"required": []string{"seat", "summary", "strengths", "improvements"},
			},
		},
		"summary": map[string]any{"type": "string"},
	},
	"required": []string{"hands", "players", "summary"},
}

// pokerVerdict is how the site shows one of the coach's verdicts.
type pokerVerdict struct {
	Name, Plural, Class, Tip string
}

var pokerVerdictOrder = []string{"good", "fine", "mistake", "blunder"}

var pokerVerdicts = map[string]pokerVerdict{
	"good":    {"Good", "Good", "good", "A strong decision given what they could see at the time."},
	"fine":    {"Fine", "Fine", "fine", "A reasonable decision: nothing else was clearly better."},
	"mistake": {"Mistake", "Mistakes", "mistake", "Clearly worse than another choice they had."},
	"blunder": {"Blunder", "Blunders", "blunder", "A costly error: another choice was much better."},
}

// pokerTally is how many of a player's moves, or a hand's, got a verdict.
type pokerTally struct {
	pokerVerdict
	Count int
}

func (t pokerTally) Label() string {
	if t.Count == 1 {
		return "1 " + t.Name
	}
	return fmt.Sprintf("%d %s", t.Count, t.Plural)
}

func pokerTallies(counts map[string]int) []pokerTally {
	var tallies []pokerTally
	for _, verdict := range pokerVerdictOrder {
		if counts[verdict] > 0 {
			tallies = append(tallies, pokerTally{pokerVerdicts[verdict], counts[verdict]})
		}
	}
	return tallies
}

// pokerCoachView is the coach's review as the match page shows it. State says why there's no review, if there
// isn't one.
type pokerCoachView struct {
	State   string
	Summary string
	Players []pokerCoachPlayer
}

type pokerCoachPlayer struct {
	Player                  pokerPlayer
	Color                   string
	Summary                 string
	Strengths, Improvements []string
	Tally                   []pokerTally
}

func pokerCoachOf(game *pokerGame) pokerCoachView {
	r := game.Review
	switch {
	case r == nil:
		return pokerCoachView{State: "waiting"}
	case r.Status == "pending" && time.Since(time.UnixMilli(r.Since)) > pokerCoachTimeout+time.Minute:
		return pokerCoachView{State: "failed"}
	case r.Status != "":
		return pokerCoachView{State: r.Status}
	}
	counts := [2]map[string]int{{}, {}}
	hands := map[int]*poker.Result{}
	for _, h := range game.Hands {
		hands[h.Number] = h
	}
	for _, notes := range r.Hands {
		h := hands[notes.Hand]
		for _, m := range notes.Moves {
			if h != nil && m.Move >= 0 && m.Move < len(h.Moves) {
				counts[h.Moves[m.Move].Seat][m.Verdict]++
			}
		}
	}
	view := pokerCoachView{Summary: r.Summary}
	for seat, player := range game.Players {
		coached := pokerCoachPlayer{Player: player, Color: pokerPlayerColor[seat], Tally: pokerTallies(counts[seat])}
		for _, notes := range r.Players {
			if notes.Seat == seat {
				coached.Summary, coached.Strengths, coached.Improvements = notes.Summary, notes.Strengths, notes.Improvements
			}
		}
		view.Players = append(view.Players, coached)
	}
	return view
}

// pokerBrief writes a match out for the coach: every hand, and for every move what the player could see, the
// numbers that bear on it, and in hindsight how it really stood.
func pokerBrief(game *pokerGame) string {
	var b strings.Builder
	name := func(seat int) string { return game.Players[seat].Name }
	starts := pokerStarts(game)
	fmt.Fprintf(&b, "Seat 0 is %s and seat 1 is %s.", name(0), name(1))
	if len(starts) > 0 {
		fmt.Fprintf(&b, " Each started with %d chips; the blinds started at %d/%d and rose every %d hands.", starts[0][0], game.Hands[0].Small, game.Hands[0].Big, poker.HandsPerLevel)
	}
	fmt.Fprintf(&b, " %s won: %s.\n", name(game.Winner), pokerEnding(game))
	stats := pokerStatsOf(game)
	for seat := range game.Players {
		var parts []string
		for _, m := range pokerPick(pokerGroups(false), "Won", "VPIP", "PFR", "AFq", "WTSD", "W$SD") {
			parts = append(parts, fmt.Sprintf("%s %s", m.Name, m.value(&stats[seat]).Text))
		}
		fmt.Fprintf(&b, "%s over the match: %s.\n", name(seat), strings.Join(parts, ", "))
	}
	for n, h := range game.Hands {
		start := starts[n]
		big := float64(h.Big)
		fmt.Fprintf(&b, "\nHand %d. Blinds %d/%d. %s has the button: they post the small blind, act first before the flop and last after it. Stacks: %s %d (%.1f big blinds), %s %d (%.1f big blinds).\n",
			h.Number, h.Small, h.Big, name(h.Button), name(0), start[0], float64(start[0])/big, name(1), start[1], float64(start[1])/big)
		fmt.Fprintf(&b, "%s holds %s; %s holds %s.\n", name(0), pokerCards(h.Cards[0][:]...), name(1), pokerCards(h.Cards[1][:]...))
		street := poker.Preflop
		for k, spot := range poker.Spots(h, start) {
			if spot.Street != street {
				street = spot.Street
				fmt.Fprintf(&b, "%s: the shared cards are %s.\n", pokerStreets[street], pokerCards(spot.Board...))
			}
			p, odds := spot.Seat, pokerOddsOf(h, spot)
			action := strings.ToLower(pokerActionText(spot.Action, spot.Amount))
			if spot.AllIn {
				action += ", all in"
			}
			fmt.Fprintf(&b, "Move %d (%s): %s - %s. The pot was %d", k, pokerStreets[street], name(p), action, spot.Pot)
			if spot.ToCall > 0 {
				fmt.Fprintf(&b, " and calling cost %d to play for a pot of %d, pot odds %.1f%%", spot.ToCall, odds.Prize(), 100*odds.Needed())
			} else {
				b.WriteString(" with nothing to call")
			}
			fmt.Fprintf(&b, ". %s had %d behind (%.1f big blinds), %s had %d. %s held %s, %s; chance against a random hand %.0f%%. Hindsight: chance against %s's real cards %.0f%%.",
				name(p), spot.Stacks[p], float64(spot.Stacks[p])/big, name(1-p), spot.Stacks[1-p],
				name(p), pokerCards(h.Cards[p][:]...), poker.Describe(h.Cards[p], spot.Board), 100*odds.Random, name(1-p), 100*odds.Real)
			switch spot.Action {
			case poker.Call, poker.Fold:
				fmt.Fprintf(&b, " Calling was worth %s chips on average against a random hand, %s against the real cards.", pokerSigned(odds.CallEV(odds.Random), 0), pokerSigned(odds.CallEV(odds.Real), 0))
			case poker.Bet, poker.Raise:
				fmt.Fprintf(&b, " It put in %d, %.2f times the pot, so as a pure bluff it needed %.0f%% folds.", odds.Added, float64(odds.Added)/float64(spot.Pot), 100*odds.Folds())
			}
			b.WriteString("\n")
		}
		if all, ok := poker.AllInOf(h); ok {
			fmt.Fprintf(&b, "Both were all in %s, when %s had a %.0f%% chance and %s %.0f%%; the board ran out %s.\n",
				[...]string{"before the flop", "on the flop", "on the turn"}[all.Street], name(0), 100*all.Chances[0], name(1), 100*all.Chances[1], pokerCards(h.Board...))
		}
		fmt.Fprintf(&b, "Result: %s. Stacks after: %s %d, %s %d.\n", pokerHandResult(game, h), name(0), h.Stacks[0], name(1), h.Stacks[1])
	}
	if game.Conceded {
		fmt.Fprintf(&b, "\n%s conceded the match during hand %d.\n", name(1-game.Winner), len(game.Hands)+1)
	}
	return b.String()
}

// pokerCoach asks Gemini for a review of a match, in one call.
func pokerCoach(ctx context.Context, game *pokerGame) (*pokerReview, error) {
	config := &genai.GenerateContentConfig{
		SystemInstruction:  genai.NewContentFromText(pokerCoachPrompt, genai.RoleUser),
		ResponseMIMEType:   "application/json",
		ResponseJsonSchema: pokerReviewSchema,
		ThinkingConfig:     &genai.ThinkingConfig{ThinkingLevel: pokerCoachThinking},
		HTTPOptions:        &genai.HTTPOptions{RetryOptions: &genai.HTTPRetryOptions{Attempts: new(int32(1))}},
	}
	res, err := clients.GeminiClient.Models.GenerateContent(ctx, string(pokerCoachModel), genai.Text(pokerBrief(game)), config)
	if err != nil {
		return nil, err
	}
	var review pokerReview
	if err := json.Unmarshal([]byte(res.Text()), &review); err != nil {
		return nil, fmt.Errorf("reading the review: %w", err)
	}
	return &review, nil
}

// pokerReviewMatch has a finished match reviewed, at most once: it claims the match in the database before
// calling Gemini, so neither a restart nor a second caller can call again, and a failed call stays failed.
func pokerReviewMatch(id int64, game *pokerGame) {
	ctx, cancel := context.WithTimeout(context.Background(), pokerDBTimeout)
	claimed, err := database.Pool.Exec(ctx, claimPokerReviewSQL, id, time.Now().UnixMilli())
	cancel()
	if err != nil {
		log.Println("Error claiming poker review", err)
		return
	}
	if claimed.RowsAffected() != 1 {
		return
	}
	ctx, cancel = context.WithTimeout(context.Background(), pokerCoachTimeout)
	review, err := pokerCoach(ctx, game)
	cancel()
	if err != nil {
		log.Println("Error reviewing poker game", id, err)
		review = &pokerReview{Status: "failed"}
	}
	data, err := json.Marshal(review)
	if err != nil {
		log.Println("Error saving poker review", err)
		return
	}
	ctx, cancel = context.WithTimeout(context.Background(), pokerDBTimeout)
	defer cancel()
	if _, err := database.Pool.Exec(ctx, savePokerReviewSQL, id, data); err != nil {
		log.Println("Error saving poker review", err)
	}
}

// pokerReviewOld reviews, one at a time, the matches that finished before reviews existed.
func pokerReviewOld() {
	ctx, cancel := context.WithTimeout(context.Background(), pokerDBTimeout)
	defer cancel()
	rows, err := database.Pool.Query(ctx, selectUnreviewedSQL)
	if err != nil {
		log.Println("Error loading unreviewed poker games", err)
		return
	}
	var games []*pokerGame
	for rows.Next() {
		var data []byte
		game := &pokerGame{}
		if err := rows.Scan(&game.ID, &data); err != nil || json.Unmarshal(data, game) != nil {
			continue
		}
		games = append(games, game)
	}
	rows.Close()
	cancel()
	for _, game := range games {
		pokerReviewMatch(game.ID, game)
	}
}
