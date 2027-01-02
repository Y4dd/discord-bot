package app

import (
	"sync"

	"github.com/disgoorg/snowflake/v2"
)

// GuildLocks is a mutex per server, so a server that Discord slows down never holds up the others.
type GuildLocks struct{ locks sync.Map }

// Lock locks guildID and returns the unlock function.
func (g *GuildLocks) Lock(guildID snowflake.ID) (unlock func()) {
	l, _ := g.locks.LoadOrStore(guildID, &sync.Mutex{})
	mu := l.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}
