package handlers

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/jackc/pgx/v5"

	"github.com/anishmit/discordgo-bot/internal/database"
	"github.com/anishmit/discordgo-bot/internal/poker"
)

const (
	pokerSiteAddr       = "127.0.0.1:8080"
	pokerDBTimeout      = 2500 * time.Millisecond
	pokerLeaderboardLen = 15
)

const (
	createPokerSQL = `CREATE TABLE IF NOT EXISTS poker_games (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	winner_id bigint NOT NULL,
	loser_id bigint NOT NULL,
	ended_ms bigint NOT NULL,
	game jsonb NOT NULL
)`
	insertPokerGameSQL        = `INSERT INTO poker_games (winner_id, loser_id, ended_ms, game) VALUES ($1, $2, $3, $4) RETURNING id`
	selectPokerGamesSQL       = `SELECT id, game FROM poker_games ORDER BY id DESC`
	selectPokerGameSQL        = `SELECT game FROM poker_games WHERE id = $1`
	selectPokerLeaderboardSQL = `SELECT user_id, count(*) FILTER (WHERE won) AS wins, count(*) FILTER (WHERE NOT won) AS losses
FROM (SELECT winner_id AS user_id, true AS won FROM poker_games UNION ALL SELECT loser_id, false FROM poker_games) results
GROUP BY user_id
ORDER BY wins DESC, losses, user_id
LIMIT $1`
)

var (
	pokerSiteOnce    sync.Once
	pokerPlayerColor = [...]string{"#5865f2", "#eb459e"}
)

// pokerGame is a finished match, saved whole so the site can work out any stat from it.
type pokerGame struct {
	ID        int64            `json:"-"`
	Players   [2]pokerPlayer   `json:"players"`
	Winner    int              `json:"winner"`
	Conceded  bool             `json:"conceded"`
	Started   int64            `json:"started"`
	Ended     int64            `json:"ended"`
	Hands     []*poker.Result  `json:"hands"`
	Judgments []poker.Judgment `json:"judgments"`
}

type pokerPlayer struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Avatar string `json:"avatar"`
}

type pokerStanding struct {
	UserID int64
	Wins   int64
	Losses int64
}

func pokerReadyHandler(s *discordgo.Session, r *discordgo.Ready) {
	if _, err := database.Pool.Exec(context.Background(), createPokerSQL); err != nil {
		log.Println("Error creating poker games table", err)
	}
	pokerSiteOnce.Do(func() { go pokerServe() })
}

// record must be called with t.mu held.
func (t *pokerTable) record() *pokerGame {
	g := t.game
	game := &pokerGame{
		Winner:    g.Winner,
		Conceded:  t.conceded,
		Started:   t.started.UnixMilli(),
		Ended:     time.Now().UnixMilli(),
		Hands:     g.History,
		Judgments: g.Review(),
	}
	for seat := range t.players {
		game.Players[seat] = pokerPlayer{t.players[seat], t.names[seat], t.avatars[seat]}
	}
	return game
}

func pokerSaveGame(game *pokerGame) (int64, error) {
	data, err := json.Marshal(game)
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), pokerDBTimeout)
	defer cancel()
	err = database.Pool.QueryRow(ctx, insertPokerGameSQL, game.Players[game.Winner].ID, game.Players[1-game.Winner].ID, game.Ended, data).Scan(&game.ID)
	return game.ID, err
}

func pokerLoadGames(ctx context.Context) ([]*pokerGame, error) {
	rows, err := database.Pool.Query(ctx, selectPokerGamesSQL)
	if err != nil {
		return nil, err
	}
	var games []*pokerGame
	var id int64
	var data []byte
	_, err = pgx.ForEachRow(rows, []any{&id, &data}, func() error {
		game := &pokerGame{ID: id}
		games = append(games, game)
		return json.Unmarshal(data, game)
	})
	return games, err
}

func pokerLoadGame(ctx context.Context, id int64) (*pokerGame, error) {
	var data []byte
	if err := database.Pool.QueryRow(ctx, selectPokerGameSQL, id).Scan(&data); err != nil {
		return nil, err
	}
	game := &pokerGame{ID: id}
	return game, json.Unmarshal(data, game)
}

func pokerSiteURL() string {
	return strings.TrimSuffix(os.Getenv("POKER_SITE_URL"), "/")
}

func pokerLinks(id int64) []discordgo.MessageComponent {
	site := pokerSiteURL()
	if site == "" {
		return nil
	}
	var buttons []discordgo.MessageComponent
	if id > 0 {
		buttons = append(buttons, discordgo.Button{Label: "Game stats", Style: discordgo.LinkButton, URL: fmt.Sprintf("%s/poker/games/%d", site, id)})
	}
	buttons = append(buttons, discordgo.Button{Label: "All games", Style: discordgo.LinkButton, URL: site + "/poker"})
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: buttons}}
}

func pokerLeaderboard(s *discordgo.Session, i *discordgo.InteractionCreate) {
	ctx, cancel := context.WithTimeout(context.Background(), pokerDBTimeout)
	defer cancel()
	rows, err := database.Pool.Query(ctx, selectPokerLeaderboardSQL, pokerLeaderboardLen)
	var standings []pokerStanding
	if err == nil {
		standings, err = pgx.CollectRows(rows, pgx.RowToStructByPos[pokerStanding])
	}
	if err != nil {
		log.Println("Error loading poker leaderboard", err)
		pokerReply(s, i, "Couldn't load the leaderboard, try again later.")
		return
	}

	var content strings.Builder
	content.WriteString("## Poker Leaderboard")
	if len(standings) == 0 {
		content.WriteString("\nNobody has finished a match yet.")
	}
	for rank, standing := range standings {
		fmt.Fprintf(&content, "\n%d. <@%d> · **%d** won · %d lost", rank+1, standing.UserID, standing.Wins, standing.Losses)
	}
	err = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Flags:           discordgo.MessageFlagsIsComponentsV2 | discordgo.MessageFlagsEphemeral,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Components:      append([]discordgo.MessageComponent{pokerText(content.String())}, pokerLinks(0)...),
		},
	})
	if err != nil {
		log.Println("Error responding to interaction", err)
	}
}

func pokerServe() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/poker", http.StatusFound)
	})
	mux.HandleFunc("GET /poker", pokerGamesPage)
	mux.HandleFunc("GET /poker/games/{id}", pokerGamePage)
	server := &http.Server{Addr: pokerSiteAddr, Handler: mux, ReadHeaderTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second}
	if err := server.ListenAndServe(); err != nil {
		log.Println("Error serving the poker site", err)
	}
}

func pokerGamesPage(w http.ResponseWriter, r *http.Request) {
	games, err := pokerLoadGames(r.Context())
	if err != nil {
		log.Println("Error loading poker games", err)
		http.Error(w, "Couldn't load the games, try again later.", http.StatusInternalServerError)
		return
	}
	pokerPage(w, "games", pokerGamesView(games))
}

func pokerGamePage(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	game, err := pokerLoadGame(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("Error loading poker game", err)
		http.Error(w, "Couldn't load the game, try again later.", http.StatusInternalServerError)
		return
	}
	pokerPage(w, "game", pokerGameView(game))
}

func pokerPage(w http.ResponseWriter, name string, data any) {
	var page bytes.Buffer
	if err := pokerTemplates.ExecuteTemplate(&page, name, data); err != nil {
		log.Println("Error drawing poker page", err)
		http.Error(w, "Couldn't draw the page.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(page.Bytes())
}

// pokerStats adds up what a player did over one game or many.
type pokerStats struct {
	Player pokerPlayer
	Color  string
	Games  int
	Wins   int
	Hands  int

	voluntary, raised, aggressive, calls int
	showdowns, showdownsWon, potsWon     int
	good, judged                         int
	biggestPot                           int
	best                                 *poker.Hand
}

func (s *pokerStats) add(game *pokerGame, seat int) {
	s.Games++
	if game.Winner == seat {
		s.Wins++
	}
	for _, h := range game.Hands {
		s.Hands++
		voluntary, raised := false, false
		for _, m := range h.Moves {
			if m.Seat != seat {
				continue
			}
			switch m.Action {
			case poker.Bet, poker.Raise:
				s.aggressive++
				voluntary = voluntary || m.Street == poker.Preflop
				raised = raised || m.Street == poker.Preflop
			case poker.Call:
				s.calls++
				voluntary = voluntary || m.Street == poker.Preflop
			}
		}
		if voluntary {
			s.voluntary++
		}
		if raised {
			s.raised++
		}
		won := h.Won[seat] > h.Won[1-seat]
		if won {
			s.potsWon++
			s.biggestPot = max(s.biggestPot, h.Won[seat])
		}
		if h.Showdown {
			s.showdowns++
			if won {
				s.showdownsWon++
			}
			if made := pokerMade(h, seat); s.best == nil || made.Compare(*s.best) > 0 {
				s.best = &made
			}
		}
	}
	for _, j := range game.Judgments {
		if j.Seat == seat {
			s.judged++
			if j.Good {
				s.good++
			}
		}
	}
}

func pokerPercent(n, of int) string {
	if of == 0 {
		return "–"
	}
	return fmt.Sprintf("%d%%", (100*n+of/2)/of)
}

func pokerChance(p float64) string {
	return pokerPercent(int(p*1000+0.5), 1000)
}

// pokerOdds shows a chance next to the price it had to beat, with decimals when whole percents would hide which
// was bigger.
func pokerOdds(chance, price float64) (string, string) {
	c, p := pokerChance(chance), pokerChance(price)
	for digits := 1; c == p && chance != price && digits <= 2; digits++ {
		c, p = strconv.FormatFloat(100*chance, 'f', digits, 64)+"%", strconv.FormatFloat(100*price, 'f', digits, 64)+"%"
	}
	return c, p
}

func (s *pokerStats) Losses() int       { return s.Games - s.Wins }
func (s *pokerStats) VPIP() string      { return pokerPercent(s.voluntary, s.Hands) }
func (s *pokerStats) PFR() string       { return pokerPercent(s.raised, s.Hands) }
func (s *pokerStats) Score() string     { return pokerPercent(s.good, s.judged) }
func (s *pokerStats) Decisions() string { return fmt.Sprintf("%d of %d", s.good, s.judged) }
func (s *pokerStats) PotsWon() string   { return pokerPercent(s.potsWon, s.Hands) }
func (s *pokerStats) ShowdownWins() string {
	return fmt.Sprintf("%s of %d", pokerPercent(s.showdownsWon, s.showdowns), s.showdowns)
}

func (s *pokerStats) Aggression() string {
	if s.calls == 0 {
		return strconv.Itoa(s.aggressive)
	}
	return strconv.FormatFloat(float64(s.aggressive)/float64(s.calls), 'f', 1, 64)
}

func (s *pokerStats) BiggestPot() string {
	if s.biggestPot == 0 {
		return "–"
	}
	return strconv.Itoa(s.biggestPot)
}

func (s *pokerStats) Summary() string {
	text := fmt.Sprintf("%d hands", s.Hands)
	if s.best != nil {
		text += " · best: " + s.best.String()
	}
	return text
}

func (s *pokerStats) BestHand() string {
	if s.best == nil {
		return "–"
	}
	return pokerCapitalize(s.best.String())
}

type pokerGameRow struct {
	ID            int64
	When          string
	Winner, Loser pokerPlayer
	Hands         int
	Conceded      bool
	Scores        [2]string
}

type pokerGamesData struct {
	Games, Hands int
	Records      []pokerHighlight
	Players      []*pokerStats
	Recent       []pokerGameRow
}

func pokerGamesView(games []*pokerGame) pokerGamesData {
	view := pokerGamesData{Games: len(games), Records: pokerRecords(games)}
	players := map[string]*pokerStats{}
	for _, game := range games {
		view.Hands += len(game.Hands)
		for seat, player := range game.Players {
			stats := players[player.ID]
			if stats == nil {
				stats = &pokerStats{Player: player}
				players[player.ID] = stats
			}
			stats.add(game, seat)
		}
		scores := poker.Tally(game.Judgments)
		w, l := game.Winner, 1-game.Winner
		view.Recent = append(view.Recent, pokerGameRow{
			ID:       game.ID,
			When:     pokerWhen(game.Ended),
			Winner:   game.Players[w],
			Loser:    game.Players[l],
			Hands:    len(game.Hands),
			Conceded: game.Conceded,
			Scores:   [2]string{pokerPercent(scores[w].Good, scores[w].Total), pokerPercent(scores[l].Good, scores[l].Total)},
		})
	}
	for _, stats := range players {
		view.Players = append(view.Players, stats)
	}
	slices.SortFunc(view.Players, func(a, b *pokerStats) int {
		return cmp.Or(cmp.Compare(b.Wins, a.Wins), cmp.Compare(a.Losses(), b.Losses()), strings.Compare(a.Player.Name, b.Player.Name))
	})
	return view
}

// A pokerHighlight links to its game when Game is set.
type pokerHighlight struct {
	Title, Text string
	Cards       []pokerCardView
	Board       []pokerCardView
	Game        int64
}

type pokerDecisionRow struct {
	Hand           int
	Player, Color  string
	Street, Action string
	Chance, Price  string
	Good           bool
}

type pokerHandRow struct {
	Number  int
	Blinds  string
	Dealer  string
	Players [2]pokerShownHand
	Board   []pokerCardView
	Streets []string
	Result  string
}

type pokerChart struct {
	Lines      []pokerChartLine
	Ticks      []pokerChartTick
	Most, Half int
}

// pokerChartLine ends at X and Y, which are percentages of the plot.
type pokerChartLine struct {
	Points, Color string
	X, Y          string
}

type pokerChartTick struct {
	X     string
	Label int
}

type pokerGameData struct {
	Winner     pokerPlayer
	When       string
	Length     string
	Ending     string
	Stats      [2]*pokerStats
	Chart      pokerChart
	Highlights []pokerHighlight
	Decisions  []pokerDecisionRow
	Hands      []pokerHandRow
}

func pokerGameView(game *pokerGame) pokerGameData {
	loser := game.Players[1-game.Winner]
	view := pokerGameData{
		Winner: game.Players[game.Winner],
		When:   pokerWhen(game.Ended),
		Length: pokerLength(time.Duration(game.Ended-game.Started) * time.Millisecond),
		Ending: fmt.Sprintf("%s ran out of chips on hand %d", loser.Name, len(game.Hands)),
		Chart:  pokerChartOf(game),
	}
	if game.Conceded {
		view.Ending = fmt.Sprintf("%s conceded on hand %d", loser.Name, len(game.Hands)+1)
	}
	for seat, player := range game.Players {
		view.Stats[seat] = &pokerStats{Player: player, Color: pokerPlayerColor[seat]}
		view.Stats[seat].add(game, seat)
	}
	view.Highlights = pokerHighlights(game)
	for _, j := range game.Judgments {
		row := pokerDecisionRow{
			Hand:   j.Hand,
			Player: game.Players[j.Seat].Name,
			Color:  pokerPlayerColor[j.Seat],
			Street: pokerStreets[j.Street],
			Action: pokerActionText(j.Action, j.Amount),
			Chance: pokerChance(j.Chance),
			Price:  "–",
			Good:   j.Good,
		}
		if j.Action == poker.Call || j.Action == poker.Fold {
			row.Chance, row.Price = pokerOdds(j.Chance, j.Price)
		}
		view.Decisions = append(view.Decisions, row)
	}
	for _, h := range game.Hands {
		view.Hands = append(view.Hands, pokerHandRowOf(game, h))
	}
	return view
}

func pokerActionText(action poker.Action, amount int) string {
	switch action {
	case poker.Fold:
		return "Fold"
	case poker.Check:
		return "Check"
	case poker.Call:
		return fmt.Sprintf("Call %d", amount)
	case poker.Bet:
		return fmt.Sprintf("Bet %d", amount)
	}
	return fmt.Sprintf("Raise to %d", amount)
}

func pokerHandRowOf(game *pokerGame, h *poker.Result) pokerHandRow {
	row := pokerHandRow{
		Number: h.Number,
		Blinds: fmt.Sprintf("%d/%d", h.Small, h.Big),
		Dealer: game.Players[h.Button].Name,
		Board:  pokerCardViews(h.Board...),
	}
	for seat, player := range game.Players {
		row.Players[seat] = pokerShownHand{player.Name, pokerCardViews(h.Cards[seat][:]...)}
	}
	var street []string
	for n, m := range h.Moves {
		if n == 0 || m.Street != h.Moves[n-1].Street {
			if len(street) > 0 {
				row.Streets = append(row.Streets, strings.Join(street, ", "))
			}
			street = []string{pokerStreets[m.Street] + ":"}
		}
		text := game.Players[m.Seat].Name + " " + strings.ToLower(pokerActionText(m.Action, m.Amount))
		if m.AllIn {
			text += " (all in)"
		}
		street = append(street, text)
	}
	if len(street) > 0 {
		row.Streets = append(row.Streets, strings.Join(street, ", "))
	}
	for n, text := range row.Streets {
		row.Streets[n] = strings.Replace(text, ":, ", ": ", 1)
	}
	switch {
	case !h.Showdown:
		fold := h.Moves[len(h.Moves)-1]
		row.Result = fmt.Sprintf("%s folded, %s won %d", game.Players[fold.Seat].Name, game.Players[1-fold.Seat].Name, h.Won[1-fold.Seat])
	case h.Won[0] > 0 && h.Won[1] > 0:
		row.Result = fmt.Sprintf("Split pot of %d, both with %s", h.Won[0]+h.Won[1], pokerMade(h, 0))
	default:
		w := pokerWinner(h)
		row.Result = fmt.Sprintf("%s won %d with %s", game.Players[w].Name, h.Won[w], pokerMade(h, w))
	}
	return row
}

func pokerMade(h *poker.Result, seat int) poker.Hand {
	return poker.Best(append(slices.Clone(h.Board), h.Cards[seat][:]...))
}

func pokerBiggestPot(games []*pokerGame) (*pokerGame, *poker.Result) {
	var game *pokerGame
	var biggest *poker.Result
	for _, g := range games {
		for _, h := range g.Hands {
			if biggest == nil || h.Won[0]+h.Won[1] > biggest.Won[0]+biggest.Won[1] {
				game, biggest = g, h
			}
		}
	}
	return game, biggest
}

// pokerBestShown finds the best hand anyone showed down.
func pokerBestShown(games []*pokerGame) (game *pokerGame, hand *poker.Result, seat int, best *poker.Hand) {
	for _, g := range games {
		for _, h := range g.Hands {
			if !h.Showdown {
				continue
			}
			for s := range g.Players {
				if made := pokerMade(h, s); best == nil || made.Compare(*best) > 0 {
					game, hand, seat, best = g, h, s, &made
				}
			}
		}
	}
	return
}

func pokerHighlights(game *pokerGame) []pokerHighlight {
	var highlights []pokerHighlight
	name := func(seat int) string { return game.Players[seat].Name }

	if _, biggest := pokerBiggestPot([]*pokerGame{game}); biggest != nil {
		w := pokerWinner(biggest)
		text := fmt.Sprintf("%s won %d on hand %d", name(w), biggest.Won[w], biggest.Number)
		if biggest.Showdown {
			text += " with " + pokerMade(biggest, w).String()
		}
		highlights = append(highlights, pokerHighlight{Title: "Biggest pot", Text: text})
	}
	if _, hand, seat, best := pokerBestShown([]*pokerGame{game}); best != nil {
		highlights = append(highlights, pokerHighlight{
			Title: "Best hand",
			Text:  fmt.Sprintf("%s showed %s on hand %d", name(seat), best, hand.Number),
			Cards: pokerCardViews(hand.Cards[seat][:]...),
			Board: pokerCardViews(hand.Board...),
		})
	}

	// The worst call is the one that cost the most on average: what it put in, less its share of what it could win.
	var bluff, call *poker.Judgment
	worst := 0.0
	for n := range game.Judgments {
		j := &game.Judgments[n]
		if (j.Action == poker.Bet || j.Action == poker.Raise) && j.Chance < 0.5 && j.Folded && (bluff == nil || j.Amount > bluff.Amount) {
			bluff = j
		}
		if j.Action != poker.Call || j.Good {
			continue
		}
		if loss := float64(j.Amount) * (1 - j.Chance/j.Price); loss > worst {
			call, worst = j, loss
		}
	}
	if bluff != nil {
		highlights = append(highlights, pokerHighlight{
			Title: "Best bluff",
			Text: fmt.Sprintf("%s %s with a %s chance on the %s of hand %d, and %s folded",
				name(bluff.Seat), strings.ToLower(pokerActionText(bluff.Action, bluff.Amount)), pokerChance(bluff.Chance),
				strings.ToLower(pokerStreets[bluff.Street]), bluff.Hand, name(1-bluff.Seat)),
		})
	}
	if call != nil {
		chance, price := pokerOdds(call.Chance, call.Price)
		highlights = append(highlights, pokerHighlight{
			Title: "Worst call",
			Text:  fmt.Sprintf("%s called %d with a %s chance on hand %d, when it needed %s", name(call.Seat), call.Amount, chance, call.Hand, price),
		})
	}
	return highlights
}

// pokerRecords are the standouts across every game, each linking to the game it happened in.
func pokerRecords(games []*pokerGame) []pokerHighlight {
	var records []pokerHighlight
	if game, biggest := pokerBiggestPot(games); biggest != nil {
		w := pokerWinner(biggest)
		records = append(records, pokerHighlight{
			Title: "Biggest pot",
			Text:  fmt.Sprintf("%s won %d against %s", game.Players[w].Name, biggest.Won[w], game.Players[1-w].Name),
			Game:  game.ID,
		})
	}
	if game, hand, seat, best := pokerBestShown(games); best != nil {
		records = append(records, pokerHighlight{
			Title: "Best hand",
			Text:  fmt.Sprintf("%s showed %s against %s", game.Players[seat].Name, best, game.Players[1-seat].Name),
			Cards: pokerCardViews(hand.Cards[seat][:]...),
			Board: pokerCardViews(hand.Board...),
			Game:  game.ID,
		})
	}
	var longest *pokerGame
	for _, game := range games {
		if longest == nil || len(game.Hands) > len(longest.Hands) {
			longest = game
		}
	}
	if longest != nil {
		records = append(records, pokerHighlight{
			Title: "Longest match",
			Text:  fmt.Sprintf("%s beat %s in %d hands", longest.Players[longest.Winner].Name, longest.Players[1-longest.Winner].Name, len(longest.Hands)),
			Game:  longest.ID,
		})
	}
	return records
}

// pokerChartOf plots each player's chips after every hand, starting from the first deal, in a 1000 by 1000 box
// that the page stretches to fit.
func pokerChartOf(game *pokerGame) pokerChart {
	chart := pokerChart{Most: 2 * poker.StartingStack, Half: poker.StartingStack}
	stacks := [][2]int{{poker.StartingStack, poker.StartingStack}}
	for _, h := range game.Hands {
		stacks = append(stacks, h.Stacks)
	}
	last := len(stacks) - 1
	x := func(n int) float64 { return 1000 * float64(n) / float64(max(last, 1)) }
	y := func(chips int) float64 { return 1000 - 1000*float64(chips)/float64(chart.Most) }
	percent := func(v float64) string { return strconv.FormatFloat(v/10, 'f', 2, 64) }
	for seat := range game.Players {
		points := make([]string, len(stacks))
		for n, s := range stacks {
			points[n] = fmt.Sprintf("%.1f,%.1f", x(n), y(s[seat]))
		}
		chart.Lines = append(chart.Lines, pokerChartLine{strings.Join(points, " "), pokerPlayerColor[seat], percent(x(last)), percent(y(stacks[last][seat]))})
	}
	step := max(1, (len(stacks)+7)/8)
	for n := 0; n < last-step/2; n += step {
		chart.Ticks = append(chart.Ticks, pokerChartTick{percent(x(n)), n})
	}
	chart.Ticks = append(chart.Ticks, pokerChartTick{percent(x(last)), last})
	return chart
}

func pokerWhen(ms int64) string {
	return time.UnixMilli(ms).In(curLocation).Format("Jan 2, 2006 · 3:04 PM")
}

func pokerLength(d time.Duration) string {
	if d < time.Minute {
		return "under a minute"
	}
	if minutes := int(d.Round(time.Minute) / time.Minute); minutes < 60 {
		return fmt.Sprintf("%d min", minutes)
	}
	return fmt.Sprintf("%dh %02dm", int(d/time.Hour), int(d%time.Hour/time.Minute))
}
