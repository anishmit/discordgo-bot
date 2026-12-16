package handlers

import (
	"context"
	"fmt"
	"log"
	"math/rand/v2"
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
	pokerColor          = 0x35654d
	pokerPrefix         = "poker"
	pokerTitle          = "## Heads-up hold'em"
	pokerChallengeTime  = 5 * time.Minute
	pokerTurnTime       = 2 * time.Minute
	pokerMaxTimeouts    = 2
	pokerDBTimeout      = 2500 * time.Millisecond
	pokerLeaderboardLen = 15
)

const (
	createPokerSQL = `CREATE TABLE IF NOT EXISTS poker_matches (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	winner_id bigint NOT NULL,
	loser_id bigint NOT NULL,
	hands integer NOT NULL,
	timestamp_ms bigint NOT NULL
)`
	insertPokerMatchSQL       = `INSERT INTO poker_matches (winner_id, loser_id, hands, timestamp_ms) VALUES ($1, $2, $3, $4)`
	selectPokerLeaderboardSQL = `SELECT user_id, count(*) FILTER (WHERE won) AS wins, count(*) FILTER (WHERE NOT won) AS losses
FROM (SELECT winner_id AS user_id, true AS won FROM poker_matches UNION ALL SELECT loser_id, false FROM poker_matches) results
GROUP BY user_id
ORDER BY wins DESC, losses, user_id
LIMIT $1`
)

var (
	pokerStreets  = [...]string{"Preflop", "Flop", "Turn", "River"}
	pokerFoldedOn = [...]string{"preflop", "on the flop", "on the turn", "on the river"}

	pokerTablesMu sync.Mutex
	pokerTables   = map[string]*pokerTable{}
	pokerPlaying  = map[string]bool{}
)

type pokerTable struct {
	id      string
	s       *discordgo.Session
	players [2]string

	mu   sync.Mutex
	game *poker.Game
	// seq goes up with every change, and the action buttons carry it so a click on an old table is refused.
	seq int
	// table is the latest interaction whose original response is the table's message, so it's never an
	// ephemeral reply. The table gets edited through it when nobody clicked, like when a turn times out.
	table    *discordgo.Interaction
	timer    *time.Timer
	deadline time.Time
	timeouts [2]int
	ending   string
	closed   bool
}

type pokerStanding struct {
	UserID int64
	Wins   int64
	Losses int64
}

func init() {
	registerReadyHandler(pokerReadyHandler)
	registerCommandHandler("poker", pokerCommandHandler)
	registerComponentHandler(pokerPrefix, pokerComponentHandler)
	registerModalHandler(pokerPrefix, pokerModalHandler)
}

func pokerReadyHandler(s *discordgo.Session, r *discordgo.Ready) {
	if _, err := database.Pool.Exec(context.Background(), createPokerSQL); err != nil {
		log.Println("Error creating poker matches table", err)
	}
}

func pokerCommandHandler(s *discordgo.Session, i *discordgo.InteractionCreate) {
	switch option := i.ApplicationCommandData().Options[0]; option.Name {
	case "challenge":
		pokerChallenge(s, i, option.Options[0].UserValue(nil))
	case "leaderboard":
		pokerLeaderboard(s, i)
	}
}

func pokerChallenge(s *discordgo.Session, i *discordgo.InteractionCreate, opponent *discordgo.User) {
	if resolved := i.ApplicationCommandData().Resolved; resolved != nil && resolved.Users[opponent.ID] != nil {
		opponent = resolved.Users[opponent.ID]
	}
	challenger := interactionUserID(i)
	switch {
	case opponent.ID == challenger:
		pokerReply(s, i, "You can't challenge yourself.")
	case opponent.Bot:
		pokerReply(s, i, "Bots can't play.")
	case pokerBusy(challenger):
		pokerReply(s, i, "You're already in a match.")
	case pokerBusy(opponent.ID):
		pokerReply(s, i, "<@%s> is already in a match.", opponent.ID)
	default:
		pokerOpen(s, i, challenger, opponent.ID)
	}
}

func pokerOpen(s *discordgo.Session, i *discordgo.InteractionCreate, challenger, opponent string) {
	t := &pokerTable{id: i.ID, s: s, players: [2]string{challenger, opponent}, table: i.Interaction}
	t.mu.Lock()
	defer t.mu.Unlock()
	pokerTablesMu.Lock()
	pokerTables[t.id] = t
	pokerTablesMu.Unlock()

	t.startTimer(pokerChallengeTime)
	err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Flags:           discordgo.MessageFlagsIsComponentsV2,
			AllowedMentions: &discordgo.MessageAllowedMentions{Users: []string{opponent}},
			Components:      t.challengeComponents(),
		},
	})
	if err != nil {
		log.Println("Error responding to interaction", err)
		t.timer.Stop()
		t.close()
	}
}

func pokerComponentHandler(s *discordgo.Session, i *discordgo.InteractionCreate) {
	pokerHandle(s, i, i.MessageComponentData().CustomID, "")
}

func pokerModalHandler(s *discordgo.Session, i *discordgo.InteractionCreate) {
	data := i.ModalSubmitData()
	pokerHandle(s, i, data.CustomID, pokerModalValue(data))
}

func pokerHandle(s *discordgo.Session, i *discordgo.InteractionCreate, customID, amount string) {
	parts := strings.Split(customID, ":")
	if len(parts) < 3 {
		return
	}
	pokerTablesMu.Lock()
	t := pokerTables[parts[2]]
	pokerTablesMu.Unlock()
	if t == nil {
		pokerReply(s, i, "This game isn't running anymore.")
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		pokerReply(s, i, "This game isn't running anymore.")
		return
	}

	seat := slices.Index(t.players[:], interactionUserID(i))
	switch action := parts[1]; action {
	case "accept":
		t.accept(i, seat)
	case "decline":
		t.decline(i, seat)
	default:
		if t.game == nil || seat < 0 {
			t.reply(i, "You're not playing in this game.")
			return
		}
		switch action {
		case "hand":
			t.showHand(i, seat)
		case "concede":
			t.askConcede(i, seat)
		case "resign":
			t.concede(i, seat)
		default:
			seq := -1
			if len(parts) == 4 {
				if n, err := strconv.Atoi(parts[3]); err == nil {
					seq = n
				}
			}
			t.play(i, seat, action, seq, amount)
		}
	}
}

func (t *pokerTable) accept(i *discordgo.InteractionCreate, seat int) {
	switch {
	case t.game != nil:
		t.reply(i, "The match has already started.")
	case seat == 0:
		t.reply(i, "Waiting for <@%s> to accept.", t.players[1])
	case seat < 0:
		t.reply(i, "This challenge is for <@%s>.", t.players[1])
	default:
		if busy := pokerSit(t.players); busy != "" {
			t.reply(i, "<@%s> is already in a match.", busy)
			return
		}
		t.game = poker.NewGame(rand.IntN(2))
		t.changed()
		t.show(i)
	}
}

func (t *pokerTable) decline(i *discordgo.InteractionCreate, seat int) {
	var notice []discordgo.MessageComponent
	switch {
	case t.game != nil:
		t.reply(i, "The match has already started.")
		return
	case seat == 1:
		notice = pokerNotice("<@%s> declined <@%s>'s challenge.", t.players[1], t.players[0])
	case seat == 0:
		notice = pokerNotice("<@%s> called off the challenge.", t.players[0])
	default:
		t.reply(i, "This challenge is for <@%s>.", t.players[1])
		return
	}
	t.timer.Stop()
	t.close()
	t.respond(i, notice)
}

func (t *pokerTable) play(i *discordgo.InteractionCreate, seat int, action string, seq int, amount string) {
	g := t.game
	switch {
	case seq != t.seq:
		t.reply(i, "The table changed before that went through.")
		return
	case seat != g.ToAct:
		t.reply(i, "It's not your turn.")
		return
	}
	o := g.Options()
	var err error
	switch action {
	case "fold":
		err = g.Act(seat, poker.Fold, 0)
	case "check":
		err = g.Act(seat, poker.Check, 0)
	case "call":
		err = g.Act(seat, poker.Call, 0)
	case "allin":
		err = g.Act(seat, poker.Raise, o.MaxRaise)
	case "raise":
		t.askAmount(i, o)
		return
	case "amount":
		to, convErr := strconv.Atoi(strings.NewReplacer(",", "", " ", "").Replace(amount))
		if convErr != nil || to < o.MinRaise || to > o.MaxRaise {
			t.reply(i, "Pick an amount from %d to %d.", o.MinRaise, o.MaxRaise)
			return
		}
		err = g.Act(seat, poker.Raise, to)
	default:
		return
	}
	if err != nil {
		t.reply(i, "You can't do that right now.")
		return
	}
	t.timeouts[seat] = 0
	t.changed()
	t.show(i)
}

func (t *pokerTable) askAmount(i *discordgo.InteractionCreate, o poker.Options) {
	verb := pokerRaiseVerb(t.game)
	label := verb
	if verb == "Raise" {
		label = "Raise to"
	}
	err := t.s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{
			CustomID: t.actionID("amount"),
			Title:    verb,
			Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
				discordgo.TextInput{
					CustomID:    "amount",
					Label:       fmt.Sprintf("%s (%d–%d)", label, o.MinRaise, o.MaxRaise),
					Style:       discordgo.TextInputShort,
					Placeholder: strconv.Itoa(o.MinRaise),
					Required:    true,
					MaxLength:   10,
				},
			}}},
		},
	})
	if err != nil {
		log.Println("Error responding to interaction", err)
	}
}

func (t *pokerTable) showHand(i *discordgo.InteractionCreate, seat int) {
	g := t.game
	cards := g.Seats[seat].Cards[:]
	text := fmt.Sprintf("## %s\n-# Hand %d", pokerCards(cards...), g.Hands)
	if len(g.Board) > 0 {
		text += ", you have " + poker.Best(append(slices.Clone(g.Board), cards...)).String()
	}
	t.reply(i, "%s", text)
}

func (t *pokerTable) askConcede(i *discordgo.InteractionCreate, seat int) {
	err := t.s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Flags:           discordgo.MessageFlagsIsComponentsV2 | discordgo.MessageFlagsEphemeral,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Components: []discordgo.MessageComponent{
				pokerContainer(pokerText("Concede the match to <@%s>?", t.players[1-seat])),
				discordgo.ActionsRow{Components: []discordgo.MessageComponent{
					discordgo.Button{Label: "Concede", Style: discordgo.DangerButton, CustomID: t.customID("resign")},
				}},
			},
		},
	})
	if err != nil {
		log.Println("Error responding to interaction", err)
	}
}

func (t *pokerTable) concede(i *discordgo.InteractionCreate, seat int) {
	t.game.Concede(seat)
	t.ending = fmt.Sprintf("<@%s> conceded", t.players[seat])
	t.changed()
	t.respond(i, []discordgo.MessageComponent{pokerContainer(pokerText("You conceded the match."))})
	t.edit(t.components())
}

func (t *pokerTable) timeUp(seq int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || seq != t.seq {
		return
	}
	if t.game == nil {
		t.close()
		t.edit(pokerNotice("The challenge to <@%s> expired.", t.players[1]))
		return
	}
	seat := t.game.ToAct
	if t.timeouts[seat]++; t.timeouts[seat] < pokerMaxTimeouts {
		t.game.Timeout()
	} else {
		t.game.Concede(seat)
		t.ending = fmt.Sprintf("<@%s> ran out of time %d turns in a row", t.players[seat], pokerMaxTimeouts)
	}
	t.changed()
	t.edit(t.components())
}

func (t *pokerTable) changed() {
	t.seq++
	t.timer.Stop()
	if !t.game.Over() {
		t.startTimer(pokerTurnTime)
		return
	}
	t.close()
	winner := t.game.Winner
	go pokerSaveMatch(t.players[winner], t.players[1-winner], t.game.Hands)
}

func (t *pokerTable) startTimer(d time.Duration) {
	seq := t.seq
	t.deadline = time.Now().Add(d)
	t.timer = time.AfterFunc(d, func() { t.timeUp(seq) })
}

func (t *pokerTable) close() {
	t.closed = true
	pokerTablesMu.Lock()
	defer pokerTablesMu.Unlock()
	delete(pokerTables, t.id)
	if t.game != nil {
		for _, player := range t.players {
			delete(pokerPlaying, player)
		}
	}
}

func pokerBusy(user string) bool {
	pokerTablesMu.Lock()
	defer pokerTablesMu.Unlock()
	return pokerPlaying[user]
}

func pokerSit(players [2]string) (busy string) {
	pokerTablesMu.Lock()
	defer pokerTablesMu.Unlock()
	for _, player := range players {
		if pokerPlaying[player] {
			return player
		}
	}
	for _, player := range players {
		pokerPlaying[player] = true
	}
	return ""
}

func (t *pokerTable) show(i *discordgo.InteractionCreate) {
	if t.respond(i, t.components()) {
		t.table = i.Interaction
	}
}

func (t *pokerTable) respond(i *discordgo.InteractionCreate, components []discordgo.MessageComponent) bool {
	err := t.s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Flags:           discordgo.MessageFlagsIsComponentsV2,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Components:      components,
		},
	})
	if err != nil {
		log.Println("Error responding to interaction", err)
	}
	return err == nil
}

func (t *pokerTable) edit(components []discordgo.MessageComponent) {
	_, err := t.s.InteractionResponseEdit(t.table, &discordgo.WebhookEdit{
		Components:      &components,
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	})
	if err != nil {
		log.Println("Error editing poker table", err)
	}
}

func (t *pokerTable) reply(i *discordgo.InteractionCreate, format string, args ...any) {
	pokerReply(t.s, i, format, args...)
}

func (t *pokerTable) customID(action string) string {
	return pokerPrefix + ":" + action + ":" + t.id
}

func (t *pokerTable) actionID(action string) string {
	return t.customID(action) + ":" + strconv.Itoa(t.seq)
}

func (t *pokerTable) challengeComponents() []discordgo.MessageComponent {
	small, big := poker.Blinds(0)
	return []discordgo.MessageComponent{
		pokerContainer(
			pokerText("%s\n<@%s> challenged <@%s> to a match.", pokerTitle, t.players[0], t.players[1]),
			pokerText("-# %d chips each. Blinds start at %d/%d and go up every %d hands. %d minutes to act, and %d timeouts in a row forfeits. The challenge expires <t:%d:R>.",
				poker.StartingStack, small, big, poker.HandsPerLevel, int(pokerTurnTime.Minutes()), pokerMaxTimeouts, t.deadline.Unix()),
		),
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "Accept", Style: discordgo.SuccessButton, CustomID: t.customID("accept")},
			discordgo.Button{Label: "Decline", Style: discordgo.DangerButton, CustomID: t.customID("decline")},
		}},
	}
}

func (t *pokerTable) components() []discordgo.MessageComponent {
	g := t.game
	if g.Over() {
		return t.finalComponents()
	}
	middle := fmt.Sprintf("Pot **%d**", g.Pot())
	if len(g.Board) > 0 {
		middle = "### " + pokerCards(g.Board...) + "\n" + middle
	}
	content := []discordgo.MessageComponent{
		pokerText("## Hand %d\n-# Heads-up hold'em · %s", g.Hands, pokerBlinds(g)),
		pokerText("%s", middle),
		pokerText("%s", t.seatsText()),
	}
	if len(g.Moves) > 0 {
		content = append(content, pokerText("%s", t.movesText(g.Moves)))
	}
	content = append(content, pokerText("%s", t.turnText()))
	if g.Last != nil {
		content = append(content, discordgo.Separator{}, pokerText("%s", t.resultText(g.Last)))
	}
	return []discordgo.MessageComponent{
		pokerContainer(content...),
		discordgo.ActionsRow{Components: t.actionButtons()},
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "My hand", Style: discordgo.SecondaryButton, CustomID: t.customID("hand")},
			discordgo.Button{Label: "Concede", Style: discordgo.SecondaryButton, CustomID: t.customID("concede")},
		}},
	}
}

func (t *pokerTable) finalComponents() []discordgo.MessageComponent {
	g := t.game
	ending := t.ending
	if ending == "" {
		ending = fmt.Sprintf("<@%s> ran out of chips", t.players[1-g.Winner])
	}
	content := []discordgo.MessageComponent{
		pokerText("## 🏆 <@%s> wins the match\n-# %s on hand %d", t.players[g.Winner], ending, g.Hands),
	}
	if g.Last != nil {
		content = append(content, discordgo.Separator{}, pokerText("%s", t.resultText(g.Last)))
	}
	return []discordgo.MessageComponent{pokerContainer(content...)}
}

func (t *pokerTable) actionButtons() []discordgo.MessageComponent {
	g := t.game
	o := g.Options()
	call := discordgo.Button{Label: "Check", Style: discordgo.SuccessButton, CustomID: t.actionID("check")}
	if o.Call > 0 {
		call.Label, call.CustomID = fmt.Sprintf("Call %d", o.Call), t.actionID("call")
		if o.Call == g.Seats[g.ToAct].Stack {
			call.Label += " (all in)"
		}
	}
	allIn := "All in"
	if o.CanRaise {
		allIn = fmt.Sprintf("All in (%d)", o.MaxRaise)
	}
	return []discordgo.MessageComponent{
		discordgo.Button{Label: "Fold", Style: discordgo.DangerButton, CustomID: t.actionID("fold"), Disabled: o.Call == 0},
		call,
		discordgo.Button{Label: pokerRaiseVerb(g) + "…", Style: discordgo.PrimaryButton, CustomID: t.actionID("raise"), Disabled: !o.CanRaise || o.MinRaise == o.MaxRaise},
		discordgo.Button{Label: allIn, Style: discordgo.PrimaryButton, CustomID: t.actionID("allin"), Disabled: !o.CanRaise},
	}
}

func (t *pokerTable) seatsText() string {
	g := t.game
	lines := make([]string, len(g.Seats))
	for seat, s := range g.Seats {
		position := "big blind"
		if seat == g.Button {
			position = "button"
		}
		chips := fmt.Sprintf("**%d** chips", s.Stack)
		if s.Stack == 0 {
			chips = "all in"
		}
		lines[seat] = fmt.Sprintf("<@%s> · %s · %s", t.players[seat], position, chips)
		if s.Bet > 0 {
			lines[seat] += fmt.Sprintf(" · bet %d", s.Bet)
		}
	}
	return strings.Join(lines, "\n")
}

func (t *pokerTable) movesText(moves []poker.Move) string {
	var b strings.Builder
	for n, m := range moves {
		if n == 0 || m.Street != moves[n-1].Street {
			if n > 0 {
				b.WriteByte('\n')
			}
			fmt.Fprintf(&b, "-# %s: ", pokerStreets[m.Street])
		} else {
			b.WriteString(", ")
		}
		b.WriteString(t.moveText(m))
	}
	return b.String()
}

func (t *pokerTable) moveText(m poker.Move) string {
	text := "<@" + t.players[m.Seat] + "> "
	switch m.Action {
	case poker.Fold:
		text += "folds"
	case poker.Check:
		text += "checks"
	case poker.Call:
		text += fmt.Sprintf("calls %d", m.Amount)
	case poker.Bet:
		text += fmt.Sprintf("bets %d", m.Amount)
	case poker.Raise:
		text += fmt.Sprintf("raises to %d", m.Amount)
	}
	if m.AllIn {
		text += " and is all in"
	}
	if m.TimedOut {
		text += " (out of time)"
	}
	return text
}

func (t *pokerTable) turnText() string {
	g := t.game
	text := fmt.Sprintf("<@%s> to act", t.players[g.ToAct])
	if call := g.Options().Call; call > 0 {
		text += fmt.Sprintf(", %d to call", call)
	}
	return text + fmt.Sprintf(" · <t:%d:R>", t.deadline.Unix())
}

func (t *pokerTable) resultText(r *poker.Result) string {
	if !r.Showdown {
		fold := r.Moves[len(r.Moves)-1]
		verb := "folded"
		if fold.TimedOut {
			verb = "ran out of time and folded"
		}
		return fmt.Sprintf("**Hand %d** · <@%s> %s %s, and <@%s> won %d",
			r.Number, t.players[fold.Seat], verb, pokerFoldedOn[fold.Street], t.players[1-fold.Seat], r.Won[1-fold.Seat])
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**Hand %d** · %s", r.Number, pokerCards(r.Board...))
	for seat, player := range t.players {
		fmt.Fprintf(&b, "\n<@%s> %s · %s", player, pokerCards(r.Cards[seat][:]...), r.Best[seat])
	}
	if r.Won[0] > 0 && r.Won[1] > 0 {
		fmt.Fprintf(&b, "\nSplit pot of %d", r.Won[0]+r.Won[1])
		return b.String()
	}
	winner := 0
	if r.Won[1] > 0 {
		winner = 1
	}
	fmt.Fprintf(&b, "\n<@%s> won %d", t.players[winner], r.Won[winner])
	if kicker := r.Best[winner].Kicker(r.Best[1-winner]); kicker != "" {
		b.WriteString(" with the " + kicker)
	}
	return b.String()
}

func pokerRaiseVerb(g *poker.Game) string {
	if g.Seats[1-g.ToAct].Bet == 0 {
		return "Bet"
	}
	return "Raise"
}

func pokerBlinds(g *poker.Game) string {
	small, big := g.Blinds()
	text := fmt.Sprintf("blinds %d/%d", small, big)
	if left, ok := g.HandsLeftInLevel(); ok && left == 1 {
		text += ", going up next hand"
	} else if ok {
		text += fmt.Sprintf(", going up in %d hands", left)
	}
	return text
}

func pokerModalValue(data discordgo.ModalSubmitInteractionData) string {
	for _, c := range data.Components {
		if row, ok := c.(*discordgo.ActionsRow); ok {
			for _, c := range row.Components {
				if input, ok := c.(*discordgo.TextInput); ok {
					return input.Value
				}
			}
		}
	}
	return ""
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
			Flags:           discordgo.MessageFlagsIsComponentsV2,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Components:      []discordgo.MessageComponent{pokerContainer(pokerText("%s", content.String()))},
		},
	})
	if err != nil {
		log.Println("Error responding to interaction", err)
	}
}

func pokerSaveMatch(winner, loser string, hands int) {
	ctx, cancel := context.WithTimeout(context.Background(), pokerDBTimeout)
	defer cancel()
	if _, err := database.Pool.Exec(ctx, insertPokerMatchSQL, winner, loser, hands, time.Now().UnixMilli()); err != nil {
		log.Println("Error saving poker match", err)
	}
}

func pokerReply(s *discordgo.Session, i *discordgo.InteractionCreate, format string, args ...any) {
	err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Flags:           discordgo.MessageFlagsIsComponentsV2 | discordgo.MessageFlagsEphemeral,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Components:      []discordgo.MessageComponent{pokerContainer(pokerText(format, args...))},
		},
	})
	if err != nil {
		log.Println("Error responding to interaction", err)
	}
}

func pokerNotice(format string, args ...any) []discordgo.MessageComponent {
	return []discordgo.MessageComponent{pokerContainer(pokerText("%s\n%s", pokerTitle, fmt.Sprintf(format, args...)))}
}

func pokerCards(cards ...poker.Card) string {
	texts := make([]string, len(cards))
	for n, c := range cards {
		texts[n] = "`" + c.String() + "`"
	}
	return strings.Join(texts, " ")
}

func pokerText(format string, args ...any) discordgo.TextDisplay {
	return discordgo.TextDisplay{Content: fmt.Sprintf(format, args...)}
}

func pokerContainer(components ...discordgo.MessageComponent) discordgo.Container {
	return discordgo.Container{AccentColor: new(pokerColor), Components: components}
}
