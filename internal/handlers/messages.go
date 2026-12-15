package handlers

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/anishmit/discordgo-bot/internal/database"
)

const (
	messageSyncInterval  = 5 * time.Minute
	channelMessagesLimit = 100
)

// channelMessage is the part of a fetched message the bot reads. discordgo fails to decode a whole page
// of messages when one has a component type it doesn't know yet, so the components are left out.
type channelMessage struct {
	ID      string          `json:"id"`
	Content string          `json:"content"`
	Author  *discordgo.User `json:"author"`
}

var messageSyncOnce sync.Once

func init() {
	registerReadyHandler(messagesReadyHandler)
}

func messagesReadyHandler(s *discordgo.Session, r *discordgo.Ready) {
	messageSyncOnce.Do(func() { go runMessageSync(s) })
}

func runMessageSync(s *discordgo.Session) {
	ctx := context.Background()
	for {
		syncMessages(ctx, s)
		time.Sleep(messageSyncInterval)
	}
}

func syncMessages(ctx context.Context, s *discordgo.Session) {
	var afterID int64
	if err := database.Pool.QueryRow(ctx, "SELECT COALESCE(MAX(message_id), 0) FROM messages").Scan(&afterID); err != nil {
		log.Println("Error getting latest message ID", err)
		return
	}

	var inserted int64
	for {
		msgs, err := channelMessagesAfter(s, channelID, strconv.FormatInt(afterID, 10))
		if err != nil {
			log.Println("Error fetching channel messages", err)
			break
		}

		for _, m := range msgs {
			id, err := strconv.ParseInt(m.ID, 10, 64)
			if err != nil {
				log.Println("Error parsing message ID", err)
				continue
			}
			afterID = max(afterID, id)

			if m.Author == nil {
				continue
			}
			userID, err := strconv.ParseInt(m.Author.ID, 10, 64)
			if err != nil {
				log.Println("Error parsing user ID", err)
				continue
			}
			t, err := discordgo.SnowflakeTimestamp(m.ID)
			if err != nil {
				log.Println("Error getting message time", err)
				continue
			}
			res, err := database.Pool.Exec(ctx, `
				INSERT INTO messages (message_id, user_id, timestamp_ms, content)
				VALUES ($1, $2, $3, $4)
				ON CONFLICT (message_id) DO NOTHING
			`, id, userID, t.UnixMilli(), m.Content)
			if err != nil {
				log.Println("Error inserting into database", err)
				continue
			}
			inserted += res.RowsAffected()
		}

		if len(msgs) < channelMessagesLimit {
			break
		}
	}

	if inserted > 0 {
		log.Printf("Synced %d new message(s)", inserted)
	}
}

func channelMessagesAfter(s *discordgo.Session, channelID, afterID string) ([]channelMessage, error) {
	endpoint := discordgo.EndpointChannelMessages(channelID)
	query := url.Values{"limit": {strconv.Itoa(channelMessagesLimit)}, "after": {afterID}}
	body, err := s.RequestWithBucketID(http.MethodGet, endpoint+"?"+query.Encode(), nil, endpoint)
	if err != nil {
		return nil, err
	}
	var msgs []channelMessage
	err = json.Unmarshal(body, &msgs)
	return msgs, err
}
