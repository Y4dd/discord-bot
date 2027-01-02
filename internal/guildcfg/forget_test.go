package guildcfg

import (
	"reflect"
	"testing"

	"github.com/disgoorg/snowflake/v2"
)

// Every channel and role in the settings is forgotten once it's gone, including ones added later.
func TestForget(t *testing.T) {
	var s Settings
	id := snowflake.ID(0)
	v := reflect.ValueOf(&s).Elem()
	for i := range v.NumField() {
		if f, ok := v.Field(i).Addr().Interface().(*snowflake.ID); ok {
			id++
			*f = id
		}
	}
	s.AutoRoles = []snowflake.ID{100, 101}
	s.LevelRewards = map[int]snowflake.ID{1: 100, 2: 102, 3: 102}
	s.WelcomeMessage = "hi"

	if got := s.Forget(func(snowflake.ID) bool { return false }); len(got) != 0 {
		t.Errorf("nothing is gone, but %v", got)
	}
	if got := s.Forget(func(id snowflake.ID) bool { return id == 100 }); len(got) != 2 || len(s.AutoRoles) != 1 || len(s.LevelRewards) != 2 {
		t.Errorf("one role gone: %v, %+v", got, s)
	}
	s.Forget(func(snowflake.ID) bool { return true })
	if s.AutoRoles, s.LevelRewards = nil, nil; !reflect.DeepEqual(s, Settings{WelcomeMessage: "hi"}) {
		t.Errorf("still set: %+v", s)
	}
}
