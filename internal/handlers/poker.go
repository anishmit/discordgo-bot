package handlers

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/anishmit/discordgo-bot/internal/poker"
)

const (
	pokerPrefix = "poker"
	// pokerTokenLife is a little under the 15 minutes Discord accepts an interaction's token for.
	pokerTokenLife = 14 * time.Minute
	// pokerResultLife is how long a finished match waits for a player who missed the end to look at the result.
	pokerResultLife = 24 * time.Hour
	// pokerAskWait is how long a new match waits for the opponent's prompt to post before answering the starter,
	// so the prompt lands above the starter's table without missing the 3 seconds Discord gives for an answer.
	pokerAskWait = 1500 * time.Millisecond
)

// pokerBotThink is how long the bot takes over a move, so the player sees each move before the next.
var pokerBotThink = func(r *rand.Rand) time.Duration {
	return time.Second + time.Duration(r.Int64N(int64(time.Second)))
}

// pokerBotPause is how much longer the bot waits before opening a hand, so the player can see how the last one ended.
var pokerBotPause = 3 * time.Second

var (
	pokerStreets = [...]string{"Preflop", "Flop", "Turn", "River"}

	pokerTablesMu sync.Mutex
	pokerTables   = map[string]*pokerTable{}
	// pokerSeats holds the matches each player is in, and pokerUnseen the finished ones whose results they missed,
	// oldest first.
	pokerSeats  = map[string][]*pokerTable{}
	pokerUnseen = map[string][]*pokerTable{}
)

// A pokerTable is one match, played on tables only each player can see. Something public goes out only when a
// player has to press a button the bot can't send them privately: when the match starts, when it's their turn after
// they've been away too long for the bot to reach them, and when it ends if they missed it.
type pokerTable struct {
	id      string
	s       *discordgo.Session
	channel string
	players [2]string
	names   [2]string
	avatars [2]string
	posts   chan struct{}

	mu   sync.Mutex
	game *poker.Game
	// seq goes up with every move, and the action buttons carry it so a click on an old table is refused.
	seq int
	// views are the private messages showing each player their table, and latest is each player's newest
	// interaction. A bot can only send, change or delete someone's private messages through their interactions,
	// for 15 minutes after each one.
	views   [2]pokerView
	latest  [2]*discordgo.Interaction
	notices [2]string
	dirty   [2]bool
	moved   bool
	// prompts are the public messages asking each player to open their table.
	prompts [2]string
	final   *pokerFinal
	unseen  [2]bool

	started  time.Time
	conceded bool
	over     bool
	// bot is the bot's seat, when someone plays against it.
	bot *pokerBot
}

// pokerBot is the bot playing one seat of a match. Its moves come from the table, never from interactions. history
// is the betting of the other player's latest hands from earlier matches, which the hard bot remembers.
type pokerBot struct {
	seat    int
	level   poker.Level
	rng     *rand.Rand
	history []poker.Seen
}

// A pokerView is a private message showing a player their table, reached through the webhook of one of their
// interactions: as its original response, or by the id of a followup. It isn't filled while it's a deferred answer
// still waiting for its first table.
type pokerView struct {
	via    *discordgo.Interaction
	ref    string
	id     string
	filled bool
}

// pokerScreen is one player's table at a moment, gathered while the table is locked and drawn after.
type pokerScreen struct {
	seat     int
	view     pokerView
	latest   *discordgo.Interaction
	table    pokerTableView
	line     string
	details  string
	controls []discordgo.MessageComponent
}

type pokerPrompt struct {
	seat        int
	text, label string
}

// pokerFinal is the end of a match as each player sees it.
type pokerFinal struct {
	lines [2]string
	stats string
	links []discordgo.MessageComponent
	image []byte
}

// pokerEdit lists the message's attachments, since an edit that doesn't would keep the old image beside the new one.
type pokerEdit struct {
	Flags           discordgo.MessageFlags            `json:"flags"`
	Components      []discordgo.MessageComponent      `json:"components"`
	Attachments     []pokerAttachment                 `json:"attachments"`
	AllowedMentions *discordgo.MessageAllowedMentions `json:"allowed_mentions"`
}

type pokerAttachment struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
}

func init() {
	registerReadyHandler(pokerReadyHandler)
	registerCommandHandler("poker", pokerCommandHandler)
	registerComponentHandler(pokerPrefix, pokerComponentHandler)
	registerModalHandler(pokerPrefix, pokerModalHandler)
}

func pokerCommandHandler(s *discordgo.Session, i *discordgo.InteractionCreate) {
	switch option := i.ApplicationCommandData().Options[0]; option.Name {
	case "play":
		pokerPlay(s, i, option.Options[0].UserValue(nil))
	case "table":
		pokerTableCommand(s, i)
	case "leaderboard":
		pokerLeaderboard(s, i)
	}
}

func pokerPlay(s *discordgo.Session, i *discordgo.InteractionCreate, opponent *discordgo.User) {
	opponentNick := ""
	if resolved := i.ApplicationCommandData().Resolved; resolved != nil {
		if user := resolved.Users[opponent.ID]; user != nil {
			opponent = user
		}
		if member := resolved.Members[opponent.ID]; member != nil {
			opponentNick = member.Nick
		}
	}
	starter, starterNick := i.User, ""
	if i.Member != nil {
		starter, starterNick = i.Member.User, i.Member.Nick
	}
	switch {
	case opponent.ID == starter.ID:
		pokerReply(s, i, "You can't play against yourself.")
	case opponent.Bot && opponent.ID != s.State.User.ID:
		pokerReply(s, i, "That bot can't play. Pick me to play against a bot.")
	case !pokerCanPost(s, i.ChannelID):
		pokerReply(s, i, "I need permission to send messages here to deal the game.")
	case opponent.ID == s.State.User.ID:
		pokerChooseLevel(s, i, starter.ID)
	default:
		t := &pokerTable{
			id:      i.ID,
			s:       s,
			channel: i.ChannelID,
			players: [2]string{starter.ID, opponent.ID},
			names:   [2]string{cmp.Or(starterNick, starter.DisplayName()), cmp.Or(opponentNick, opponent.DisplayName())},
			avatars: [2]string{starter.AvatarURL("128"), opponent.AvatarURL("128")},
			posts:   make(chan struct{}, 1),
			game:    poker.NewGame(rand.IntN(2)),
			started: time.Now(),
		}
		if existing := pokerSit(t); existing != nil {
			existing.already(i)
		} else {
			t.deal(i)
		}
	}
}

// pokerChooseLevel asks the starter how well the bot should play. Picking a level deals the match.
func pokerChooseLevel(s *discordgo.Session, i *discordgo.InteractionCreate, starter string) {
	pokerTablesMu.Lock()
	existing := pokerMatchBetween(starter, s.State.User.ID)
	pokerTablesMu.Unlock()
	if existing != nil {
		existing.already(i)
		return
	}
	styles := [...]discordgo.ButtonStyle{poker.Easy: discordgo.SuccessButton, poker.Medium: discordgo.PrimaryButton, poker.Hard: discordgo.DangerButton}
	var buttons []discordgo.MessageComponent
	for _, level := range poker.Levels {
		buttons = append(buttons, discordgo.Button{Label: pokerCapitalize(level.String()), Style: styles[level], CustomID: pokerPrefix + ":bot:" + level.String()})
	}
	err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Flags:           discordgo.MessageFlagsIsComponentsV2 | discordgo.MessageFlagsEphemeral,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Components: []discordgo.MessageComponent{
				pokerText("**Choose a difficulty**\n" +
					"**Easy** · raises good hands, calls by pot odds, bluffs now and then\n" +
					"**Medium** · Nash push/fold when short, adapts to you\n" +
					"**Hard** · game-theory solver, learns how you play\n" +
					pokerRules() + "\n-# Bot matches don't count toward records."),
				discordgo.ActionsRow{Components: buttons},
			},
		},
	})
	if err != nil {
		log.Println("Error responding to interaction", err)
	}
}

// pokerPlayBot deals a match against the bot at the level the starter picked, and the question becomes their table.
func pokerPlayBot(s *discordgo.Session, i *discordgo.InteractionCreate, name string) {
	level, ok := poker.LevelNamed(name)
	if !ok {
		return
	}
	starter, starterNick := i.User, ""
	if i.Member != nil {
		starter, starterNick = i.Member.User, i.Member.Nick
	}
	me, myNick := s.State.User, ""
	if member, err := s.State.Member(i.GuildID, me.ID); err == nil {
		myNick = member.Nick
	}
	t := &pokerTable{
		id:      i.ID,
		s:       s,
		channel: i.ChannelID,
		players: [2]string{starter.ID, me.ID},
		names:   [2]string{cmp.Or(starterNick, starter.DisplayName()), cmp.Or(myNick, me.DisplayName())},
		avatars: [2]string{starter.AvatarURL("128"), me.AvatarURL("128")},
		posts:   make(chan struct{}, 1),
		game:    poker.NewGame(rand.IntN(2)),
		started: time.Now(),
		bot:     &pokerBot{seat: 1, level: level, rng: rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))},
	}
	if existing := pokerSit(t); existing != nil {
		existing.already(i)
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	dealing := &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Flags:           discordgo.MessageFlagsIsComponentsV2,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Components:      []discordgo.MessageComponent{pokerText(fmt.Sprintf("Dealing a match against me on **%s**…", pokerCapitalize(level.String())))},
		},
	}
	if t.respond(i, dealing) {
		t.views[0], t.latest[0] = pokerView{via: i.Interaction, ref: "@original"}, i.Interaction
	}
	if level == poker.Hard {
		go t.remember(starter.ID)
	}
	go t.post()
	t.changed()
}

// remember loads how the player has played their latest hands for the bot, which picks it up from its next move.
func (t *pokerTable) remember(player string) {
	history, err := pokerHistoryOf(player, 1-t.bot.seat)
	if err != nil {
		log.Println("Error loading a poker player's history", err)
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.bot.history = history
}

// pokerTableCommand brings back each of a player's tables, after the results of any matches they missed the end of.
// The first fills the answer to the command, and the rest wait in private messages of their own, in order.
func pokerTableCommand(s *discordgo.Session, i *discordgo.InteractionCreate) {
	user := interactionUserID(i)
	pokerTablesMu.Lock()
	tables := slices.Concat(pokerUnseen[user], pokerSeats[user])
	pokerTablesMu.Unlock()
	if len(tables) == 0 {
		pokerReply(s, i, "You're not in a poker match.")
		return
	}
	if !tables[0].think(i) {
		return
	}
	for n, t := range tables {
		seat := slices.Index(t.players[:], user)
		view := pokerView{via: i.Interaction, ref: "@original"}
		if n > 0 {
			msg, err := s.FollowupMessageCreate(i.Interaction, true, &discordgo.WebhookParams{
				Flags:           discordgo.MessageFlagsIsComponentsV2 | discordgo.MessageFlagsEphemeral,
				Components:      []discordgo.MessageComponent{pokerText(fmt.Sprintf("Opening your match against <@%s>…", t.players[1-seat]))},
				AllowedMentions: &discordgo.MessageAllowedMentions{},
			})
			if err != nil {
				log.Println("Error sending poker table", err)
				continue
			}
			view = pokerView{via: i.Interaction, ref: msg.ID, id: msg.ID}
		}
		t.mu.Lock()
		t.fill(seat, view, i.Interaction)
		t.mu.Unlock()
	}
}

func pokerCanPost(s *discordgo.Session, channelID string) bool {
	need := int64(discordgo.PermissionViewChannel | discordgo.PermissionSendMessages)
	if channel, err := s.State.Channel(channelID); err == nil && channel.IsThread() {
		channelID, need = channel.ParentID, discordgo.PermissionViewChannel|discordgo.PermissionSendMessagesInThreads
	}
	perms, err := s.State.UserChannelPermissions(s.State.User.ID, channelID)
	return err != nil || perms&need == need
}

// pokerSit seats both players at t, or says which match they're already playing against each other. Anyone can play
// any number of matches at once, one against each opponent, and the bot isn't seated, so it plays everyone who asks.
func pokerSit(t *pokerTable) *pokerTable {
	pokerTablesMu.Lock()
	defer pokerTablesMu.Unlock()
	if existing := pokerMatchBetween(t.players[0], t.players[1]); existing != nil {
		return existing
	}
	for seat, player := range t.players {
		if !t.isBot(seat) {
			pokerSeats[player] = append(pokerSeats[player], t)
		}
	}
	pokerTables[t.id] = t
	return nil
}

// pokerMatchBetween is the match player is in against opponent, if there is one. pokerTablesMu must be held.
func pokerMatchBetween(player, opponent string) *pokerTable {
	for _, t := range pokerSeats[player] {
		if slices.Contains(t.players[:], opponent) {
			return t
		}
	}
	return nil
}

// pokerForget takes t off a player's list in m. pokerTablesMu must be held.
func pokerForget(m map[string][]*pokerTable, player string, t *pokerTable) {
	if rest := slices.DeleteFunc(m[player], func(o *pokerTable) bool { return o == t }); len(rest) > 0 {
		m[player] = rest
	} else {
		delete(m, player)
	}
}

// already answers a player who tried to start another match against their opponent in this one.
func (t *pokerTable) already(i *discordgo.InteractionCreate) {
	opponent := 1 - slices.Index(t.players[:], interactionUserID(i))
	who := fmt.Sprintf("<@%s>", t.players[opponent])
	if t.isBot(opponent) {
		who = "me"
	}
	t.privately(i, []discordgo.MessageComponent{
		pokerText("You're already in a match against " + who + "."),
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "Open table", Style: discordgo.PrimaryButton, CustomID: t.customID("open")},
		}},
	})
}

func (t *pokerTable) isBot(seat int) bool {
	return t.bot != nil && t.bot.seat == seat
}

// deal starts the match. The opponent is asked to open their table, and then the starter's table is the answer to
// their command, so it comes after the prompt in the channel.
func (t *pokerTable) deal(i *discordgo.InteractionCreate) {
	asked := make(chan struct{})
	go func() {
		defer close(asked)
		t.ask(pokerPrompt{1, fmt.Sprintf("<@%s>, <@%s> started a poker match against you.\n%s", t.players[1], t.players[0], pokerRules()), "Open table"})
	}()
	select {
	case <-asked:
	case <-time.After(pokerAskWait):
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.think(i) {
		t.views[0], t.latest[0] = pokerView{via: i.Interaction, ref: "@original"}, i.Interaction
	}
	go t.post()
	t.changed()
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
	if parts[1] == "bot" {
		pokerPlayBot(s, i, parts[2])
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

	seat := slices.Index(t.players[:], interactionUserID(i))
	switch action := parts[1]; {
	case seat < 0:
		t.reply(i, "This isn't your game.")
	case action == "open":
		t.open(i, seat)
	case t.over:
		t.reply(i, "This match is over.")
	case action == "concede":
		t.askConcede(i, seat)
	case action == "resign":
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

// open answers a player privately with their table, replacing the one they had, or with the result once the
// match is over.
func (t *pokerTable) open(i *discordgo.InteractionCreate, seat int) {
	if t.think(i) {
		t.fill(seat, pokerView{via: i.Interaction, ref: "@original"}, i.Interaction)
	}
}

// fill puts a player's table in view, a private message waiting for it, in place of the one they had, or the result
// once the match is over. latest is the interaction that made view.
func (t *pokerTable) fill(seat int, view pokerView, latest *discordgo.Interaction) {
	t.unprompt(seat)
	if t.final != nil {
		t.reveal(seat, view)
		return
	}
	old := t.views[seat]
	t.views[seat], t.latest[seat], t.dirty[seat] = view, latest, true
	go t.remove(old)
	t.signal()
}

// reveal fills view with the end of the match.
func (t *pokerTable) reveal(seat int, view pokerView) {
	components, files := t.final.message(seat)
	go t.edit(view, components, files...)
	if !t.unseen[seat] {
		return
	}
	t.unseen[seat] = false
	if t.unseen[1-seat] {
		pokerTablesMu.Lock()
		pokerForget(pokerUnseen, t.players[seat], t)
		pokerTablesMu.Unlock()
		return
	}
	go t.retire()
}

// play makes a move from a player's table. Anything that stops it shows as a note on their next table rather than
// as a message of its own.
func (t *pokerTable) play(i *discordgo.InteractionCreate, seat int, action string, seq int, amount string) {
	g := t.game
	o := g.Options()
	if action == "raise" && seq == t.seq && seat == g.ToAct {
		t.askAmount(i, o)
		return
	}
	t.acknowledge(i)
	t.touch(i, seat)
	var notice string
	switch {
	case seq != t.seq:
		notice = "The table changed, try again."
	case seat != g.ToAct:
		notice = "It's not your turn."
	default:
		notice = t.act(seat, action, amount, o)
	}
	if notice != "" {
		t.notices[seat], t.dirty[seat] = notice, true
		t.signal()
		return
	}
	t.changed()
}

func (t *pokerTable) act(seat int, action, amount string, o poker.Options) string {
	g := t.game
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
	case "amount":
		to, convErr := strconv.Atoi(strings.NewReplacer(",", "", " ", "").Replace(amount))
		if convErr != nil || to < o.MinRaise || to > o.MaxRaise {
			return fmt.Sprintf("Pick an amount from %d to %d.", o.MinRaise, o.MaxRaise)
		}
		err = g.Act(seat, poker.Raise, to)
	default:
		err = poker.ErrIllegal
	}
	if err != nil {
		return "You can't do that right now."
	}
	return ""
}

// touch notes a click on one of a player's tables that has just been acknowledged. The click can reach the table it
// was on, and lets the bot send the player private messages for 15 minutes. A table that isn't their current one
// is out of date, so it goes.
func (t *pokerTable) touch(i *discordgo.InteractionCreate, seat int) {
	t.latest[seat] = i.Interaction
	t.unprompt(seat)
	clicked := pokerView{via: i.Interaction, ref: "@original", filled: true}
	if i.Message != nil {
		clicked.id = i.Message.ID
	}
	if clicked.id != "" && clicked.id == t.views[seat].id {
		t.views[seat] = clicked
		return
	}
	go t.remove(clicked)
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

func (t *pokerTable) askConcede(i *discordgo.InteractionCreate, seat int) {
	t.latest[seat] = i.Interaction
	t.unprompt(seat)
	t.privately(i, []discordgo.MessageComponent{
		pokerText(fmt.Sprintf("Concede the match to <@%s>?", t.players[1-seat])),
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "Concede", Style: discordgo.DangerButton, CustomID: t.customID("resign")},
		}},
	})
}

func (t *pokerTable) concede(i *discordgo.InteractionCreate, seat int) {
	t.acknowledge(i)
	t.latest[seat] = i.Interaction
	go t.remove(pokerView{via: i.Interaction, ref: "@original"})
	t.game.Concede(seat)
	t.conceded = true
	t.changed()
}

func (t *pokerTable) changed() {
	t.seq++
	t.dirty, t.moved = [2]bool{true, true}, true
	switch {
	case t.game.Over():
		t.over = true
		t.free()
	case t.isBot(t.game.ToAct):
		wait := pokerBotThink(t.bot.rng)
		if len(t.game.Moves) == 0 && t.game.Last != nil {
			wait += pokerBotPause
		}
		view := t.game.View()
		view.Past = append(slices.Clone(t.bot.history), view.Past...)
		go t.botMove(t.seq, view, rand.New(rand.NewPCG(t.bot.rng.Uint64(), t.bot.rng.Uint64())), time.Now().Add(wait))
	}
	t.signal()
}

// botMove works out the bot's move from view without holding the table, so the player's clicks never wait on it,
// and makes it once the time it takes to think has passed, unless the table changed meanwhile.
func (t *pokerTable) botMove(seq int, view poker.View, rng *rand.Rand, at time.Time) {
	action, to := poker.Decide(view, t.bot.level, rng)
	time.Sleep(time.Until(at))
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.seq != seq || t.over {
		return
	}
	if err := t.game.Act(t.bot.seat, action, to); err != nil {
		log.Println("Error making the poker bot's move", err)
		action = poker.Fold
		if t.game.Options().Call == 0 {
			action = poker.Check
		}
		if err := t.game.Act(t.bot.seat, action, 0); err != nil {
			log.Println("Error making the poker bot's move", err)
			return
		}
	}
	t.changed()
}

func (t *pokerTable) signal() {
	select {
	case t.posts <- struct{}{}:
	default:
	}
}

// post keeps both players' tables up to date, and asks a player to open theirs when the bot can't reach them. A
// prompt goes out before the tables, so a player's newest table is always the last thing they see. Changes that
// come in while it's busy are shown together, and a table that can't be drawn is shown as text.
func (t *pokerTable) post() {
	for range t.posts {
		t.mu.Lock()
		if t.over {
			t.mu.Unlock()
			t.finish()
			return
		}
		actor := t.game.ToAct
		var screens []pokerScreen
		for _, seat := range [2]int{actor, 1 - actor} {
			if t.dirty[seat] && t.reachable(seat) {
				screens = append(screens, t.screen(seat))
			}
			t.dirty[seat], t.notices[seat] = false, ""
		}
		var prompt *pokerPrompt
		if t.moved && !t.reachable(actor) && !t.isBot(actor) && t.prompts[actor] == "" {
			prompt = &pokerPrompt{actor, fmt.Sprintf("<@%s>, it's your turn against <@%s>.", t.players[actor], t.players[1-actor]), "Open table"}
		}
		t.moved = false
		t.mu.Unlock()

		if prompt != nil {
			t.ask(*prompt)
		}
		var wg sync.WaitGroup
		for _, sc := range screens {
			components, files := sc.draw()
			wg.Go(func() { t.show(sc.seat, sc.view, sc.latest, components, files) })
		}
		wg.Wait()
	}
}

// finish saves the match and shows each player the result. A player the bot can't reach is asked to open it.
func (t *pokerTable) finish() {
	t.mu.Lock()
	game := t.record()
	t.mu.Unlock()
	id, err := pokerSaveGame(game)
	if err != nil {
		log.Println("Error saving poker game", err)
	}
	final := &pokerFinal{stats: t.statsText(game), links: pokerLinks(id)}
	if final.image, err = pokerRender("result", t.resultView(game)); err != nil {
		log.Println("Error drawing poker result", err)
	}
	for seat := range t.players {
		final.lines[seat] = fmt.Sprintf("**<@%s> won the match**", t.players[game.Winner])
		if seat == game.Winner {
			final.lines[seat] = "**You won the match!**"
		}
	}

	t.mu.Lock()
	t.final = final
	views, latest, prompts := t.views, t.latest, t.prompts
	var missed []int
	for seat, player := range t.players {
		if !t.reachable(seat) && !t.isBot(seat) {
			missed = append(missed, seat)
			t.unseen[seat] = true
			pokerTablesMu.Lock()
			pokerUnseen[player] = append(pokerUnseen[player], t)
			pokerTablesMu.Unlock()
		}
	}
	t.prompts = [2]string{}
	t.mu.Unlock()

	for _, prompt := range prompts {
		if prompt != "" {
			t.deleteMessage(prompt)
		}
	}
	for _, seat := range missed {
		t.ask(pokerPrompt{seat, fmt.Sprintf("<@%s>, your match against <@%s> is over.", t.players[seat], t.players[1-seat]), "See result"})
	}
	var wg sync.WaitGroup
	for seat := range t.players {
		if !slices.Contains(missed, seat) && !t.isBot(seat) {
			components, files := final.message(seat)
			wg.Go(func() { t.show(seat, views[seat], latest[seat], components, files) })
		}
	}
	wg.Wait()
	if len(missed) == 0 {
		t.retire()
		return
	}
	time.AfterFunc(pokerResultLife, t.retire)
}

// show puts a table or result in front of a player. A deferred answer gets filled in. Otherwise it goes out as a
// new private message at the bottom of the channel, and the one it replaces is deleted.
func (t *pokerTable) show(seat int, view pokerView, latest *discordgo.Interaction, components []discordgo.MessageComponent, files []*discordgo.File) {
	var shown pokerView
	switch {
	case !view.filled && view.reachable():
		id, ok := t.edit(view, components, files...)
		if !ok {
			return
		}
		shown = pokerView{view.via, view.ref, id, true}
	case !pokerExpired(latest):
		msg, err := t.s.FollowupMessageCreate(latest, true, &discordgo.WebhookParams{
			Flags:           discordgo.MessageFlagsIsComponentsV2 | discordgo.MessageFlagsEphemeral,
			Components:      components,
			Files:           files,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
		})
		if err != nil {
			log.Println("Error sending poker table", err)
			return
		}
		shown = pokerView{latest, msg.ID, msg.ID, true}
	default:
		return
	}
	t.mu.Lock()
	old := t.views[seat]
	current := old.same(view)
	if current {
		t.views[seat] = shown
	}
	t.mu.Unlock()
	switch {
	case !current:
		t.remove(shown)
	case view.filled:
		t.remove(old)
	}
}

// ask pings a player in public with a button that opens their table, for when the bot can't reach them privately.
// It replaces any earlier one.
func (t *pokerTable) ask(p pokerPrompt) {
	msg, err := t.s.ChannelMessageSendComplex(t.channel, &discordgo.MessageSend{
		Flags:           discordgo.MessageFlagsIsComponentsV2,
		AllowedMentions: &discordgo.MessageAllowedMentions{Users: []string{t.players[p.seat]}},
		Components: []discordgo.MessageComponent{
			pokerText(p.text),
			discordgo.ActionsRow{Components: []discordgo.MessageComponent{
				discordgo.Button{Label: p.label, Style: discordgo.PrimaryButton, CustomID: t.customID("open")},
			}},
		},
	})
	if err != nil {
		log.Println("Error asking a poker player to open their table", err)
		return
	}
	t.mu.Lock()
	old := t.prompts[p.seat]
	t.prompts[p.seat] = msg.ID
	t.mu.Unlock()
	if old != "" {
		t.deleteMessage(old)
	}
}

func (t *pokerTable) unprompt(seat int) {
	if id := t.prompts[seat]; id != "" {
		t.prompts[seat] = ""
		go t.deleteMessage(id)
	}
}

func (t *pokerTable) deleteMessage(id string) {
	if err := t.s.ChannelMessageDelete(t.channel, id); err != nil {
		log.Println("Error deleting poker prompt", err)
	}
}

// edit changes a private message and says what its id is.
func (t *pokerTable) edit(v pokerView, components []discordgo.MessageComponent, files ...*discordgo.File) (string, bool) {
	edit := pokerEdit{
		Flags:           discordgo.MessageFlagsIsComponentsV2,
		Components:      components,
		Attachments:     []pokerAttachment{},
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	}
	for n, file := range files {
		edit.Attachments = append(edit.Attachments, pokerAttachment{strconv.Itoa(n), file.Name})
	}
	var msg discordgo.Message
	contentType, body, err := discordgo.MultipartBodyWithJSON(edit, files)
	if err == nil {
		uri := discordgo.EndpointWebhookMessage(v.via.AppID, v.via.Token, v.ref)
		var response []byte
		if response, err = t.s.RequestRaw(http.MethodPatch, uri, contentType, body, uri, 0); err == nil {
			err = json.Unmarshal(response, &msg)
		}
	}
	if err != nil {
		log.Println("Error editing poker table", err)
		return "", false
	}
	return msg.ID, true
}

func (t *pokerTable) remove(v pokerView) {
	if !v.reachable() {
		return
	}
	err := t.s.WebhookMessageDelete(v.via.AppID, v.via.Token, v.ref)
	var rest *discordgo.RESTError
	if errors.As(err, &rest) && rest.Message != nil && rest.Message.Code == discordgo.ErrCodeUnknownMessage {
		return
	}
	if err != nil {
		log.Println("Error deleting poker table", err)
	}
}

// reachable is whether the bot can put something in front of a player privately right now.
func (t *pokerTable) reachable(seat int) bool {
	v := t.views[seat]
	return !v.filled && v.reachable() || !pokerExpired(t.latest[seat])
}

func (v pokerView) reachable() bool {
	return v.via != nil && !pokerExpired(v.via)
}

// same is whether two views show the same message, however they reach it.
func (v pokerView) same(w pokerView) bool {
	if v.id != "" || w.id != "" {
		return v.id == w.id
	}
	return v.via == w.via
}

func pokerExpired(i *discordgo.Interaction) bool {
	if i == nil {
		return true
	}
	created, err := discordgo.SnowflakeTimestamp(i.ID)
	return err != nil || time.Since(created) > pokerTokenLife
}

// free lets the players start another match against each other.
func (t *pokerTable) free() {
	pokerTablesMu.Lock()
	defer pokerTablesMu.Unlock()
	for _, player := range t.players {
		pokerForget(pokerSeats, player, t)
	}
}

// retire forgets a finished match, once nobody is waiting to see its result.
func (t *pokerTable) retire() {
	pokerTablesMu.Lock()
	defer pokerTablesMu.Unlock()
	delete(pokerTables, t.id)
	for _, player := range t.players {
		pokerForget(pokerUnseen, player, t)
	}
}

func (t *pokerTable) acknowledge(i *discordgo.InteractionCreate) {
	t.respond(i, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredMessageUpdate})
}

// think answers with a private message to fill in once the table is drawn, since drawing can take longer than
// Discord waits for an answer.
func (t *pokerTable) think(i *discordgo.InteractionCreate) bool {
	return t.respond(i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral},
	})
}

func (t *pokerTable) privately(i *discordgo.InteractionCreate, components []discordgo.MessageComponent) bool {
	return t.respond(i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Flags:           discordgo.MessageFlagsIsComponentsV2 | discordgo.MessageFlagsEphemeral,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Components:      components,
		},
	})
}

func (t *pokerTable) respond(i *discordgo.InteractionCreate, response *discordgo.InteractionResponse) bool {
	if err := t.s.InteractionRespond(i.Interaction, response); err != nil {
		log.Println("Error responding to interaction", err)
		return false
	}
	return true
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

func pokerRules() string {
	small, big := poker.Blinds(0)
	return fmt.Sprintf("-# %d chips each · blinds start at %d/%d and go up every %d hands", poker.StartingStack, small, big, poker.HandsPerLevel)
}

func (f *pokerFinal) message(seat int) ([]discordgo.MessageComponent, []*discordgo.File) {
	if f.image == nil {
		return append([]discordgo.MessageComponent{pokerText(f.lines[seat] + "\n" + f.stats)}, f.links...), nil
	}
	return append([]discordgo.MessageComponent{pokerText(f.lines[seat]), pokerGallery("result.png")}, f.links...), []*discordgo.File{pokerFile("result.png", f.image)}
}

func (t *pokerTable) screen(seat int) pokerScreen {
	line := t.line(seat)
	if t.notices[seat] != "" {
		line += "\n-# " + t.notices[seat]
	}
	return pokerScreen{
		seat:     seat,
		view:     t.views[seat],
		latest:   t.latest[seat],
		table:    t.tableView(seat),
		line:     line,
		details:  t.details(seat),
		controls: t.controls(seat),
	}
}

func (sc pokerScreen) draw() ([]discordgo.MessageComponent, []*discordgo.File) {
	image, err := pokerRender("table", sc.table)
	if err != nil {
		log.Println("Error drawing poker table", err)
		return append([]discordgo.MessageComponent{pokerText(sc.line + "\n" + sc.details)}, sc.controls...), nil
	}
	return append([]discordgo.MessageComponent{pokerText(sc.line), pokerGallery("table.png")}, sc.controls...), []*discordgo.File{pokerFile("table.png", image)}
}

// line is the text over a player's table, saying whose turn it is and what just happened.
func (t *pokerTable) line(seat int) string {
	g := t.game
	text := fmt.Sprintf("Waiting for <@%s>", t.players[g.ToAct])
	if seat == g.ToAct {
		text = "**Your turn**"
	}
	if n := len(g.Moves); n > 0 {
		last := g.Moves[n-1]
		text += " · " + t.moveText(seat, last)
		if last.Street != g.Street {
			text += ", on to the " + strings.ToLower(pokerStreets[g.Street])
		}
	} else if g.Last != nil {
		text += " · last hand, " + t.winnerText(seat, g.Last)
	}
	return text
}

func (t *pokerTable) moveText(viewer int, m poker.Move) string {
	who, is := fmt.Sprintf("<@%s>", t.players[m.Seat]), "is"
	if m.Seat == viewer {
		who, is = "you", "are"
	}
	var text string
	switch m.Action {
	case poker.Check:
		text = who + " checked"
	case poker.Call:
		text = fmt.Sprintf("%s called **%d**", who, m.Amount)
	case poker.Bet:
		text = fmt.Sprintf("%s bet **%d**", who, m.Amount)
	case poker.Raise:
		text = fmt.Sprintf("%s raised to **%d**", who, m.Amount)
	}
	if m.AllIn {
		text += fmt.Sprintf(" and %s all in", is)
	}
	return text
}

func (t *pokerTable) winnerText(viewer int, r *poker.Result) string {
	if r.Won[0] > 0 && r.Won[1] > 0 {
		return fmt.Sprintf("split the **%d** pot", r.Won[0]+r.Won[1])
	}
	w := pokerWinner(r)
	if w == viewer {
		return fmt.Sprintf("you won the **%d** pot", r.Won[w])
	}
	return fmt.Sprintf("<@%s> won the **%d** pot", t.players[w], r.Won[w])
}

func (t *pokerTable) controls(seat int) []discordgo.MessageComponent {
	concede := discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "Concede", Style: discordgo.SecondaryButton, CustomID: t.customID("concede")},
	}}
	if t.game.ToAct != seat {
		return []discordgo.MessageComponent{concede}
	}
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: t.actionButtons()}, concede}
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
		allIn = fmt.Sprintf("All in %d", o.MaxRaise)
	}
	return []discordgo.MessageComponent{
		discordgo.Button{Label: "Fold", Style: discordgo.DangerButton, CustomID: t.actionID("fold"), Disabled: o.Call == 0},
		call,
		discordgo.Button{Label: pokerRaiseVerb(g) + "…", Style: discordgo.PrimaryButton, CustomID: t.actionID("raise"), Disabled: !o.CanRaise || o.MinRaise == o.MaxRaise},
		discordgo.Button{Label: allIn, Style: discordgo.PrimaryButton, CustomID: t.actionID("allin"), Disabled: !o.CanRaise},
	}
}

// details is a player's table as text, shown under the line when the table can't be drawn.
func (t *pokerTable) details(seat int) string {
	g := t.game
	var b strings.Builder
	if len(g.Board) > 0 {
		fmt.Fprintf(&b, "Board %s\n", pokerCards(g.Board...))
	}
	cards := g.Seats[seat].Cards
	fmt.Fprintf(&b, "Pot **%d**\nYour cards %s, %s", g.Pot(), pokerCards(cards[:]...), poker.Describe(cards, g.Board))
	for _, s := range [2]int{seat, 1 - seat} {
		fmt.Fprintf(&b, "\n<@%s> **%d** chips", t.players[s], g.Seats[s].Stack)
		if bet := g.Seats[s].Bet; bet > 0 {
			fmt.Fprintf(&b, " · bet %d", bet)
		}
	}
	small, big := g.Blinds()
	fmt.Fprintf(&b, "\n-# Hand %d · Blinds %d/%d", g.Hands, small, big)
	if g.BlindsRose() {
		b.WriteString(", up this hand")
	}
	return b.String()
}

// statsText compares the players' stats for the end of a match that couldn't be drawn.
func (t *pokerTable) statsText(game *pokerGame) string {
	var lines []string
	for _, row := range pokerResultRows(game) {
		lines = append(lines, fmt.Sprintf("%s: <@%s> **%s** · <@%s> **%s**", row.Name, t.players[0], row.Values[0].Text, t.players[1], row.Values[1].Text))
	}
	return strings.Join(lines, "\n")
}

func pokerWinner(r *poker.Result) int {
	if r.Won[1] > 0 {
		return 1
	}
	return 0
}

func pokerRaiseVerb(g *poker.Game) string {
	if g.Seats[1-g.ToAct].Bet == 0 {
		return "Bet"
	}
	return "Raise"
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

func pokerReply(s *discordgo.Session, i *discordgo.InteractionCreate, format string, args ...any) {
	err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Flags:           discordgo.MessageFlagsIsComponentsV2 | discordgo.MessageFlagsEphemeral,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
			Components:      []discordgo.MessageComponent{pokerText(fmt.Sprintf(format, args...))},
		},
	})
	if err != nil {
		log.Println("Error responding to interaction", err)
	}
}

func pokerCards(cards ...poker.Card) string {
	texts := make([]string, len(cards))
	for n, c := range cards {
		texts[n] = "`" + c.String() + "`"
	}
	return strings.Join(texts, " ")
}

func pokerFile(name string, png []byte) *discordgo.File {
	return &discordgo.File{Name: name, ContentType: "image/png", Reader: bytes.NewReader(png)}
}

func pokerGallery(name string) discordgo.MediaGallery {
	return discordgo.MediaGallery{Items: []discordgo.MediaGalleryItem{{Media: discordgo.UnfurledMediaItem{URL: "attachment://" + name}}}}
}

func pokerText(text string) discordgo.TextDisplay {
	return discordgo.TextDisplay{Content: text}
}
