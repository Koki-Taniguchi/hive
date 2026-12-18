package agent

// Window bounds provider-reported context sizes before converting to int.
// Unknown or implausible capacities must not replace a known window.
func (u Usage) Window() int {
	if u.Capacity == nil || *u.Capacity < 1 || *u.Capacity > 1<<30 {
		return 0
	}
	return int(*u.Capacity)
}
