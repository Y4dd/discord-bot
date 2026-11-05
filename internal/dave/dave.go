//go:build !nodave

// Package dave selects the DAVE (voice E2EE) implementation.
// Default builds link libdave via cgo; build with -tags nodave to compile without it
// (voice will then fail to connect, since Discord requires DAVE).
package dave

import (
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave/golibdave"
)

const Enabled = true

func VoiceOpts() []voice.ManagerConfigOpt {
	return []voice.ManagerConfigOpt{voice.WithDaveSessionCreateFunc(golibdave.NewSession)}
}
