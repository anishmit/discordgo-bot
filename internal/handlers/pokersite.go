package handlers

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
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
	dropPokerAnalysisSQL      = `ALTER TABLE poker_games DROP COLUMN IF EXISTS analysis`
	insertPokerGameSQL        = `INSERT INTO poker_games (winner_id, loser_id, ended_ms, game) VALUES ($1, $2, $3, $4) RETURNING id`
	selectPokerGamesSQL       = `SELECT id, game FROM poker_games ORDER BY id DESC`
	selectPokerGameSQL        = `SELECT game FROM poker_games WHERE id = $1`
	selectPokerLeaderboardSQL = `WITH people AS (
	SELECT winner_id, loser_id FROM poker_games
	WHERE game->'players'->0->'bot' IS NULL AND game->'players'->1->'bot' IS NULL
)
SELECT user_id, count(*) FILTER (WHERE won) AS wins, count(*) FILTER (WHERE NOT won) AS losses
FROM (SELECT winner_id AS user_id, true AS won FROM people UNION ALL SELECT loser_id, false FROM people) results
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
	ID       int64           `json:"-"`
	Players  [2]pokerPlayer  `json:"players"`
	Winner   int             `json:"winner"`
	Conceded bool            `json:"conceded"`
	Started  int64           `json:"started"`
	Ended    int64           `json:"ended"`
	Hands    []*poker.Result `json:"hands"`
}

// againstBot is whether the match was against the bot. Those show on the site but don't count toward records or
// stats.
func (g *pokerGame) againstBot() bool {
	return g.Players[0].Bot != "" || g.Players[1].Bot != ""
}

// pokerAmongPeople keeps the matches between people.
func pokerAmongPeople(games []*pokerGame) []*pokerGame {
	var people []*pokerGame
	for _, game := range games {
		if !game.againstBot() {
			people = append(people, game)
		}
	}
	return people
}

type pokerPlayer struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Avatar string `json:"avatar"`
	// Bot is the level the bot played at, for the bot's seat.
	Bot string `json:"bot,omitempty"`
}

// Level names the bot's level, like "Hard bot", and is empty for a person.
func (p pokerPlayer) Level() string {
	if p.Bot == "" {
		return ""
	}
	return pokerBotName(p.Bot)
}

func pokerBotName(level string) string {
	return pokerCapitalize(level) + " bot"
}

type pokerStanding struct {
	UserID int64
	Wins   int64
	Losses int64
}

func pokerReadyHandler(s *discordgo.Session, r *discordgo.Ready) {
	for _, sql := range []string{createPokerSQL, dropPokerAnalysisSQL} {
		if _, err := database.Pool.Exec(context.Background(), sql); err != nil {
			log.Println("Error setting up poker games table", err)
		}
	}
	pokerSiteOnce.Do(func() { go pokerServe() })
}

// record must be called with t.mu held.
func (t *pokerTable) record() *pokerGame {
	g := t.game
	game := &pokerGame{
		Winner:   g.Winner,
		Conceded: t.conceded,
		Started:  t.started.UnixMilli(),
		Ended:    time.Now().UnixMilli(),
		Hands:    g.History,
	}
	for seat := range t.players {
		game.Players[seat] = pokerPlayer{ID: t.players[seat], Name: t.names[seat], Avatar: t.avatars[seat]}
		if t.isBot(seat) {
			game.Players[seat].Bot = t.bot.level.String()
		}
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
		buttons = append(buttons, discordgo.Button{Label: "Match stats", Style: discordgo.LinkButton, URL: fmt.Sprintf("%s/poker/games/%d", site, id)})
	}
	buttons = append(buttons, discordgo.Button{Label: "Leaderboard", Style: discordgo.LinkButton, URL: site + "/poker"})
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
	content.WriteString("\n-# Matches against me don't count.")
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
	mux.HandleFunc("GET /poker/players/{id}", pokerPlayerPage)
	mux.HandleFunc("GET /poker/guide", pokerGuidePage)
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
	pokerPage(w, "games", pokerOverviewOf(games))
}

func pokerPlayerPage(w http.ResponseWriter, r *http.Request) {
	games, err := pokerLoadGames(r.Context())
	if err != nil {
		log.Println("Error loading poker games", err)
		http.Error(w, "Couldn't load the player, try again later.", http.StatusInternalServerError)
		return
	}
	profile, ok := pokerProfileOf(r.PathValue("id"), games)
	if !ok {
		http.NotFound(w, r)
		return
	}
	pokerPage(w, "player", profile)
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
	pokerPage(w, "game", pokerMatchOf(game))
}

func pokerGuidePage(w http.ResponseWriter, r *http.Request) {
	pokerPage(w, "guide", pokerHowItWorksOf())
}

// pokerHowItWorks is what the page explaining the site needs: how matches are set up, and every stat.
type pokerHowItWorks struct {
	Stack, Small, Big, Every int
	Groups                   []pokerGroup
}

func pokerHowItWorksOf() pokerHowItWorks {
	small, big := poker.Blinds(0)
	return pokerHowItWorks{Stack: poker.StartingStack, Small: small, Big: big, Every: poker.HandsPerLevel, Groups: pokerGroups(true)}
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

// pokerStarts is the stacks a game's players had at the start of each hand.
func pokerStarts(game *pokerGame) [][2]int {
	starts := make([][2]int, len(game.Hands))
	for n := range game.Hands {
		if n == 0 {
			each := (game.Hands[0].Stacks[0] + game.Hands[0].Stacks[1]) / 2
			starts[n] = [2]int{each, each}
		} else {
			starts[n] = game.Hands[n-1].Stacks
		}
	}
	return starts
}

func pokerStatsOf(game *pokerGame) [2]poker.Stats {
	var stats [2]poker.Stats
	for n, start := range pokerStarts(game) {
		for seat := range stats {
			stats[seat].Add(game.Hands[n], seat, start)
		}
	}
	return stats
}

func pokerEnding(game *pokerGame) string {
	loser := game.Players[1-game.Winner].Name
	if game.Conceded {
		return fmt.Sprintf("%s conceded on hand %d", loser, len(game.Hands)+1)
	}
	return fmt.Sprintf("%s ran out of chips on hand %d", loser, len(game.Hands))
}

type pokerGameRow struct {
	ID            int64
	When          string
	Winner, Loser pokerPlayer
	Hands         int
	Conceded      bool
}

func pokerGameRowOf(game *pokerGame) pokerGameRow {
	return pokerGameRow{
		ID:       game.ID,
		When:     pokerWhen(game.Ended),
		Winner:   game.Players[game.Winner],
		Loser:    game.Players[1-game.Winner],
		Hands:    len(game.Hands),
		Conceded: game.Conceded,
	}
}

// pokerRecord is everything one player did over the games being looked at.
type pokerRecord struct {
	Player       pokerPlayer
	Wins, Losses int
	Stats        poker.Stats
	Values       []pokerValue
}

// Matches is the player's match record, with the working behind their share of wins.
func (r *pokerRecord) Matches() pokerValue {
	return pokerMatches(r.Wins, r.Losses)
}

func pokerMatches(wins, losses int) pokerValue {
	v := pokerShare(poker.Ratio{Did: wins, Could: wins + losses})
	v.Text = fmt.Sprintf("%d–%d", wins, losses)
	v.Tip = fmt.Sprintf("Won %d of %d matches = %.0f%%\n95%% interval: %.0f%% to %.0f%% (Wilson)", wins, wins+losses, v.Share*100, v.Low*100, v.High*100)
	return v
}

// pokerOverview is the leaderboard: every match, and the records and stats of matches between people.
type pokerOverview struct {
	Games, Hands, People int
	Columns              []pokerMetric
	Players              []*pokerRecord
	Recent               []pokerGameRow
}

// pokerRecords adds up every player's games, newest first, so each player keeps their latest name and avatar.
func pokerRecords(games []*pokerGame) map[string]*pokerRecord {
	records := map[string]*pokerRecord{}
	for _, game := range games {
		starts := pokerStarts(game)
		for seat, player := range game.Players {
			record := records[player.ID]
			if record == nil {
				record = &pokerRecord{Player: player}
				records[player.ID] = record
			}
			if seat == game.Winner {
				record.Wins++
			} else {
				record.Losses++
			}
			for n, start := range starts {
				record.Stats.Add(game.Hands[n], seat, start)
			}
		}
	}
	return records
}

func pokerOverviewOf(games []*pokerGame) pokerOverview {
	view := pokerOverview{
		Games:   len(games),
		Columns: pokerPick(pokerGroups(true), pokerColumns...),
	}
	people := map[string]bool{}
	for _, game := range games {
		view.Hands += len(game.Hands)
		view.Recent = append(view.Recent, pokerGameRowOf(game))
		for _, player := range game.Players {
			if player.Bot == "" {
				people[player.ID] = true
			}
		}
	}
	view.People = len(people)
	for _, record := range pokerRecords(pokerAmongPeople(games)) {
		for _, m := range view.Columns {
			record.Values = append(record.Values, m.value(&record.Stats))
		}
		view.Players = append(view.Players, record)
	}
	slices.SortFunc(view.Players, func(a, b *pokerRecord) int {
		return cmp.Or(cmp.Compare(b.Wins, a.Wins), cmp.Compare(a.Losses, b.Losses), cmp.Compare(b.Stats.Won, a.Stats.Won), strings.Compare(a.Player.Name, b.Player.Name))
	})
	return view
}

type pokerTile struct {
	pokerMetric
	Value pokerValue
}

type pokerTileGroup struct {
	Name  string
	Tiles []pokerTile
}

type pokerPlayed struct {
	pokerGameRow
	Opponent pokerPlayer
	Won      bool
}

type pokerRival struct {
	Player       pokerPlayer
	Wins, Losses int
}

// pokerProfile is one person's page. Their record, stats and chart count matches between people, and Played lists
// their matches against the bot too, which Practice counts.
type pokerProfile struct {
	Player           pokerPlayer
	Matches          pokerValue
	People, Practice int
	Hands            int
	Chart            pokerPlot
	Key, More        []pokerTileGroup
	Played           []pokerPlayed
	Rivals           []pokerRival
}

// pokerTiles shows each player's stats as tiles, keeping only the key ones or only the rest.
func pokerTiles(groups []pokerGroup, stats *poker.Stats, key bool) []pokerTileGroup {
	var tiles []pokerTileGroup
	for _, g := range groups {
		group := pokerTileGroup{Name: g.Name}
		for _, m := range g.Metrics {
			if m.Key == key {
				group.Tiles = append(group.Tiles, pokerTile{m, m.value(stats)})
			}
		}
		if len(group.Tiles) > 0 {
			tiles = append(tiles, group)
		}
	}
	return tiles
}

// pokerProfileOf is one person's stats over their matches against other people, a chart of their winnings hand by
// hand, and every match they played. The bot has no page.
func pokerProfileOf(id string, games []*pokerGame) (pokerProfile, bool) {
	var profile pokerProfile
	var stats poker.Stats
	var wins, losses int
	var won, allIn, showdown, folds []float64
	rivals := map[string]*pokerRival{}
	found := false
	for _, game := range slices.Backward(games) {
		seat := slices.IndexFunc(game.Players[:], func(p pokerPlayer) bool { return p.ID == id && p.Bot == "" })
		if seat < 0 {
			continue
		}
		profile.Player, found = game.Players[seat], true
		opponent := game.Players[1-seat]
		profile.Played = append(profile.Played, pokerPlayed{pokerGameRowOf(game), opponent, seat == game.Winner})
		if opponent.Bot != "" {
			profile.Practice++
			continue
		}
		rival := rivals[opponent.ID]
		if rival == nil {
			rival = &pokerRival{}
			rivals[opponent.ID] = rival
		}
		rival.Player = opponent
		if seat == game.Winner {
			wins++
			rival.Wins++
		} else {
			losses++
			rival.Losses++
		}
		for n, start := range pokerStarts(game) {
			stats.Add(game.Hands[n], seat, start)
			won, allIn = append(won, stats.Won), append(allIn, stats.AllInWon)
			showdown, folds = append(showdown, stats.ShowdownWon), append(folds, stats.NoShowdownWon)
		}
	}
	if !found {
		return profile, false
	}
	slices.Reverse(profile.Played)
	profile.Matches, profile.People, profile.Hands = pokerMatches(wins, losses), wins+losses, stats.Hands
	for _, rival := range rivals {
		profile.Rivals = append(profile.Rivals, *rival)
	}
	slices.SortFunc(profile.Rivals, func(a, b pokerRival) int {
		return cmp.Or(cmp.Compare(b.Wins+b.Losses, a.Wins+a.Losses), strings.Compare(a.Player.Name, b.Player.Name))
	})
	if stats.Hands == 0 {
		return profile, true
	}
	series := []pokerSeries{
		{"Won", "Running total of big blinds won", "#3ccf7a", false, won},
		{"With all-ins at their odds", "Running total with every hand where both players were all in before the last card counted as the pot times the chance of winning it.", "#f0b232", true, allIn},
		{"When cards were shown", "Running total from hands that ended with both players showing their cards, the line poker trackers draw in blue.", "#4f8ff7", false, showdown},
		{"When someone folded", "Running total from hands that ended with a player giving up, the line poker trackers draw in red.", "#ef5a5a", false, folds},
	}
	profile.Key = pokerTiles(pokerGroups(true), &stats, true)
	profile.More = pokerTiles(pokerGroups(true), &stats, false)
	lo, hi := 0.0, 0.0
	for _, s := range series {
		for _, v := range s.Values {
			lo, hi = min(lo, v), max(hi, v)
		}
	}
	pad := max((hi-lo)*0.08, 1)
	profile.Chart = pokerPlotOf(series, lo-pad, hi+pad, 0)
	return profile, true
}

type pokerCompareRow struct {
	pokerMetric
	Values [2]pokerValue
}

type pokerCompareGroup struct {
	Name string
	Rows []pokerCompareRow
}

// pokerCompare lines both players' stats up, keeping only the key ones or only the rest.
func pokerCompare(groups []pokerGroup, stats *[2]poker.Stats, key bool) []pokerCompareGroup {
	var compared []pokerCompareGroup
	for _, g := range groups {
		group := pokerCompareGroup{Name: g.Name}
		for _, m := range g.Metrics {
			if m.Key == key {
				group.Rows = append(group.Rows, pokerCompareRow{m, [2]pokerValue{m.value(&stats[0]), m.value(&stats[1])}})
			}
		}
		if len(group.Rows) > 0 {
			compared = append(compared, group)
		}
	}
	return compared
}

type pokerHandSeat struct {
	Name, Color string
	Cards       []pokerCardView
	Stack       int
	Change      pokerValue
}

// pokerMoveRow is a move as the hand history shows it: what the player did, what they held, and the arithmetic.
// Before the flop, Rank is where the cards stand among starting hands.
type pokerMoveRow struct {
	Text, Holding, Rank, Color string
	Math                       []pokerMathRow
}

// pokerStreetRow is a round of betting, with the pot as it started and, on the flop, the stack-to-pot ratio.
type pokerStreetRow struct {
	Name  string
	Board []pokerCardView
	Pot   int
	SPR   string
	Moves []pokerMoveRow
}

// pokerBigPot is one of the largest pots of a match.
type pokerBigPot struct {
	Hand, Pot int
	Result    string
}

type pokerHandRow struct {
	Number    int
	Blinds    string
	Button    string
	Seats     [2]pokerHandSeat
	Effective string
	M         string
	Streets   []pokerStreetRow
	Result    string
	AllIn     string
}

// pokerSide is a player at the top of a match's page.
type pokerSide struct {
	Player pokerPlayer
	Won    bool
}

type pokerMatch struct {
	Sides      [2]pokerSide
	AgainstBot bool
	When       string
	Length     string
	Ending     string
	Chart      pokerPlot
	Key        []pokerCompareGroup
	More       []pokerCompareGroup
	Biggest    []pokerBigPot
	Hands      []pokerHandRow
}

func pokerMatchOf(game *pokerGame) pokerMatch {
	view := pokerMatch{
		AgainstBot: game.againstBot(),
		When:       pokerWhen(game.Ended),
		Length:     pokerLength(time.Duration(game.Ended-game.Started) * time.Millisecond),
		Ending:     pokerEnding(game),
	}
	for seat, player := range game.Players {
		view.Sides[seat] = pokerSide{player, seat == game.Winner}
	}
	stats := pokerStatsOf(game)
	view.Key = pokerCompare(pokerGroups(false), &stats, true)
	view.More = pokerCompare(pokerGroups(false), &stats, false)
	starts := pokerStarts(game)
	for n, h := range game.Hands {
		view.Hands = append(view.Hands, pokerHandRowOf(game, h, starts[n]))
		view.Biggest = append(view.Biggest, pokerBigPot{h.Number, h.Won[0] + h.Won[1], view.Hands[n].Result})
	}
	slices.SortStableFunc(view.Biggest, func(a, b pokerBigPot) int { return cmp.Compare(b.Pot, a.Pot) })
	view.Biggest = view.Biggest[:min(len(view.Biggest), pokerBigPots)]
	if len(game.Hands) > 0 {
		each := float64(starts[0][0])
		series := make([]pokerSeries, 2)
		for seat, player := range game.Players {
			series[seat] = pokerSeries{player.Name, fmt.Sprintf("%s's chips after each hand", player.Name), pokerPlayerColor[seat], false, []float64{each}}
			for _, h := range game.Hands {
				series[seat].Values = append(series[seat].Values, float64(h.Stacks[seat]))
			}
		}
		view.Chart = pokerPlotOf(series, 0, 2*each, each)
		last := float64(len(game.Hands))
		percent := func(v float64) string { return strconv.FormatFloat(100*v/last, 'f', 2, 64) }
		for n, row := range view.Hands {
			left, right := max(float64(n)+0.5, 0), min(float64(n)+1.5, last)
			view.Chart.Links = append(view.Chart.Links, pokerPlotLink{percent(left), percent(right - left), fmt.Sprintf("#hand-%d", row.Number), fmt.Sprintf("Hand %d: %s", row.Number, row.Result)})
		}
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

// pokerBigPots is how many of a match's largest pots its page lists.
const pokerBigPots = 3

// pokerHandRowOf lays a hand out move by move.
func pokerHandRowOf(game *pokerGame, h *poker.Result, start [2]int) pokerHandRow {
	name := func(seat int) string { return game.Players[seat].Name }
	row := pokerHandRow{
		Number:    h.Number,
		Blinds:    fmt.Sprintf("%d/%d", h.Small, h.Big),
		Button:    name(h.Button),
		Effective: strconv.FormatFloat(float64(min(start[0], start[1]))/float64(h.Big), 'f', 1, 64),
		M:         strconv.FormatFloat(float64(min(start[0], start[1]))/float64(h.Small+h.Big), 'f', 1, 64),
	}
	for seat := range game.Players {
		row.Seats[seat] = pokerHandSeat{name(seat), pokerPlayerColor[seat], pokerCardViews(h.Cards[seat][:]...), start[seat], pokerChips(h.Stacks[seat] - start[seat])}
	}
	spots := poker.Spots(h, start)
	dealt := [...]int{0, 3, 4, 5}
	for street := poker.Preflop; street <= poker.River && dealt[street] <= len(h.Board); street++ {
		round := pokerStreetRow{Name: pokerStreets[street], Pot: h.Won[0] + h.Won[1]}
		if street > poker.Preflop {
			round.Board = pokerCardViews(h.Board[dealt[street-1]:dealt[street]]...)
		}
		for k, spot := range spots {
			if spot.Street != street {
				continue
			}
			if len(round.Moves) == 0 {
				round.Pot = spot.Pot
				if street == poker.Flop {
					round.SPR = strconv.FormatFloat(float64(min(spot.Stacks[0], spot.Stacks[1]))/float64(spot.Pot), 'f', 1, 64)
				}
			}
			text := name(spot.Seat) + " " + strings.ToLower(pokerActionText(spot.Action, spot.Amount))
			if spot.AllIn {
				text += " (all in)"
			}
			move := pokerMoveRow{
				Text:    text,
				Holding: poker.Describe(h.Cards[spot.Seat], spot.Board),
				Color:   pokerPlayerColor[spot.Seat],
				Math:    pokerMathOf(pokerOddsOf(h, spots, k), name(spot.Seat), name(1-spot.Seat)),
			}
			if street == poker.Preflop {
				move.Rank = pokerTop(poker.StartingRank(h.Cards[spot.Seat]))
			}
			round.Moves = append(round.Moves, move)
		}
		if len(round.Moves) > 0 || len(round.Board) > 0 {
			row.Streets = append(row.Streets, round)
		}
	}
	row.Result = pokerHandResult(game, h)
	if all, ok := poker.AllInOf(h); ok {
		row.AllIn = fmt.Sprintf("All in %s: %s %.0f%% · %s %.0f%%", [...]string{"before the flop", "on the flop", "on the turn"}[all.Street],
			name(0), all.Chances[0]*100, name(1), all.Chances[1]*100)
	}
	return row
}

// pokerTop writes a share of starting hands, like "top 12%".
func pokerTop(share float64) string {
	if share < 0.01 {
		return fmt.Sprintf("top %.1f%%", 100*share)
	}
	return fmt.Sprintf("top %.0f%%", 100*share)
}

func pokerHandResult(game *pokerGame, h *poker.Result) string {
	name := func(seat int) string { return game.Players[seat].Name }
	switch {
	case !h.Showdown:
		fold := h.Moves[len(h.Moves)-1]
		return fmt.Sprintf("%s folded, %s won %d", name(fold.Seat), name(1-fold.Seat), h.Won[1-fold.Seat])
	case h.Won[0] > 0 && h.Won[1] > 0:
		return fmt.Sprintf("Split pot of %d, both with %s", h.Won[0]+h.Won[1], poker.Best(append(slices.Clone(h.Board), h.Cards[0][:]...)))
	}
	w := pokerWinner(h)
	return fmt.Sprintf("%s won %d with %s", name(w), h.Won[w], poker.Best(append(slices.Clone(h.Board), h.Cards[w][:]...)))
}

func pokerChips(n int) pokerValue {
	return pokerValue{Text: pokerSigned(float64(n), 0), Sample: "chips", Sign: cmp.Compare(n, 0)}
}

type pokerSeries struct {
	Name, Tip string
	Color     string
	Dashed    bool
	Values    []float64
}

// pokerPlotLine ends at X and Y, which are percentages of the plot.
type pokerPlotLine struct {
	Name, Tip, Color string
	Dashed           bool
	Points           string
	X, Y             string
}

type pokerGuide struct {
	Y, Label string
	Zero     bool
}

type pokerChartTick struct {
	X     string
	Label int
}

// pokerPlotLink is a strip of the plot, Left and Width percentages across, that links to a hand.
type pokerPlotLink struct {
	Left, Width, Href, Tip string
}

type pokerPlot struct {
	Lines  []pokerPlotLine
	Guides []pokerGuide
	Ticks  []pokerChartTick
	Links  []pokerPlotLink
}

// pokerPlotOf draws values over hands in a 1000 by 1000 box that the page stretches to fit, from lo at the bottom
// to hi at the top, with a labelled guide at each edge and at mark.
func pokerPlotOf(series []pokerSeries, lo, hi, mark float64) pokerPlot {
	var plot pokerPlot
	last := 0
	for _, s := range series {
		last = max(last, len(s.Values)-1)
	}
	x := func(n int) float64 { return 1000 * float64(n) / float64(max(last, 1)) }
	y := func(v float64) float64 { return 1000 * (hi - v) / (hi - lo) }
	percent := func(v float64) string { return strconv.FormatFloat(v/10, 'f', 2, 64) }
	for _, s := range series {
		points := make([]string, len(s.Values))
		for n, v := range s.Values {
			points[n] = fmt.Sprintf("%.1f,%.1f", x(n), y(v))
		}
		end := s.Values[len(s.Values)-1]
		plot.Lines = append(plot.Lines, pokerPlotLine{s.Name, s.Tip, s.Color, s.Dashed, strings.Join(points, " "), percent(x(len(s.Values) - 1)), percent(y(end))})
	}
	label := func(v float64) string { return strconv.FormatFloat(v, 'f', 0, 64) }
	if lo < 0 {
		label = func(v float64) string { return pokerSigned(math.Round(v), 0) }
	}
	plot.Guides = []pokerGuide{{percent(y(hi)), label(hi), false}, {percent(y(mark)), label(mark), true}, {percent(y(lo)), label(lo), false}}
	step := max(1, (last+8)/8)
	for n := 0; n < last-step/2; n += step {
		plot.Ticks = append(plot.Ticks, pokerChartTick{percent(x(n)), n})
	}
	plot.Ticks = append(plot.Ticks, pokerChartTick{percent(x(last)), last})
	return plot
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
