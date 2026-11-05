package leveling

import "testing"

func TestLevelFromXP(t *testing.T) {
	cases := []struct {
		xp           int64
		level        int
		into, needed int64
	}{
		{0, 0, 0, 100},
		{99, 0, 99, 100},
		{100, 1, 0, 155},
		{254, 1, 154, 155},
		{255, 2, 0, 220},
	}
	for _, c := range cases {
		l, into, need := LevelFromXP(c.xp)
		if l != c.level || into != c.into || need != c.needed {
			t.Errorf("LevelFromXP(%d) = %d, %d, %d; want %d, %d, %d", c.xp, l, into, need, c.level, c.into, c.needed)
		}
	}
}
