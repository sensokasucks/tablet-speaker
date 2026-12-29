//go:build !windows

package main

import (
	"math"
	"time"
)

// Stand-in used only for testing away from Windows: produces a steady 440 Hz tone.
func capture(emit func(samples []int16, rate int)) error {
	const rate = 48000
	buf := make([]int16, 480*2)
	n := 0
	next := time.Now()
	for {
		for f := 0; f < 480; f++ {
			v := int16(8000 * math.Sin(2*math.Pi*440*float64(n)/rate))
			buf[f*2], buf[f*2+1] = v, v
			n++
		}
		emit(buf, rate)
		next = next.Add(10 * time.Millisecond)
		time.Sleep(time.Until(next))
	}
}
