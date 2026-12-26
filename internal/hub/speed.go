package hub

// A smoothed byte rate measured between committed blocks. Never carry an
// estimate across a disconnected interval or invent progress at zero speed.
func speed(prev, delta, elapsed int64) int64 {
	if delta <= 0 || elapsed < 1 || elapsed > 120000 {
		return 0
	}
	sample := delta * 1000 / elapsed
	if prev <= 0 {
		return sample
	}
	return (prev*3 + sample*2) / 5
}
