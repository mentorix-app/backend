package program

// IsTrainingDay is true when at least one block of the day holds an exercise.
// A day with no blocks, or with only notes or empty blocks, is a rest day.
func IsTrainingDay(day Day) bool {
	for _, block := range day.Blocks {
		if len(block.Exercises) > 0 {
			return true
		}
	}
	return false
}

// CountTrainingDays counts the training days across all weeks.
func CountTrainingDays(weeks []Week) int {
	n := 0
	for _, week := range weeks {
		for _, day := range week.Days {
			if IsTrainingDay(day) {
				n++
			}
		}
	}
	return n
}
