//go:build nodave

package dave

import "github.com/disgoorg/disgo/voice"

const Enabled = false

func VoiceOpts() []voice.ManagerConfigOpt { return nil }
