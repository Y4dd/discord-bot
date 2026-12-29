package web

import (
	"context"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

const nameLife = time.Hour

// person is how a user is shown in the dashboard.
type person struct {
	ID     snowflake.ID `json:"id"`
	Name   string       `json:"name"`
	Avatar string       `json:"avatar"`
}

type nameEntry struct {
	person  person
	expires time.Time
}

type nameCache struct {
	mu      sync.Mutex
	entries map[snowflake.ID]nameEntry
}

func newNameCache() *nameCache { return &nameCache{entries: map[snowflake.ID]nameEntry{}} }

// people resolves user IDs to names. Members the gateway has seen use their server nickname;
// others are fetched once and cached. Anyone who can't be looked up in time is shown by ID.
func (s *Server) people(ctx context.Context, guildID snowflake.ID, ids ...snowflake.ID) map[snowflake.ID]person {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out := make(map[snowflake.ID]person, len(ids))
	var missing []snowflake.ID
	now := time.Now()
	s.names.mu.Lock()
	for _, id := range ids {
		if _, done := out[id]; done {
			continue
		}
		if m, ok := s.app.Client.Caches.Member(guildID, id); ok {
			out[id] = person{id, m.EffectiveName(), m.EffectiveAvatarURL(discord.WithSize(64))}
		} else if e, ok := s.names.entries[id]; ok && now.Before(e.expires) {
			out[id] = e.person
		} else {
			out[id] = person{ID: id, Name: "User " + id.String()}
			missing = append(missing, id)
		}
	}
	s.names.mu.Unlock()

	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		slots = make(chan struct{}, 5)
	)
	for _, id := range missing {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			u, err := s.app.Client.Rest.GetUser(id, rest.WithCtx(ctx))
			if err != nil {
				return
			}
			p := person{id, u.EffectiveName(), u.EffectiveAvatarURL(discord.WithSize(64))}
			mu.Lock()
			out[id] = p
			mu.Unlock()
			s.names.mu.Lock()
			s.names.entries[id] = nameEntry{p, now.Add(nameLife)}
			s.names.mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}
