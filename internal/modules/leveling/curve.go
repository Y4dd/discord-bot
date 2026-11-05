package leveling

// XPForLevel is the XP needed to go from level l to l+1 (the classic 5l² + 50l + 100 curve).
func XPForLevel(l int) int64 {
	return int64(5*l*l + 50*l + 100)
}

// LevelFromXP converts total XP into (level, XP into the current level, XP needed for the next level).
func LevelFromXP(total int64) (level int, into int64, needed int64) {
	for {
		need := XPForLevel(level)
		if total < need {
			return level, total, need
		}
		total -= need
		level++
	}
}
