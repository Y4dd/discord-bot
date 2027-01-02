package core

import (
	"strings"
	"testing"

	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/guildcfg"
)

func apply(s *guildcfg.Settings, system snowflake.ID) int {
	steps := recommended(*s, 1, 2, system, "Europe/London")
	for _, st := range steps {
		st.set(s, 99)
	}
	return len(steps)
}

func TestRecommendedFillsOnlyWhatIsMissing(t *testing.T) {
	var fresh guildcfg.Settings
	if apply(&fresh, 5) == 0 || fresh.Timezone != "Europe/London" || fresh.WelcomeChannel != 5 || fresh.ModLogChannel != 99 || !fresh.LevelingEnabled {
		t.Errorf("fresh server got %+v", fresh)
	}
	if n := apply(&fresh, 5); n != 0 {
		t.Errorf("running it again still changes %d things", n)
	}

	mine := guildcfg.Settings{Timezone: "Asia/Tokyo", ModLogChannel: 7, WelcomeChannel: 8, WarnBanAt: 2}
	apply(&mine, 5)
	if mine.Timezone != "Asia/Tokyo" || mine.ModLogChannel != 7 || mine.WelcomeChannel != 8 || mine.WarnBanAt != 2 || mine.WarnTimeoutAt != 0 {
		t.Errorf("existing settings were changed: %+v", mine)
	}
}

func TestSettingsFitAnEmbed(t *testing.T) {
	s := guildcfg.Settings{WelcomeMessage: strings.Repeat("x", 1500), GoodbyeMessage: strings.Repeat("y", 1500), LevelRewards: map[int]snowflake.ID{}}
	for i := range 100 {
		s.AutoRoles = append(s.AutoRoles, snowflake.ID(1e18+i))
		s.LevelRewards[i+1] = snowflake.ID(1e18 + i)
	}
	for _, f := range renderSettings(s).Fields {
		if n := len([]rune(f.Value)); n > 1024 {
			t.Errorf("%s has %d characters, Discord allows 1024", f.Name, n)
		}
	}
}
