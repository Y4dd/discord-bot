package music

import (
	"context"
	"sync"
	"time"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
)

// UseSilentAudio makes the module play silence into the void instead of using Discord voice and
// yt-dlp. For tests and the dashboard preview (cmd/preview); the bot never calls it.
func (m *Module) UseSilentAudio() {
	m.newConn = func(snowflake.ID) voice.Conn { return &silentConn{done: make(chan struct{})} }
	m.openStream = func(parent context.Context, _ string, _ time.Duration, _ int) (*audioStream, error) {
		ctx, cancel := context.WithCancel(parent)
		s := &audioStream{cancel: cancel, frames: make(chan []byte, 2*swapAt)}
		go func() {
			defer close(s.frames)
			for {
				select {
				case s.frames <- nil:
				case <-ctx.Done():
					return
				}
			}
		}()
		return s, nil
	}
}

// silentConn pulls frames at the real rate, so positions advance as they would in Discord.
type silentConn struct {
	voice.Conn // unused methods panic
	done       chan struct{}
	once       sync.Once
}

func (c *silentConn) Open(context.Context, snowflake.ID, bool, bool) error { return nil }
func (c *silentConn) Close(context.Context)                                { c.once.Do(func() { close(c.done) }) }

func (c *silentConn) SetOpusFrameProvider(p voice.OpusFrameProvider) {
	go func() {
		t := time.NewTicker(frameLength)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				_, _ = p.ProvideOpusFrame()
			case <-c.done:
				return
			}
		}
	}()
}
